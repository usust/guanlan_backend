package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
	"guanlan/internal/environment"
)

func logFrame(stream byte, content string) []byte {
	frame := []byte{stream, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(frame[4:], uint32(len(content)))
	return append(frame, content...)
}

type logTestTransport func(*http.Request) (*http.Response, error)

func (f logTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestExitDiagnosticsBeforeVerificationCleanup(t *testing.T) {
	for _, tc := range []struct {
		name        string
		exitInspect int
		verify      bool
	}{
		{"verification at startup", 1, true},
		{"verification during port check", 4, true}, // three running samples pass the initial stability check
		{"participant startup", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newSharedFixture(t).manager
			backend := m.Engine.client.Transport
			inspections := 0
			var operations []string
			m.Engine.client.Transport = logTestTransport(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Path == "/containers/new-web/json":
					inspections++
					if inspections == tc.exitInspect {
						w := httptest.NewRecorder()
						fmt.Fprint(w, `{"State":{"Running":false,"ExitCode":1}}`)
						return w.Result(), nil
					}
				case r.URL.Path == "/containers/new-web/logs":
					operations = append(operations, "logs")
					deadline, ok := r.Context().Deadline()
					q := r.URL.Query()
					if !ok || time.Until(deadline) > 3*time.Second || q.Get("tail") == "" || q.Get("stdout") != "1" || q.Get("stderr") != "1" || q.Get("follow") == "1" {
						t.Error("expected a time-bounded snapshot of both streams")
					}
					w := httptest.NewRecorder()
					w.Write(logFrame(1, "starting\n"))
					w.Write(logFrame(2, "\x1b[31mconfig missing\x1b[0m\n"))
					return w.Result(), nil
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/containers/"):
					operations = append(operations, "cleanup")
				}
				return backend.RoundTrip(r)
			})
			ctx := WithProgress(context.Background(), func(string) {})
			var err error
			if tc.verify {
				image := []byte("cached image")
				digest := fmt.Sprintf("%x", sha256.Sum256(image))
				manifest := environment.Manifest{FormatVersion: 1, Version: "1", Architecture: "amd64", Images: []environment.Image{{Key: "image", File: "images/web.tar", SHA256: digest}}, Services: []environment.Service{{Key: "web", Image: "image", Ports: []environment.Port{{Port: 53, Protocol: "udp", Public: true}}}}}
				encoded, err := yaml.Marshal(manifest)
				if err != nil {
					t.Fatal(err)
				}
				path := imageFixture(t, map[string][]byte{"manifest.yaml": encoded, "images/web.tar": image})
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := rememberImage(filepath.Join(m.Root, "temp"), "engine", "amd64", digest, "sha256:"+strings.Repeat("1", 64)); err != nil {
					t.Fatal(err)
				}
				err = m.verifyOnNode(ctx, manifest, path, fmt.Sprintf("%x", sha256.Sum256(raw)), "")
				if err == nil || !strings.Contains(err.Error(), "退出码 1）") || !strings.Contains(err.Error(), "starting\nconfig missing") || strings.Contains(err.Error(), "内存") || strings.Join(operations, ",") != "logs,cleanup" {
					t.Fatalf("verification error=%v, operations=%v", err, operations)
				}
			} else {
				_, err = m.Start(ctx, "bob", "a")
				if err == nil || !strings.Contains(err.Error(), "退出码 1）") || strings.Contains(err.Error(), "config missing") || strings.Join(operations, ",") != "cleanup" {
					t.Fatalf("participant error=%v, operations=%v", err, operations)
				}
			}
		})
	}
}

func TestVerificationLogFallbackAndBounds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   []byte
		tty    bool
		status int
		want   string
	}{
		{"empty", nil, false, 200, "未留下可显示"},
		{"unavailable", nil, false, 503, "未能读取"},
		{"incomplete frame", logFrame(2, "partial")[:11], false, 200, "未能读取"},
		{"tty", []byte("ready\nfatal: config missing\n"), true, 200, "ready\nfatal: config missing"},
		{"long line", logFrame(2, "removed prefix"+strings.Repeat("测", 10000)+" retained tail"), false, 200, "retained tail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := testEngine(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				w.Write(tc.body)
			})
			exit := &containerExitError{id: "container", service: "web"}
			exit.info.Config.Tty = tc.tty
			exit.info.State.OOMKilled = true
			exit.info.State.ExitCode = 137
			exit.info.State.Error = "engine error"
			err := e.verificationError(context.Background(), exit)
			for _, part := range []string{"退出码 137", "内存不足", "engine error", tc.want} {
				if !strings.Contains(err.Error(), part) {
					t.Fatalf("missing %q", part)
				}
			}
			if !errors.Is(err, exit) || !utf8.ValidString(err.Error()) || len(err.Error()) > 4600 || strings.Contains(err.Error(), "removed prefix") {
				t.Fatal("exit status or log size bound lost")
			}
		})
	}
}
