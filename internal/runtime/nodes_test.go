package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"guanlan/internal/environment"
)

// Modern docker save may include only the native image in manifest.json.
// The OCI descriptors in the same TAR retain both runnable variants.
func savedDualImage(t *testing.T) string {
	t.Helper()
	files := map[string][]byte{}
	blob := func(media string, b []byte) map[string]any {
		hash := fmt.Sprintf("%x", sha256.Sum256(b))
		files["blobs/sha256/"+hash] = b
		return map[string]any{"digest": "sha256:" + hash, "size": len(b), "mediaType": media}
	}
	var manifests []map[string]any
	for _, arch := range []string{"amd64", "arm64"} {
		cfg := []byte(fmt.Sprintf(`{"architecture":%q,"os":"linux"}`, arch))
		config := blob("application/vnd.oci.image.config.v1+json", cfg)
		layer := blob("application/vnd.oci.image.layer.v1.tar", []byte("layer-"+arch))
		b, _ := json.Marshal(map[string]any{"schemaVersion": 2, "config": config, "layers": []any{layer}})
		d := blob("application/vnd.oci.image.manifest.v1+json", b)
		d["platform"] = map[string]string{"os": "linux", "architecture": arch}
		manifests = append(manifests, d)
		if arch == "arm64" {
			file := func(d map[string]any) string {
				return "blobs/sha256/" + strings.TrimPrefix(d["digest"].(string), "sha256:")
			}
			files["manifest.json"], _ = json.Marshal([]map[string]any{{"Config": file(config), "Layers": []string{file(layer)}}})
		}
	}
	files["index.json"], _ = json.Marshal(map[string]any{"schemaVersion": 2, "manifests": manifests})
	return imageFixture(t, files)
}

type nodeTransport func(*http.Request) (*http.Response, error)

func (fn nodeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestAMD64PackageNodePlacement(t *testing.T) {
	// The fixture already has one local instance, so the ARM64 worker has less load.
	m := newSharedFixture(t).manager
	worker := &Manager{Engine: testEngine(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ID":"worker-engine","OSType":"linux","Architecture":"arm64"}`)
	})}
	m.nodes = map[string]*Manager{"worker": worker}
	for _, tc := range []struct {
		arch string
		want *Manager
	}{
		{"amd64", m},      // Older mixed-pool records include the untested ARM64 worker.
		{"arm64", worker}, // An ARM64-only pool can verify and place AMD64 packages.
	} {
		m.Engine = testEngine(t, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"ID":"local-engine","OSType":"linux","Architecture":%q}`, tc.arch)
		})
		ctx := context.Background()
		verified, err := m.VerificationIdentity(ctx)
		if err != nil {
			t.Fatal(err)
		}
		node, _, err := m.selectNode(ctx, environment.Manifest{Architecture: "amd64"}, verified)
		if err != nil || node != tc.want {
			t.Fatalf("local architecture %s: wrong placement, err=%v", tc.arch, err)
		}
	}
}

func TestDualArchitectureNodeLifecycle(t *testing.T) {
	local := newSharedFixture(t)
	remote := newSharedFixture(t)
	m := local.manager
	ctx := context.Background()
	remote.manager.DB = m.DB
	remote.manager.Root = m.Root
	m.nodes = map[string]*Manager{"worker": remote.manager}
	raw, err := os.Open(savedDualImage(t))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var normalized bytes.Buffer
	if err = environment.WrapDockerArchive(raw, &normalized); err != nil {
		t.Fatal(err)
	}
	manifest, err := environment.Inspect(bytes.NewReader(normalized.Bytes()))
	if err != nil || manifest.Architecture != environment.DualArchitecture {
		t.Fatalf("import: %+v %v", manifest, err)
	}
	dir := filepath.Join(m.Root, "uploads/packages")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	sha := fmt.Sprintf("%x", sha256.Sum256(normalized.Bytes()))
	if err = os.WriteFile(filepath.Join(dir, sha+".tar"), normalized.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(manifest)
	if _, err = m.DB.Exec(`UPDATE challenges SET environment_json=?,package_path=?,package_sha256=? WHERE id='parent'`, string(encoded), sha+".tar", sha); err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := m.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM runtime_instances`)
	exec(`UPDATE challenge_sets SET status='DRAFT'`)
	for arch, f := range map[string]*sharedFixture{"amd64": local, "arm64": remote} {
		next := f.manager.Engine.client.Transport
		loads := 0
		t.Cleanup(func() {
			if loads != 1 {
				t.Errorf("%s received %d image loads", arch, loads)
			}
		})
		f.manager.Engine.client.Transport = nodeTransport(func(r *http.Request) (*http.Response, error) {
			text := ""
			switch {
			case r.URL.Path == "/info":
				text = fmt.Sprintf(`{"ID":"engine-%s","OSType":"linux","Architecture":%q}`, arch, arch)
			case r.URL.Path == "/images/load":
				loads++
				tr := tar.NewReader(r.Body)
				var gotLayer bool
				for {
					h, e := tr.Next()
					if e == io.EOF {
						break
					}
					if e != nil {
						return nil, e
					}
					b, e := io.ReadAll(tr)
					if e != nil {
						return nil, e
					}
					if strings.HasPrefix(string(b), "layer-") {
						if string(b) != "layer-"+arch {
							t.Errorf("%s received wrong layer %q", arch, b)
						}
						gotLayer = true
					}
					if h.Name == "manifest.json" {
						var entries []json.RawMessage
						if e = json.Unmarshal(b, &entries); e != nil || len(entries) != 1 {
							t.Errorf("expected one image")
						}
					}
				}
				if !gotLayer {
					t.Errorf("missing layer")
				}
				text = `{"stream":"loaded"}`
			case strings.HasPrefix(r.URL.Path, "/images/"):
				text = fmt.Sprintf(`{"Id":"sha256:%s","Os":"linux","Architecture":%q}`, strings.Repeat("1", 64), arch)
			default:
				return next.RoundTrip(r)
			}
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(text))}, nil
		})
	}
	if err = m.Verify(ctx, "parent", 1); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE challenge_sets SET status='PUBLISHED'`)
	a, err := m.Start(ctx, "alice", "parent")
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Start(ctx, "bob", "parent")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(a.ID, "local.") || !strings.HasPrefix(b.ID, "worker.") {
		t.Fatalf("placement %q %q", a.ID, b.ID)
	}
	restarted := *m
	restarted.slots = make(chan struct{}, 1)
	s, err := restarted.Status(ctx, "bob", "parent")
	if err != nil || s.State != "RUNNING" || s.ID != b.ID {
		t.Fatalf("status after restart: %+v %v", s, err)
	}
	if err = restarted.Stop(ctx, "bob", "parent"); err != nil {
		t.Fatal(err)
	}
	if len(remote.groups[b.ID]) != 0 || len(local.groups[a.ID]) != 1 {
		t.Fatal("stop reached wrong node")
	}
	if _, err = m.DB.Exec(`UPDATE runtime_instances SET expires_at=? WHERE id=?`, time.Now().Add(-time.Minute).UnixMilli(), a.ID); err != nil {
		t.Fatal(err)
	}
	if err = m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if len(local.groups[a.ID]) != 0 {
		t.Fatal("expired instance still running")
	}
}
