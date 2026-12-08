package api

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"guanlan/internal/auth"
	"guanlan/internal/database"
	"guanlan/internal/storage"
)

func TestPlatformSettings(t *testing.T) {
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	db, err := database.Open(root.DatabasePath(), root.PlatformID)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service := auth.New(db)
	if _, err := service.CreateUser(context.Background(), "", "admin", "管理员", "test-password-123", "ADMIN", true); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateUser(context.Background(), "", "player", "选手", "test-password-123", "PLAYER", false); err != nil {
		t.Fatal(err)
	}
	_, token, csrf, err := service.Login(context.Background(), "admin", "test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	_, player, playerCSRF, err := service.Login(context.Background(), "player", "test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{DockerEndpoint: "unix:///nonexistent", ConfigFile: "/deployment/config.ini", Listen: "127.0.0.1:8080"}
	handler := New(service, root, cfg)
	call := func(method, path, body, session, csrf string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1"+path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		if session != "" {
			req.AddCookie(&http.Cookie{Name: "huashan_session", Value: session})
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	t.Run("docker auto-start preference", func(t *testing.T) {
		const endpoint = "/admin/platform-settings/docker-auto-start"
		const disable = `{"docker_auto_start":false}`
		check := func(want bool) {
			t.Helper()
			w := call("GET", "/admin/platform-settings", "", token, "")
			var response struct {
				Data struct {
					Enabled *bool `json:"docker_auto_start"`
				}
			}
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != 200 || response.Data.Enabled == nil || *response.Data.Enabled != want {
				t.Fatal(w.Code, w.Body.String(), err)
			}
		}
		check(false)
		cfg.DockerAutoStartDefault = true
		handler = New(service, root, cfg)
		check(true)
		for _, tc := range []struct {
			body, session, csrf string
			code                int
		}{
			{disable, "", "", 401}, {disable, player, playerCSRF, 403}, {disable, token, "", 403},
			{`{}`, token, csrf, 400}, {`{"docker_auto_start":null}`, token, csrf, 400}, {`{"docker_auto_start":"false"}`, token, csrf, 400},
		} {
			if w := call("PUT", endpoint, tc.body, tc.session, tc.csrf); w.Code != tc.code {
				t.Fatal(w.Code, w.Body.String())
			}
		}
		check(true)
		if w := call("PUT", endpoint, disable, token, csrf); w.Code != 200 || !strings.Contains(w.Body.String(), disable) {
			t.Fatal(w.Code, w.Body.String())
		}
		handler = New(service, root, cfg)
		check(false)
		const enable = `{"docker_auto_start":true}`
		if w := call("PUT", endpoint, enable, token, csrf); w.Code != 200 || !strings.Contains(w.Body.String(), enable) {
			t.Fatal(w.Code, w.Body.String())
		}
		cfg.DockerAutoStartDefault = false
		handler = New(service, root, cfg)
		check(true)
	})
	t.Run("catalog pages read configuration changes", func(t *testing.T) {
		for _, endpoint := range []string{"question-types", "knowledge-points", "question-resources", "activity-archives"} {
			w := call("GET", "/admin/"+endpoint, "", token, "")
			if w.Code != 200 || !strings.Contains(w.Body.String(), `"items":[]`) {
				t.Fatal(endpoint, w.Body.String())
			}
		}
		if w := call("GET", "/difficulties?ordered=1", "", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"order":[]`) {
			t.Fatal(w.Body.String())
		}
		file := filepath.Join(root.Path, "config", "question-attributes.yaml")
		empty, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		configureQuestionAttributes(t, root)
		if w := call("GET", "/admin/question-types", "", token, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"WEB"`) {
			t.Fatal(w.Body.String())
		}
		if err = os.WriteFile(file, []byte("invalid"), 0600); err != nil {
			t.Fatal(err)
		}
		if w := call("GET", "/admin/question-types", "", token, ""); w.Code != 503 {
			t.Fatal(w.Body.String())
		}
		if data, err := os.ReadFile(file); err != nil || string(data) != "invalid" {
			t.Fatal("invalid configuration was overwritten", err)
		}
		if err = os.WriteFile(file, empty, 0600); err != nil {
			t.Fatal(err)
		}
		if w := call("GET", "/admin/question-types", "", token, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"items":[]`) {
			t.Fatal(w.Body.String())
		}
		if w := call("GET", "/difficulties?ordered=1", "", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"order":[]`) {
			t.Fatal(w.Body.String())
		}
	})
	configureQuestionAttributes(t, root)
	t.Run("catalog files", func(t *testing.T) {
		const url = "/admin/platform-settings/catalogs/"
		for _, kind := range []string{"question-attributes", "question-resources", "activity-archives"} {
			if w := call("GET", url+kind, "", player, ""); w.Code != 403 {
				t.Fatal(w.Code)
			}
			w := call("GET", url+kind, "", token, "")
			var exported struct{ Data struct{ YAML string } }
			if err := json.Unmarshal(w.Body.Bytes(), &exported); err != nil || w.Code != 200 || !strings.Contains(exported.Data.YAML, "kind: "+kind) {
				t.Fatal(w.Code, err)
			}
			if w = call("POST", url+kind, exported.Data.YAML, token, ""); w.Code != 403 {
				t.Fatal(w.Code)
			}
			if w = call("POST", url+kind, exported.Data.YAML, token, csrf); w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
		}
		w := call("POST", "/admin/knowledge-points", `{"name":"文件同步测试"}`, token, csrf)
		contents, err := os.ReadFile(filepath.Join(root.Path, "config", "question-attributes.yaml"))
		if w.Code >= 300 || err != nil || !bytes.Contains(contents, []byte("文件同步测试")) {
			t.Fatal(w.Code, err)
		}
	})
	t.Run("difficulty settings", func(t *testing.T) {
		if w := call("GET", "/difficulties", "", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "简单") {
			t.Fatal(w.Code, w.Body.String())
		}
		for _, tc := range []struct {
			session, csrf string
			code          int
		}{{"", "", 401}, {player, "", 403}, {token, "", 403}} {
			if w := call("PUT", "/admin/difficulty-settings", `{"EASY":"入门","MEDIUM":"进阶","HARD":"挑战"}`, tc.session, tc.csrf); w.Code != tc.code {
				t.Fatal(w.Code, w.Body.String())
			}
		}
		for _, body := range []string{`{}`, `{"EASY":"重复","MEDIUM":"重复","HARD":"困难"}`, `{"EASY":"简单","MEDIUM":"中等","HARD":"过长过长过长过长过长过长过长过长过长"}`} {
			if w := call("PUT", "/admin/difficulty-settings", body, token, csrf); w.Code != 400 {
				t.Fatal(w.Code, w.Body.String())
			}
		}
		var result struct{ Data difficultyScale }
		w := call("GET", "/difficulties?ordered=1", "", "", "")
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		previous := result.Data
		if len(previous.Order) != 9 || previous.Order[1] != "EASY" || previous.Order[4] != "MEDIUM" || previous.Order[7] != "HARD" {
			t.Fatal(previous)
		}
		apply := func(scale difficultyScale, want int) {
			t.Helper()
			payload, _ := json.Marshal(map[string]any{"settings": scale.Settings, "order": scale.Order, "previous": previous})
			if w := call("PUT", "/admin/difficulty-settings?ordered=1", string(payload), token, csrf); w.Code != want {
				t.Fatal(w.Code, w.Body.String())
			}
		}
		bad := difficultyScale{Settings: maps.Clone(previous.Settings), Order: slices.Clone(previous.Order)}
		bad.Order[0], bad.Order[1] = bad.Order[1], bad.Order[0]
		apply(bad, 400)
		bad.Order = previous.Order
		bad.Settings["EASY-1"] = "简单"
		apply(bad, 400)
		updated := difficultyScale{Settings: maps.Clone(previous.Settings), Order: previous.Order}
		updated.Settings["EASY-1"] = "入门"
		updated.Settings["EASY"] = "基础"
		updated.Settings["MEDIUM"] = "进阶"
		updated.Settings["HARD"] = "挑战"
		apply(updated, 200)
		apply(updated, 409)
		w = call("GET", "/difficulties?ordered=1", "", "", "")
		var saved struct{ Data difficultyScale }
		if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil || !maps.Equal(saved.Data.Settings, updated.Settings) || !slices.Equal(saved.Data.Order, updated.Order) {
			t.Fatal(w.Body.String(), err)
		}
		if w := call("PUT", "/admin/taxonomy/difficulty/placement", `{"source":"EASY","target":"HARD","placement":"after"}`, token, csrf); w.Code != 400 {
			t.Fatal(w.Code)
		}

	})
	if w := call("GET", "/platform", "", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "观澜") || !strings.Contains(w.Body.String(), "观水有术，必观其澜。") || strings.Contains(w.Body.String(), root.Path) {
		t.Fatal(w.Code, w.Body.String())
	}
	t.Run("saved branding from before the rename", func(t *testing.T) {
		file := filepath.Join(root.Path, "config", "platform.json")
		for _, tc := range []struct{ body, name, slogan string }{
			{`{"name":"华山平台","description":"竞赛与训练","icon":"custom"}`, "观澜", "观水有术，必观其澜。"},
			{`{"name":"校内训练场","description":"竞赛与训练","icon":"custom"}`, "校内训练场", "观水有术，必观其澜。"},
			{`{"name":"华山平台","description":"","icon":"custom"}`, "观澜", ""},
		} {
			if err := os.WriteFile(file, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			w := call("GET", "/platform", "", "", "")
			var response struct{ Data platformSettings }
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.Data != (platformSettings{Name: tc.name, Description: tc.slogan, Icon: "custom"}) {
				t.Fatal(w.Body.String(), err)
			}
		}
	})
	for _, tc := range []struct {
		session string
		code    int
	}{{"", 401}, {player, 403}} {
		if w := call("GET", "/admin/platform-settings", "", tc.session, ""); w.Code != tc.code {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if w := call("PUT", "/admin/platform-settings", `{"name":"新平台"}`, token, ""); w.Code != 403 {
		t.Fatal(w.Code)
	}
	for _, body := range []string{`{"name":" "}`, `{"name":"平台","icon":"data:image/svg+xml;base64,PHN2Zz4="}`, `{"name":"平台","icon":"data:image/png;base64,aGVsbG8="}`} {
		if w := call("PUT", "/admin/platform-settings", body, token, csrf); w.Code != 400 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if w := call("PUT", "/admin/platform-settings", `{"name":"新平台","description":"训练空间","icon":""}`, token, csrf); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	handler = New(service, root, cfg)
	w := call("GET", "/platform", "", "", "")
	var response struct {
		Data platformSettings `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.Data.Name != "新平台" || response.Data.Description != "训练空间" {
		t.Fatal(w.Body.String(), err)
	}
	w = call("GET", "/admin/platform-settings", "", token, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), filepath.Join(root.Path, "config")) || !strings.Contains(w.Body.String(), cfg.ConfigFile) {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := call("PUT", "/admin/platform-settings", `{"name":"观澜","description":"竞赛与训练"}`, token, csrf); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := call("GET", "/platform", "", "", ""); !strings.Contains(w.Body.String(), "竞赛与训练") {
		t.Fatal(w.Body.String())
	}
}
