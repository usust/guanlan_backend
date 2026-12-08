package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guanlan/internal/environment"
)

var testPackageSHA = fmt.Sprintf("%x", sha256.Sum256([]byte("test package")))

func makeSecretDir(t *testing.T, root string) string {
	t.Helper()
	dir := filepath.Join(root, "config", "runtime-secrets", testPackageSHA, "app")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestInstallServiceSecrets(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	dir := makeSecretDir(t, m.Root)
	values := map[string][]byte{"ssh_password": []byte("sample\n"), "judge_key": {0, 255, 19}}
	for name, value := range values {
		if err := os.WriteFile(filepath.Join(dir, name), value, 0600); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	m.Engine = testEngine(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPut || r.URL.Path != "/containers/target/archive" || r.URL.Query().Get("path") != "/" || r.Header.Get("Content-Type") != "application/x-tar" {
			t.Errorf("unexpected archive request %s %s", r.Method, r.URL)
		}
		tr := tar.NewReader(r.Body)
		directory := false
		seen := map[string]bool{}
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Error(err)
				return
			}
			if h.Uid != 0 || h.Gid != 0 {
				t.Error("unexpected owner")
			}
			if h.Name == "run/secrets/" && h.Typeflag == tar.TypeDir && h.Mode == 0700 {
				directory = true
				continue
			}
			name, ok := strings.CutPrefix(h.Name, "run/secrets/")
			value, exists := values[name]
			if !ok || !exists || h.Typeflag != tar.TypeReg || h.Mode != 0400 || seen[name] {
				t.Errorf("invalid credential entry %s", h.Name)
			}
			seen[name] = true
			contents, err := io.ReadAll(tr)
			if err != nil || !bytes.Equal(contents, value) {
				t.Error("incomplete file")
			}
		}
		if !directory || len(seen) != len(values) {
			t.Error("incomplete archive")
		}
	})
	for _, tc := range []struct{ sha, service string }{{"", "app"}, {strings.Repeat("0", 64), "app"}, {testPackageSHA, "other"}, {testPackageSHA, "app"}} {
		if err := m.installServiceSecrets(context.Background(), "target", tc.sha, tc.service); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("got %d archive requests", calls)
	}
}

func TestServiceSecretBoundaries(t *testing.T) {
	for _, scope := range []struct{ sha, service string }{{strings.ToUpper(testPackageSHA), "app"}, {"../x", "app"}, {testPackageSHA, ".."}, {testPackageSHA, `..\other`}, {testPackageSHA, "app/other"}} {
		m := Manager{Root: t.TempDir()}
		if err := m.installServiceSecrets(context.Background(), "target", scope.sha, scope.service); err == nil {
			t.Error("invalid scope accepted")
		}
	}
	for _, which := range []string{"service dir symlink", "package dir symlink", "config symlink", "file symlink", "file hardlink", "file directory", "too many", "too large"} {
		t.Run(which, func(t *testing.T) {
			m := Manager{Root: t.TempDir()}
			dir := makeSecretDir(t, m.Root)
			secret := filepath.Join(dir, "key")
			var err error
			switch which {
			case "service dir symlink", "package dir symlink", "config symlink":
				if which == "package dir symlink" {
					dir = filepath.Dir(dir)
				} else if which == "config symlink" {
					dir = filepath.Join(m.Root, "config")
				}
				if err = os.Rename(dir, dir+"-other"); err == nil {
					err = os.Symlink(filepath.Base(dir)+"-other", dir)
				}
			case "file symlink":
				if err = os.WriteFile(secret+"-other", []byte("other"), 0600); err == nil {
					err = os.Symlink("key-other", secret)
				}
			case "file hardlink":
				source := filepath.Join(m.Root, "outside")
				if err = os.WriteFile(source, []byte("other"), 0600); err == nil {
					err = os.Link(source, secret)
				}
			case "file directory":
				err = os.Mkdir(secret, 0700)
			case "too many":
				for i := 0; i <= maxServiceSecrets && err == nil; i++ {
					err = os.WriteFile(secret+fmt.Sprint(i), nil, 0600)
				}
			case "too large":
				err = os.WriteFile(secret, make([]byte, maxSecretBytes+1), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := m.installServiceSecrets(context.Background(), "target", testPackageSHA, "app"); err == nil {
				t.Error("invalid secret configuration accepted")
			}
		})
	}
}

func TestCreateAbortsBeforeStartingIfSecretsCannotBeInstalled(t *testing.T) {
	m := Manager{Root: t.TempDir(), Platform: "test"}
	value := "private-example-key"
	if err := os.WriteFile(filepath.Join(makeSecretDir(t, m.Root), "key"), []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
	put := false
	m.Engine = testEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/networks/create":
			fmt.Fprint(w, `{"Id":"network"}`)
		case "/networks/network":
			fmt.Fprint(w, `{"Driver":"bridge","Labels":{"huashan.platform":"test"},"Options":{"com.docker.network.bridge.gateway_mode_ipv4":"nat"}}`)
		case "/containers/create":
			fmt.Fprint(w, `{"Id":"target"}`)
		case "/containers/target/archive":
			put = true
			http.Error(w, value, http.StatusInternalServerError)
		default:
			t.Errorf("unexpected request after provisioning failure: %s", r.URL.Path)
		}
	})
	manifest := environment.Manifest{Services: []environment.Service{{Key: "app", Image: "image"}}}
	_, err := m.create(context.Background(), "instance", testPackageSHA, manifest, map[string]string{"image": "id"})
	if !put || err == nil || !strings.Contains(err.Error(), "HTTP 500") || strings.Contains(err.Error(), value) {
		t.Fatalf("expected sanitized archive error, got %v", err)
	}
}
