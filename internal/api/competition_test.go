package api

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"guanlan/internal/auth"
	"guanlan/internal/competition"
	"guanlan/internal/database"
	"guanlan/internal/environment"
	"guanlan/internal/storage"
)

func configureQuestionAttributes(t *testing.T, root *storage.Root) {
	t.Helper()
	data, err := os.ReadFile("testdata/question-attributes.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root.Path, "config", "question-attributes.yaml"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCompetitionHTTPWorkflow(t *testing.T) {
	p, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := storage.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	configureQuestionAttributes(t, root)
	db, err := database.Open(root.DatabasePath(), root.PlatformID)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := auth.New(db)
	if _, err = a.CreateUser(context.Background(), "", "admin", "Admin", "test-password-123", "ADMIN", true); err != nil {
		t.Fatal(err)
	}
	if _, err = a.CreateUser(context.Background(), "", "player", "Player", "test-password-123", "PLAYER", false); err != nil {
		t.Fatal(err)
	}
	h := New(a, root, Config{DockerEndpoint: "unix:///missing"})
	call := func(method, path string, body []byte, cookie *http.Cookie, csrf string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://localhost/api/v1"+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	login := func(name string) (*http.Cookie, string) {
		w := call("POST", "/auth/login", []byte(`{"username":"`+name+`","password":"test-password-123"}`), nil, "", nil)
		if w.Code != 200 {
			t.Fatal(w.Body.String())
		}
		var data struct {
			Data struct {
				CSRF string `json:"csrf_token"`
			}
		}
		json.Unmarshal(w.Body.Bytes(), &data)
		return w.Result().Cookies()[0], data.Data.CSRF
	}
	admin, adminCSRF := login("admin")
	player, playerCSRF := login("player")
	if w := call("POST", "/admin/question-types", []byte(`{"name":"云安全"}`), player, playerCSRF, nil); w.Code != 403 {
		t.Fatal("player managed taxonomy", w.Code)
	}
	for _, tc := range []struct {
		name string
		want int
	}{{"云安全", 201}, {"云安全", 409}, {"web", 409}, {" ", 400}} {
		b, _ := json.Marshal(map[string]string{"name": tc.name})
		if w := call("POST", "/admin/question-types", b, admin, adminCSRF, nil); w.Code != tc.want {
			t.Fatalf("create type %s: %d %s", tc.name, w.Code, w.Body.String())
		}
	}
	if w := call("DELETE", "/admin/question-types/云安全", nil, admin, adminCSRF, nil); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := call("GET", "/admin/question-types", nil, admin, "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "WEB") {
		t.Fatal(w.Code, w.Body.String())
	}

	resources := "/admin/question-resources"
	resourceBody := []byte(`{"title":"资源登记","version_label":"训练版 rc.2","locations":["/archives/pwn.zip","https://example.org/pwn.zip"],"category":"PWN","difficulty":"EASY"}`)
	if w := call("POST", resources, resourceBody, player, playerCSRF, nil); w.Code != 403 {
		t.Fatal("player created catalog resource", w.Code, w.Body.String())
	}
	createdResource := call("POST", resources, resourceBody, admin, adminCSRF, nil)
	var resourceEnvelope struct {
		Data competition.QuestionResource
	}
	if err := json.Unmarshal(createdResource.Body.Bytes(), &resourceEnvelope); createdResource.Code != 201 || err != nil ||
		resourceEnvelope.Data.Number != "Q-000001" || resourceEnvelope.Data.VersionLabel != "训练版 rc.2" || len(resourceEnvelope.Data.Locations) != 2 {
		t.Fatal("resource creation", createdResource.Code, createdResource.Body.String(), err)
	}
	resourcePath := resources + "/" + resourceEnvelope.Data.ID
	if w := call("DELETE", resourcePath, []byte(`{"version":1}`), admin, adminCSRF, nil); w.Code != 200 {
		t.Fatal("resource deletion", w.Code, w.Body.String())
	}
	if w := call("GET", resourcePath, nil, admin, "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"action":"DELETE"`) {
		t.Fatal("deleted resource history", w.Code, w.Body.String())
	}
	if w := call("POST", resources, []byte(`{"title":" "}`), admin, adminCSRF, nil); w.Code != 400 {
		t.Fatal("blank resource title", w.Code, w.Body.String())
	}
	titleOnly := call("POST", resources, []byte(`{"title":"只填写题名"}`), admin, adminCSRF, nil)
	if titleOnly.Code != 201 || !strings.Contains(titleOnly.Body.String(), `"locations":[]`) {
		t.Fatal("title-only resource creation", titleOnly.Code, titleOnly.Body.String())
	}

	t.Run("question resource manifest", func(t *testing.T) {
		const path = "/admin/question-resources"
		const file = "schema_version: 1\ngeneral: {name: Demo, difficulty: 1}\nproblems: [{id: '001', name: One, answer: PRIVATE-ANSWER}]\nwriteup: {file: private-wp.docx}"
		request := func(method, route string, body []byte, cookie *http.Cookie, csrf string, want int) *httptest.ResponseRecorder {
			t.Helper()
			w := call(method, route, body, cookie, csrf, nil)
			if w.Code != want {
				t.Fatalf("%s %s: got %d, want %d", method, route, w.Code, want)
			}
			return w
		}
		list := request("GET", path+"/manifest-difficulties", nil, admin, "", 200)
		if !strings.Contains(list.Body.String(), `"number":1`) {
			t.Fatal("missing numeric difficulty options")
		}
		request("GET", path+"/manifest-difficulties", nil, player, "", 403)
		request("POST", path+"/manifest-preview", []byte(file), admin, "", 403)
		request("POST", path+"/manifest-preview", []byte(file), player, playerCSRF, 403)
		request("POST", path+"/manifest-preview", []byte(strings.Replace(file, "schema_version: 1", "schema_version: 3", 1)), admin, adminCSRF, 400)
		for _, invalid := range []string{
			`{"title":"Demo","id":"not-editable"}`,
			`{"title":"Demo","number":"Q-000001"}`,
			`{"title":"Demo","knowledge_points":[]}`,
			`{"title":"Demo","config":{"code":"not-editable"}}`,
			`{"title":"Demo","config":{"problems":[{"id":"001","name":"One","score":10}]}}`,
			`{"title":"Demo","config":{"problems":[{"id":"001","name":"One","evaluation":{"type":"manual"}}]}}`,
		} {
			request("POST", path, []byte(invalid), admin, adminCSRF, 400)
		}
		var before int
		if err := db.QueryRow("SELECT count(*) FROM question_resources").Scan(&before); err != nil {
			t.Fatal(err)
		}
		largeManifest := "#" + strings.Repeat("x", 1<<20) + "\n" + file
		w := request("POST", path+"/manifest-preview", []byte(largeManifest), admin, adminCSRF, 200)
		var preview struct {
			Data competition.QuestionManifestPreview
		}
		if err := json.Unmarshal(w.Body.Bytes(), &preview); err != nil {
			t.Fatal(err)
		}
		t.Run("zip preview", func(t *testing.T) {
			var body bytes.Buffer
			z := zip.NewWriter(&body)
			entries := map[string][]byte{
				"bundle/info.yaml": []byte(largeManifest + "\nattachments: [guide.txt]\ncontainers: [missing.tar]"),
				"bundle/guide.txt": make([]byte, (1<<20)+1), // Exercise uploads above the ordinary resource API limit.
				"private-wp.docx":  []byte("outside manifest directory"),
			}
			for name, data := range entries {
				w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = w.Write(data); err != nil {
					t.Fatal(err)
				}
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			url := path + "/manifest-preview"
			headers := map[string]string{"Content-Type": "application/zip"}
			w := call("POST", url, body.Bytes(), admin, adminCSRF, headers)
			var result struct {
				Data competition.QuestionManifestPreview
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Data.Archive == nil {
				t.Fatal("ZIP preview failed", w.Code)
			}
			report := result.Data.Archive
			if report.Manifest != "bundle/info.yaml" || len(report.Files) != 3 || !report.Files[0].Exists ||
				report.Files[1].Exists || report.Files[2].Exists || result.Data.Content.Title != "Demo" {
				t.Fatalf("unexpected ZIP report: %+v", report)
			}
			if w := call("POST", url, []byte("invalid zip"), admin, adminCSRF, headers); w.Code != 400 {
				t.Fatal("invalid ZIP accepted", w.Code)
			}
			if matches, err := filepath.Glob(filepath.Join(root.Path, "temp", "question-preview-*")); err != nil || len(matches) != 0 {
				t.Fatal("ZIP preview files left behind", err)
			}
		})

		var count int
		if err := db.QueryRow("SELECT count(*) FROM question_resources").Scan(&count); err != nil || count != before {
			t.Fatal("preview wrote a resource", err)
		}
		input, err := json.Marshal(preview.Data.Content)
		if err != nil {
			t.Fatal(err)
		}
		w = request("POST", path, input, admin, adminCSRF, 201)
		var saved struct{ Data competition.QuestionResource }
		if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil || saved.Data.ID == "" {
			t.Fatal("create response missing resource", err)
		}
		resourcePath := path + "/" + saved.Data.ID
		exportPath := resourcePath + "/manifest"
		request("GET", exportPath+"?private=true", nil, player, playerCSRF, 403)
		request("GET", resourcePath, nil, player, playerCSRF, 403)
		for _, route := range []string{path, exportPath} {
			w = request("GET", route, nil, admin, "", 200)
			if strings.Contains(w.Body.String(), "PRIVATE-ANSWER") || strings.Contains(w.Body.String(), "private-wp.docx") {
				t.Fatal("ordinary response exposed protected fields")
			}
		}
		w = request("GET", exportPath+"?private=true", nil, admin, "", 200)
		if !strings.Contains(w.Body.String(), "PRIVATE-ANSWER") || !strings.Contains(w.Body.String(), "private-wp.docx") ||
			w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("internal export missing protected fields or cache control")
		}

		const update = "schema_version: 1\ngeneral: {name: Updated, version: 1.1.0}\nproblems: [{id: '001', description: Revised}]"
		updatePath := resourcePath + "/manifest-preview"
		request("POST", updatePath, []byte(update), player, playerCSRF, 403)
		request("POST", updatePath, []byte(update), admin, "", 403)
		request("POST", path+"/missing/manifest-preview", []byte(update), admin, adminCSRF, 404)
		request("POST", updatePath, []byte("schema_version: 1\ngeneral: {id: forged}"), admin, adminCSRF, 400)
		w = request("POST", updatePath, []byte(update), admin, adminCSRF, 200)
		var updatedPreview struct {
			Data competition.QuestionManifestPreview
		}
		if err := json.Unmarshal(w.Body.Bytes(), &updatedPreview); err != nil {
			t.Fatal(err)
		}
		draft := updatedPreview.Data.Content
		if updatedPreview.Data.Version != saved.Data.Version || draft.Title != "Updated" || draft.VersionLabel != "1.1.0" ||
			draft.Difficulty != "EASY" || draft.Config.Writeup.File != "private-wp.docx" || len(draft.Config.Problems) != 1 {
			t.Fatal("preview did not apply changes or retain omitted fields")
		}
		if problem := draft.Config.Problems[0]; problem.Name != "One" || problem.Answer != "PRIVATE-ANSWER" || problem.Description != "Revised" {
			t.Fatal("preview did not merge matching subtask")
		}
		w = request("GET", resourcePath, nil, admin, "", 200)
		if !strings.Contains(w.Body.String(), `"title":"Demo"`) || strings.Contains(w.Body.String(), `"title":"Updated"`) {
			t.Fatal("preview altered the saved record")
		}
		input, err = json.Marshal(competition.QuestionResourceInput{
			QuestionResourceContent: draft, Version: updatedPreview.Data.Version,
		})
		if err != nil {
			t.Fatal(err)
		}
		w = request("PUT", resourcePath, input, admin, adminCSRF, 200)
		var updated struct{ Data competition.QuestionResource }
		if err := json.Unmarshal(w.Body.Bytes(), &updated); err != nil || updated.Data.ID != saved.Data.ID ||
			updated.Data.Number != saved.Data.Number || updated.Data.Version != saved.Data.Version+1 || updated.Data.Title != "Updated" ||
			updated.Data.VersionLabel != saved.Data.VersionLabel {
			t.Fatal("confirmed YAML update did not save to the original resource", err)
		}
		request("PUT", resourcePath, input, admin, adminCSRF, 409)
		w = request("GET", resourcePath, nil, admin, "", 200)
		if strings.Contains(w.Body.String(), `"action":"UPDATE"`) {
			t.Fatal("ordinary YAML save created a visible revision")
		}
		input, err = json.Marshal(competition.QuestionResourceInput{
			QuestionResourceContent: draft, Version: updated.Data.Version, UpdateVersion: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		w = request("PUT", resourcePath, input, admin, adminCSRF, 200)
		if err := json.Unmarshal(w.Body.Bytes(), &updated); err != nil || updated.Data.VersionLabel != "1.1.0" {
			t.Fatal("explicit update did not save the version in the YAML draft", err)
		}
		w = request("GET", resourcePath, nil, admin, "", 200)
		if strings.Count(w.Body.String(), `"action":"UPDATE"`) != 1 {
			t.Fatal("explicit update did not record exactly one revision")
		}
		deleteBody, err := json.Marshal(map[string]int{"version": updated.Data.Version})
		if err != nil {
			t.Fatal(err)
		}
		request("DELETE", resourcePath, deleteBody, admin, adminCSRF, 200)
		request("POST", updatePath, []byte(update), admin, adminCSRF, 409)
	})

	x := competition.Set{Title: "API 训练", StartsAt: time.Now().Add(-time.Hour).UnixMilli(), EndsAt: time.Now().Add(time.Hour).UnixMilli(), Questions: []competition.Question{{Title: "Web", Category: "WEB", Tags: []string{"JWT"}, Difficulty: "EASY", Subtasks: []competition.Subtask{{Title: "第一步", Points: 100, Flag: "flag{http}"}}}}}
	body, _ := json.Marshal(x)
	for _, tc := range []struct {
		cookie *http.Cookie
		csrf   string
		want   int
	}{{nil, "", 401}, {player, playerCSRF, 403}, {admin, "", 403}} {
		if w := call("POST", "/admin/sets", body, tc.cookie, tc.csrf, nil); w.Code != tc.want {
			t.Fatal("permission", w.Code, w.Body.String())
		}
	}
	decode := func(w *httptest.ResponseRecorder) competition.Set {
		t.Helper()
		if w.Code < 200 || w.Code >= 300 {
			t.Fatal(w.Code, w.Body.String())
		}
		var envelope struct {
			Data struct {
				Set competition.Set `json:"set"`
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		return envelope.Data.Set
	}
	x = decode(call("POST", "/admin/sets", body, admin, adminCSRF, nil))
	if w := call("DELETE", "/admin/question-types/WEB", nil, admin, adminCSRF, nil); w.Code != 409 {
		t.Fatal("deleted referenced type", w.Code, w.Body.String())
	}
	if len(x.Questions[0].Tags) != 1 || x.Questions[0].Tags[0] != "JWT" {
		t.Fatal("tags missing from API response")
	}

	if w := call("GET", "/sets/"+x.ID, nil, player, "", nil); w.Code != 404 {
		t.Fatal("draft accessible", w.Code)
	}
	// Upload a structurally valid two-service environment sharing port 80.
	// Exceed both the default 16 KiB and ordinary admin 2 MiB request limits.
	image := bytes.Repeat([]byte("image archive test fixture"), 100000)
	m := environment.Manifest{FormatVersion: 1, Version: "1", Architecture: "amd64", Images: []environment.Image{{Key: "base", File: "images/base.tar", SHA256: fmt.Sprintf("%x", sha256.Sum256(image))}}, Services: []environment.Service{{Key: "web", Image: "base", MemoryMB: 128, CPU: 1, Ports: []environment.Port{{Port: 80, Protocol: "tcp", Public: true}}}, {Key: "admin", Image: "base", MemoryMB: 128, CPU: 1, Ports: []environment.Port{{Port: 80, Protocol: "tcp", Public: true}}}}}
	manifest, _ := yaml.Marshal(m)
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	for _, file := range []struct {
		name string
		data []byte
	}{{"manifest.yaml", manifest}, {"images/base.tar", image}} {
		tw.WriteHeader(&tar.Header{Name: file.name, Mode: 0600, Size: int64(len(file.data))})
		tw.Write(file.data)
	}
	tw.Close()

	t.Run("stage package before creating a question", func(t *testing.T) {
		headers := map[string]string{"Content-Type": "application/x-tar"}
		w := call("POST", "/admin/packages", archive.Bytes(), admin, adminCSRF, headers)
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		var response struct {
			Data struct {
				Token       string                `json:"package_token"`
				Environment *environment.Manifest `json:"environment"`
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.Data.Token == "" || response.Data.Environment == nil {
			t.Fatal("missing staged package")
		}
		draft := competition.Set{Title: "暂存包题目", StartsAt: x.StartsAt, EndsAt: x.EndsAt, Questions: []competition.Question{{
			Title: "未保存时上传", Difficulty: "EASY", Environment: response.Data.Environment, PackageToken: response.Data.Token,
			Subtasks: []competition.Subtask{{Title: "小题", Points: 100, Flag: "flag{staged}"}},
		}}}
		body, _ := json.Marshal(draft)
		saved := decode(call("POST", "/admin/sets", body, admin, adminCSRF, nil))
		if !saved.Questions[0].PackageValidated {
			t.Fatal("staged package was not attached on save")
		}
		if w := call("POST", "/admin/sets", body, admin, adminCSRF, nil); w.Code != 400 {
			t.Fatal("consumed token reused", w.Code, w.Body.String())
		}
		if w := call("DELETE", "/admin/sets/"+saved.ID+"?version="+strconv.Itoa(saved.Version), nil, admin, adminCSRF, nil); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	})

	t.Run("referenced legacy attachments become durable binary downloads", func(t *testing.T) {
		content := bytes.Repeat([]byte{0, 1, 127, 255}, 100000)
		legacy := competition.Attachment{Name: "旧附件 测试.zip", Data: base64.StdEncoding.EncodeToString(content)}
		draft := competition.Set{Library: true, Title: "旧附件", StartsAt: x.StartsAt, EndsAt: x.EndsAt, Questions: []competition.Question{{Title: "题目", Difficulty: "EASY", Attachments: []competition.Attachment{legacy}, Subtasks: []competition.Subtask{{Title: "小题", Points: 10, Flag: "flag{legacy}", Attachments: []competition.Attachment{legacy}}}}}}
		b, _ := json.Marshal(draft)
		library := decode(call("POST", "/admin/sets", b, admin, adminCSRF, nil))
		draft.Library = false
		draft.Questions = []competition.Question{{SourceID: library.Questions[0].ID}}
		b, _ = json.Marshal(draft)
		saved := decode(call("POST", "/admin/sets", b, admin, adminCSRF, nil))
		if reply := call("GET", "/sets/"+saved.ID, nil, player, "", nil); reply.Code != 404 {
			t.Fatal("draft exposed")
		}
		status, _ := json.Marshal(map[string]any{"status": "PUBLISHED", "version": saved.Version})
		saved = decode(call("POST", "/admin/sets/"+saved.ID+"/status", status, admin, adminCSRF, nil))
		// Simulate existing data created before file-backed attachments.
		inline, _ := json.Marshal([]competition.Attachment{legacy})
		if _, err := db.Exec("UPDATE challenges SET attachments_json=? WHERE id=?", string(inline), library.Questions[0].ID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("UPDATE subtask_resources SET attachments_json=? WHERE subtask_id=?", string(inline), library.Questions[0].Subtasks[0].ID); err != nil {
			t.Fatal(err)
		}
		read := call("GET", "/sets/"+saved.ID, nil, player, "", nil)
		converted := decode(read)
		if read.Body.Len() > 10000 {
			t.Fatal("inline bytes reached player")
		}
		for _, a := range []competition.Attachment{converted.Questions[0].Attachments[0], converted.Questions[0].Subtasks[0].Attachments[0]} {
			if a.Data != "" || a.FileID == "" || a.Size != int64(len(content)) {
				t.Fatal("legacy not converted", a.Name)
			}
			reply := call("GET", "/attachments/"+a.FileID, nil, player, "", nil)
			if reply.Code != 200 || !bytes.Equal(reply.Body.Bytes(), content) {
				t.Fatal("legacy download failed", reply.Code)
			}
		}
		again := decode(call("GET", "/sets/"+saved.ID, nil, player, "", nil))
		if again.Questions[0].Attachments[0].FileID != converted.Questions[0].Attachments[0].FileID {
			t.Fatal("conversion not durable")
		}
	})
	t.Run("large attachments use resumable binary storage and authorized range downloads", func(t *testing.T) {
		decodeUpload := func(w *httptest.ResponseRecorder) attachmentUpload {
			t.Helper()
			if w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
			var reply struct{ Data attachmentUpload }
			if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			return reply.Data
		}
		create := func(name string, size int64, fingerprint string) []byte {
			b, _ := json.Marshal(ginUploadInput(name, size, fingerprint))
			return b
		}
		fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte("large attachment")))
		// A 450 MiB declaration is accepted without a browser-sized JSON payload or preallocation.
		large := decodeUpload(call("POST", "/admin/attachment-uploads", create("450MiB.zip", 450<<20, fingerprint), admin, adminCSRF, nil))
		if large.Size != 450<<20 || large.Offset != 0 {
			t.Fatal("large file rejected")
		}
		if stat, err := os.Stat(filepath.Join(root.Path, "temp", "attachment-"+large.ID)); err != nil || stat.Size() != 0 {
			t.Fatal("unexpected preallocation", err)
		}
		if w := call("POST", "/admin/attachment-uploads", create("test.zip", 9<<20, fingerprint), player, playerCSRF, nil); w.Code != 403 {
			t.Fatal("player can upload", w.Code)
		}
		content := bytes.Repeat([]byte("x"), (8<<20)+17)
		fingerprint = fmt.Sprintf("%x", sha256.Sum256(content))
		body := create("测试附件.zip", int64(len(content)), fingerprint)
		upload := decodeUpload(call("POST", "/admin/attachment-uploads", body, admin, adminCSRF, nil))
		url := "/admin/attachment-uploads/" + upload.ID
		put := func(offset int, chunk []byte, hash string) *httptest.ResponseRecorder {
			return call("PUT", url, chunk, admin, adminCSRF, map[string]string{"Content-Type": "application/octet-stream", "Upload-Offset": strconv.Itoa(offset), "X-Chunk-SHA256": hash})
		}
		if w := call("PUT", url, content[:10], admin, "", nil); w.Code != 403 {
			t.Fatal("missing CSRF", w.Code)
		}
		if w := put(0, content[:10], strings.Repeat("0", 64)); w.Code != 400 {
			t.Fatal("bad hash accepted", w.Code)
		}
		first := content[:8<<20]
		upload = decodeUpload(put(0, first, fmt.Sprintf("%x", sha256.Sum256(first))))
		if upload.Offset != 8<<20 {
			t.Fatal("incorrect offset")
		}
		if w := call("POST", url+"/complete", nil, admin, adminCSRF, nil); w.Code != 409 {
			t.Fatal("incomplete finalized", w.Code)
		}
		// Restart the HTTP server and rediscover the committed checkpoint.
		h = New(a, root, Config{DockerEndpoint: "unix:///missing"})
		resumed := decodeUpload(call("POST", "/admin/attachment-uploads", body, admin, adminCSRF, nil))
		if resumed.ID != upload.ID || resumed.Offset != 8<<20 || len(resumed.Chunks) != 1 {
			t.Fatal("lost checkpoint")
		}
		if w := put(0, first, fmt.Sprintf("%x", sha256.Sum256(first))); w.Code != 409 {
			t.Fatal("stale offset accepted", w.Code)
		}
		last := content[8<<20:]
		decodeUpload(put(8<<20, last, fmt.Sprintf("%x", sha256.Sum256(last))))
		completed := decodeUpload(call("POST", url+"/complete", nil, admin, adminCSRF, nil))
		var attachment competition.Attachment
		if err := json.Unmarshal(completed.Result, &attachment); err != nil {
			t.Fatal(err)
		}
		if attachment.Data != "" || attachment.FileID != upload.ID || attachment.Size != int64(len(content)) {
			t.Fatal("not a metadata reference")
		}
		again := decodeUpload(call("POST", url+"/complete", nil, admin, adminCSRF, nil))
		if !bytes.Equal(again.Result, completed.Result) {
			t.Fatal("completion not idempotent")
		}
		download := "/attachments/" + attachment.FileID
		if w := call("GET", download, nil, nil, "", nil); w.Code != 401 {
			t.Fatal("anonymous download", w.Code)
		}
		if w := call("GET", download, nil, player, "", nil); w.Code != 404 {
			t.Fatal("unattached file exposed", w.Code)
		}
		draft := competition.Set{Title: "附件测试", StartsAt: x.StartsAt, EndsAt: x.EndsAt, Questions: []competition.Question{{Title: "大附件", Difficulty: "EASY", Attachments: []competition.Attachment{attachment}, Subtasks: []competition.Subtask{{Title: "小题", Points: 10, Flag: "flag{attachment}", Attachments: []competition.Attachment{attachment}}}}}}
		b, _ := json.Marshal(draft)
		if len(b) > 4096 {
			t.Fatal("attachment embedded in JSON")
		}
		saved := decode(call("POST", "/admin/sets", b, admin, adminCSRF, nil))
		if saved.Questions[0].Attachments[0].FileID != upload.ID {
			t.Fatal("reference not saved")
		}
		if w := call("GET", download, nil, player, "", nil); w.Code != 404 {
			t.Fatal("draft attachment exposed", w.Code)
		}
		// Keep only the subtask reference to exercise that download permission path.
		saved.Questions[0].Attachments = nil
		update, _ := json.Marshal(saved)
		saved = decode(call("PUT", "/admin/sets/"+saved.ID, update, admin, adminCSRF, nil))
		status, _ := json.Marshal(map[string]any{"status": "PUBLISHED", "version": saved.Version})
		saved = decode(call("POST", "/admin/sets/"+saved.ID+"/status", status, admin, adminCSRF, nil))
		w := call("GET", download, nil, player, "", map[string]string{"Range": "bytes=3-10"})
		if w.Code != 206 || !bytes.Equal(w.Body.Bytes(), content[3:11]) {
			t.Fatal("range download", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
			t.Fatal("unsafe disposition")
		}

		// Concurrent player downloads must leave the single DB connection free
		// after authorization and return identical bytes.
		results := make(chan error, 48)
		for i := 0; i < cap(results); i++ {
			go func() {
				reply := call("GET", download, nil, player, "", map[string]string{"Range": "bytes=3-10"})
				if reply.Code != 206 || !bytes.Equal(reply.Body.Bytes(), content[3:11]) {
					results <- fmt.Errorf("concurrent download: status=%d", reply.Code)
					return
				}
				results <- nil
			}()
		}
		deadline := time.NewTimer(10 * time.Second)
		defer deadline.Stop()
		for i := 0; i < cap(results); i++ {
			select {
			case err := <-results:
				if err != nil {
					t.Fatal(err)
				}
			case <-deadline.C:
				t.Fatal("concurrent downloads blocked")
			}
		}

		// Exercise the reported 450 MiB size end to end, using a bounded 8 MiB buffer.
		largeURL := "/admin/attachment-uploads/" + large.ID
		buffer := bytes.Repeat([]byte("L"), int(packageChunkBytes))
		for offset := int64(0); offset < large.Size; {
			n := packageChunkBytes
			if n > large.Size-offset {
				n = large.Size - offset
			}
			chunk := buffer[:int(n)]
			checkpoint := decodeUpload(call("PUT", largeURL, chunk, admin, adminCSRF, map[string]string{
				"Content-Type":   "application/octet-stream",
				"Upload-Offset":  strconv.FormatInt(offset, 10),
				"X-Chunk-SHA256": fmt.Sprintf("%x", sha256.Sum256(chunk)),
			}))
			offset += n
			if checkpoint.Offset != offset {
				t.Fatal("large-file checkpoint mismatch")
			}
		}
		decodeUpload(call("POST", largeURL+"/complete", nil, admin, adminCSRF, nil))
		if stat, err := os.Stat(filepath.Join(root.Path, "uploads/attachments", large.ID)); err != nil || stat.Size() != large.Size {
			t.Fatal("450 MiB file was not finalized", err)
		}
		tail := call("GET", "/attachments/"+large.ID, nil, admin, "", map[string]string{"Range": "bytes=-16"})
		if tail.Code != 206 || !bytes.Equal(tail.Body.Bytes(), bytes.Repeat([]byte("L"), 16)) {
			t.Fatal("450 MiB range download failed", tail.Code)
		}
		// Nonexistent references cannot be persisted as valid attachments.
		draft.Questions[0].Attachments[0].FileID = strings.Repeat("f", 64)
		b, _ = json.Marshal(draft)
		if w := call("POST", "/admin/sets", b, admin, adminCSRF, nil); w.Code != 400 {
			t.Fatal("nonexistent reference accepted", w.Code)
		}
		if err := os.Remove(filepath.Join(root.Path, "uploads/attachments", upload.ID)); err != nil {
			t.Fatal(err)
		}
		missing := call("GET", download, nil, player, "", nil)
		if missing.Code != 404 || !strings.Contains(missing.Body.String(), "NOT_FOUND") {
			t.Fatal("missing attachment should return structured error", missing.Code, missing.Body.String())
		}

	})
	t.Run("resumable upload survives interruption and server restart", func(t *testing.T) {
		fingerprint := fmt.Sprintf("%x", sha256.Sum256(archive.Bytes()))
		createBody, _ := json.Marshal(ginUploadInput("large.tar", int64(archive.Len()), fingerprint))
		decodeUpload := func(w *httptest.ResponseRecorder) packageUpload {
			t.Helper()
			if w.Code != 200 && w.Code != 202 {
				t.Fatal(w.Code, w.Body.String())
			}
			var reply struct{ Data packageUpload }
			if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
				t.Fatal(err)
			}
			return reply.Data
		}
		if w := call("POST", "/admin/package-uploads", createBody, player, playerCSRF, nil); w.Code != 403 {
			t.Fatal("player allowed", w.Code)
		}
		upload := decodeUpload(call("POST", "/admin/package-uploads", createBody, admin, adminCSRF, nil))
		url := "/admin/package-uploads/" + upload.ID
		split := 1 << 20
		first := archive.Bytes()[:split]
		headers := map[string]string{"Content-Type": "application/octet-stream", "Upload-Offset": "0", "X-Chunk-SHA256": fmt.Sprintf("%x", sha256.Sum256(first))}
		upload = decodeUpload(call("PUT", url, first, admin, adminCSRF, headers))
		if upload.Offset != int64(split) {
			t.Fatal("wrong offset", upload.Offset)
		}
		if w := call("PUT", url, first, admin, adminCSRF, headers); w.Code != 409 {
			t.Fatal("duplicate chunk appended", w.Code)
		}
		if w := call("POST", url+"/complete", nil, admin, adminCSRF, nil); w.Code != 409 {
			t.Fatal("incomplete upload finalized", w.Code)
		}
		// Simulate a process dying after writing bytes but before committing its DB offset.
		path := filepath.Join(root.Path, "temp", "resume-"+upload.ID)
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte("uncommitted tail"))
		f.Close()
		h = New(a, root, Config{DockerEndpoint: "unix:///missing"})
		resumed := decodeUpload(call("POST", "/admin/package-uploads", createBody, admin, adminCSRF, nil))
		if resumed.ID != upload.ID || resumed.Offset != int64(split) {
			t.Fatal("resume lost", resumed)
		}
		if _, err := a.CreateUser(context.Background(), "", "other_admin", "Other", "test-password-123", "ADMIN", false); err != nil {
			t.Fatal(err)
		}
		other, otherCSRF := login("other_admin")
		for _, method := range []string{"GET", "PUT", "POST"} {
			target := url
			if method == "POST" {
				target += "/complete"
			}
			if w := call(method, target, nil, other, otherCSRF, nil); w.Code != 404 {
				t.Fatal("other owner accessible", method, w.Code)
			}
		}
		rest := archive.Bytes()[split:]
		headers["Upload-Offset"] = strconv.Itoa(split)
		if w := call("PUT", url, rest, admin, adminCSRF, headers); w.Code != 400 {
			t.Fatal("bad hash accepted", w.Code)
		}
		unchanged := decodeUpload(call("GET", url, nil, admin, "", nil))
		if unchanged.Offset != int64(split) {
			t.Fatal("failed chunk advanced offset")
		}
		headers["X-Chunk-SHA256"] = fmt.Sprintf("%x", sha256.Sum256(rest))
		upload = decodeUpload(call("PUT", url, rest, admin, adminCSRF, headers))
		if upload.Offset != int64(archive.Len()) {
			t.Fatal("upload incomplete")
		}
		upload = decodeUpload(call("POST", url+"/complete", nil, admin, adminCSRF, nil))
		deadline := time.Now().Add(5 * time.Second)
		for len(upload.Result) == 0 && time.Now().Before(deadline) {
			if upload.State == "error" {
				t.Fatal(upload.Error)
			}
			time.Sleep(10 * time.Millisecond)
			upload = decodeUpload(call("GET", url, nil, admin, "", nil))
		}
		if len(upload.Result) == 0 {
			t.Fatal("validation did not complete")
		}
		recovered := decodeUpload(call("POST", "/admin/package-uploads", createBody, admin, adminCSRF, nil))
		if recovered.ID != upload.ID || string(recovered.Result) != string(upload.Result) {
			t.Fatal("completed but unsaved package was not recovered")
		}
		again := decodeUpload(call("POST", url+"/complete", nil, admin, adminCSRF, nil))
		if string(again.Result) != string(upload.Result) {
			t.Fatal("completion not idempotent")
		}
		var result struct {
			Token       string                `json:"package_token"`
			Environment *environment.Manifest `json:"environment"`
		}
		if err := json.Unmarshal(upload.Result, &result); err != nil {
			t.Fatal(err)
		}
		draft := competition.Set{Title: "断点续传", StartsAt: x.StartsAt, EndsAt: x.EndsAt, Questions: []competition.Question{{Title: "Web", Difficulty: "EASY", Environment: result.Environment, PackageToken: result.Token, Subtasks: []competition.Subtask{{Title: "Flag", Points: 100, Flag: "flag{resume}"}}}}}
		body, _ := json.Marshal(draft)
		saved := decode(call("POST", "/admin/sets", body, admin, adminCSRF, nil))
		if !saved.Questions[0].PackageValidated {
			t.Fatal("package not attached")
		}
		if w := call("DELETE", "/admin/sets/"+saved.ID+"?version="+strconv.Itoa(saved.Version), nil, admin, adminCSRF, nil); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		// Advertising a size above the former 512 MiB limit must not be rejected.
		large, _ := json.Marshal(ginUploadInput("huge.tar", 20<<30, fingerprint))
		largeUpload := decodeUpload(call("POST", "/admin/package-uploads", large, admin, adminCSRF, nil))
		if largeUpload.Size != 20<<30 {
			t.Fatal("large upload rejected")
		}
	})
	uploadURL := "/admin/sets/" + x.ID + "/questions/" + x.Questions[0].ID + "/package"
	headers := map[string]string{"Content-Type": "application/x-tar", "X-Content-Version": strconv.Itoa(x.Version)}
	if w := call("POST", uploadURL, archive.Bytes(), player, playerCSRF, headers); w.Code != 403 {
		t.Fatal("player upload", w.Code)
	}
	if w := call("POST", uploadURL, []byte("not tar"), admin, adminCSRF, headers); w.Code != 400 {
		t.Fatal("invalid upload", w.Code, w.Body.String())
	}
	files, _ := os.ReadDir(filepath.Join(root.Path, "uploads/packages"))
	if len(files) != 0 {
		t.Fatal("invalid upload retained")
	}
	stale := x.Version
	x = decode(call("POST", uploadURL, archive.Bytes(), admin, adminCSRF, headers))
	if x.Version != stale+1 || !x.Questions[0].PackageValidated || len(x.Questions[0].Environment.Services) != 2 {
		t.Fatal("package not attached", x)
	}
	if w := call("POST", uploadURL, archive.Bytes(), admin, adminCSRF, headers); w.Code != 409 {
		t.Fatal("stale upload accepted", w.Code)
	}
	files, _ = os.ReadDir(filepath.Join(root.Path, "uploads/packages"))
	if len(files) != 1 {
		t.Fatal("upload orphan", len(files))
	}
	statusBody := []byte(fmt.Sprintf(`{"status":"PUBLISHED","version":%d}`, x.Version))
	verifyURL := "/admin/sets/" + x.ID + "/questions/" + x.Questions[0].ID + "/verify"
	verifyBody := []byte(fmt.Sprintf(`{"version":%d}`, x.Version))
	for _, tc := range []struct {
		cookie *http.Cookie
		csrf   string
		want   int
	}{{nil, "", 401}, {player, playerCSRF, 403}, {admin, "", 403}} {
		if w := call("POST", verifyURL, verifyBody, tc.cookie, tc.csrf, nil); w.Code != tc.want {
			t.Fatal("verification permission", w.Code)
		}
	}
	if w := call("POST", "/admin/sets/wrong-set/questions/"+x.Questions[0].ID+"/verify", verifyBody, admin, adminCSRF, nil); w.Code != 404 {
		t.Fatal("cross-set verification", w.Code)
	}
	if w := call("POST", verifyURL, verifyBody, admin, adminCSRF, nil); w.Code != 409 {
		t.Fatal("unreachable Engine accepted verification", w.Code)
	}
	if w := call("POST", "/admin/sets/"+x.ID+"/status", statusBody, admin, adminCSRF, nil); w.Code != 400 {
		t.Fatal("runtime-unverified set published", w.Code)
	}
	// Remove environment, then publish the static question.
	x.Questions[0].Environment = nil
	body, _ = json.Marshal(x)
	x = decode(call("PUT", "/admin/sets/"+x.ID, body, admin, adminCSRF, nil))
	files, _ = os.ReadDir(filepath.Join(root.Path, "uploads/packages"))
	if len(files) != 0 {
		t.Fatal("old package not removed")
	}
	statusBody = []byte(fmt.Sprintf(`{"status":"PUBLISHED","version":%d}`, x.Version))
	x = decode(call("POST", "/admin/sets/"+x.ID+"/status", statusBody, admin, adminCSRF, nil))
	w := call("GET", "/sets/"+x.ID, nil, player, "", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "flag{http}") || strings.Contains(w.Body.String(), "flag_hash") {
		t.Fatal("public response", w.Code, w.Body.String())
	}
	submitURL := "/subtasks/" + x.Questions[0].Subtasks[0].ID + "/submissions"
	if w = call("POST", submitURL, []byte(`{"flag":"flag{http}"}`), admin, adminCSRF, nil); w.Code != 403 {
		t.Fatal("admin score allowed", w.Code)
	}
	if w = call("POST", submitURL, []byte(`{"flag":"flag{http}"}`), player, playerCSRF, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"awarded_points":100`) {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = call("POST", submitURL, []byte(`{"flag":"flag{http}"}`), player, playerCSRF, nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"awarded_points":0`) {
		t.Fatal("repeat score", w.Code, w.Body.String())
	}
	statsURL := "/admin/sets/" + x.ID + "/solve-statistics"
	if w = call("GET", statsURL, nil, player, "", nil); w.Code != 403 {
		t.Fatal("statistics accessible to player", w.Code)
	}
	w = call("GET", statsURL, nil, admin, "", nil)
	var stats struct {
		Data struct{ Items []competition.PlayerScores }
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &stats) != nil || len(stats.Data.Items) == 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	first := stats.Data.Items[0]
	if first.Points != 100 || first.ByQuestion[x.Questions[0].ID] != 100 || first.BySubtask[x.Questions[0].Subtasks[0].ID] != 100 {
		t.Fatal("incorrect competition or question score", first)
	}
	if w = call("GET", "/sets/"+x.ID+"/leaderboard", nil, player, "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"points":100`) {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = call("GET", "/sets/"+x.ID+"/submissions", nil, player, "", nil); w.Code != 200 || strings.Contains(w.Body.String(), "flag{http}") {
		t.Fatal(w.Code, w.Body.String())
	}
	if w = call("PUT", "/admin/sets/"+x.ID, body, admin, adminCSRF, nil); w.Code != 409 {
		t.Fatal("published edit", w.Code)
	}
	t.Run("delete one archived competition", func(t *testing.T) {
		path := "/admin/sets/" + x.ID
		url := path + "?version=" + strconv.Itoa(x.Version)
		if w := call("DELETE", url, nil, admin, adminCSRF, nil); w.Code != 409 {
			t.Fatal("published activity deletion", w.Code, w.Body.String())
		}
		closeBody := []byte(fmt.Sprintf(`{"status":"CLOSED","version":%d}`, x.Version))
		closed := decode(call("POST", path+"/status", closeBody, admin, adminCSRF, nil))
		if w := call("DELETE", url, nil, admin, adminCSRF, nil); w.Code != 409 {
			t.Fatal("stale activity deletion", w.Code, w.Body.String())
		}
		url = path + "?version=" + strconv.Itoa(closed.Version)
		if w := call("DELETE", url, nil, player, playerCSRF, nil); w.Code != 403 {
			t.Fatal("player deleted activity", w.Code)
		}
		archiveBody, _ := json.Marshal(competition.ActivityArchiveInput{SetID: x.ID, Kind: "COMPETITION"})
		w := call("POST", "/admin/activity-archives", archiveBody, admin, adminCSRF, nil)
		var archive struct{ Data struct{ ID string } }
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &archive) != nil || archive.Data.ID == "" {
			t.Fatal(w.Code, w.Body.String())
		}
		other := decode(call("POST", "/admin/sets", []byte(`{"title":"另一场竞赛","starts_at":1,"ends_at":2}`), admin, adminCSRF, nil))
		if w = call("DELETE", url, nil, admin, adminCSRF, nil); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		if w = call("GET", "/sets/"+x.ID, nil, admin, "", nil); w.Code != 404 {
			t.Fatal("deleted activity still available", w.Code)
		}
		if w = call("GET", "/sets/"+other.ID, nil, admin, "", nil); w.Code != 200 {
			t.Fatal("other activity unavailable", w.Code)
		}
		w = call("GET", "/admin/activity-archives/"+archive.Data.ID, nil, admin, "", nil)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"set_id":""`) || !strings.Contains(w.Body.String(), `"title":"Web"`) || !strings.Contains(w.Body.String(), `"points":100`) {
			t.Fatal("archive snapshot after deletion", w.Code, w.Body.String())
		}
	})
	t.Run("instantiate catalog resource", func(t *testing.T) {
		// Legacy entries without a saved configuration still obtain it from the ZIP.
		resource := []byte(`{"title":"Catalog title","category":"WEB","difficulty":"EASY"}`)
		w := call("POST", resources, resource, admin, adminCSRF, nil)
		var saved struct{ Data competition.QuestionResource }
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &saved) != nil {
			t.Fatal(w.Body.String())
		}
		url := resources + "/" + saved.Data.ID + "/instances?version=1"
		headers := map[string]string{"Content-Type": "application/zip", "Idempotency-Key": strings.Repeat("a", 32)}
		bundle := func(manifest string, files map[string][]byte) []byte {
			t.Helper()
			var body bytes.Buffer
			z := zip.NewWriter(&body)
			files["info.yaml"] = []byte(manifest)
			for name, data := range files {
				entry, err := z.Create("nested/" + name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = entry.Write(data); err != nil {
					t.Fatal(err)
				}
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			return body.Bytes()
		}
		const config = `schema_version: 2
general: {background_description: Background, scenario_description: Scenario}
attachments: [guide.txt]
problems: [{id: one, name: One, attachments: [part.txt], answer: secret-answer}]
writeup: {file: answer.pdf, test_files: [test.txt]}
`
		files := map[string][]byte{"guide.txt": []byte("guide"), "part.txt": []byte("part"), "answer.pdf": []byte("%PDF-fixture"), "test.txt": []byte("private")}
		post := func(body []byte, want int) string {
			t.Helper()
			w := call("POST", url, body, admin, adminCSRF, headers)
			if w.Code != want {
				t.Fatalf("instance returned %d: %s", w.Code, w.Body.String())
			}
			var res struct{ Data struct{ ID string } }
			if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
				t.Fatal(err)
			}
			return res.Data.ID
		}
		body := bundle(config, files)
		if w := call("POST", url, body, player, playerCSRF, headers); w.Code != 403 {
			t.Fatal("player instantiated resource", w.Code)
		}
		if w := call("POST", url, body, admin, "", headers); w.Code != 403 {
			t.Fatal("missing CSRF", w.Code)
		}
		if w := call("POST", strings.Replace(url, "version=1", "version=2", 1), body, admin, adminCSRF, headers); w.Code != 409 {
			t.Fatal("stale revision", w.Code)
		}
		before, _ := os.ReadDir(filepath.Join(root.Path, "uploads/attachments"))
		post(bundle(config, map[string][]byte{}), 400)
		post(bundle(strings.Replace(config, "[guide.txt]", "[info.yaml]", 1), files), 400)
		post(bundle(config+"containers: [part.txt]", files), 400)
		post(bundle(config+"containers: [invalid.tar]", map[string][]byte{"guide.txt": {}, "part.txt": {}, "answer.pdf": []byte("%PDF-"), "test.txt": {}, "invalid.tar": []byte("invalid")}), 400)
		after, _ := os.ReadDir(filepath.Join(root.Path, "uploads/attachments"))
		if len(after) != len(before) {
			t.Fatal("failed import leaked files")
		}
		id := post(body, 201)
		if id == "" || post(body, 200) != id {
			t.Fatal("retry created a different instance")
		}
		instance := decode(call("GET", "/sets/"+id, nil, admin, "", nil))
		q := instance.Questions[0]
		if !instance.Library || q.Title != "Catalog title" || q.Description != "Background\n\nScenario" || q.Subtasks[0].Flag != "secret-answer" || q.Subtasks[0].Points != 100 || q.SolutionDocument == nil {
			t.Fatal("incomplete instantiated question", instance)
		}
		var original string
		if err := db.QueryRow("SELECT archive_file FROM question_instance_origins WHERE set_id=?", id).Scan(&original); err != nil {
			t.Fatal(err)
		}
		if w := call("GET", "/attachments/"+original, nil, admin, "", nil); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), body) {
			t.Fatal("original ZIP unavailable")
		}
		contest := competition.Set{Title: "Instance contest", EndsAt: time.Now().Add(time.Hour).UnixMilli(), Questions: []competition.Question{{SourceID: q.ID}}}
		selection, _ := json.Marshal(contest)
		contest = decode(call("POST", "/admin/sets", selection, admin, adminCSRF, nil))
		decode(call("POST", "/admin/sets/"+contest.ID+"/status", []byte(`{"status":"PUBLISHED","version":1}`), admin, adminCSRF, nil))
		public := decode(call("GET", "/sets/"+contest.ID, nil, player, "", nil)).Questions[0]
		if public.SolutionDocument != nil || public.Subtasks[0].Flag != "" || len(public.Attachments) != 1 || len(public.Subtasks[0].Attachments) != 1 {
			t.Fatal("wrong player projection")
		}
		for fileID, want := range map[string]string{public.Attachments[0].FileID: "guide", public.Subtasks[0].Attachments[0].FileID: "part"} {
			if w := call("GET", "/attachments/"+fileID, nil, player, "", nil); w.Code != 200 || w.Body.String() != want {
				t.Fatal("failed public download")
			}
		}
		if w := call("GET", "/attachments/"+original, nil, player, "", nil); w.Code != 404 {
			t.Fatal("private archive accessible to player")
		}
		files["env.tar"] = archive.Bytes()
		files["extra.tar"] = archive.Bytes()
		withEnv := strings.Replace(config, "id: one,", "id: one, containers: [extra.tar],", 1) + "containers: [env.tar]"
		id = post(bundle(withEnv, files), 201)
		q = decode(call("GET", "/sets/"+id, nil, admin, "", nil)).Questions[0]
		if !q.PackageValidated || q.Environment == nil || len(q.Environment.Services) != 4 || len(q.Subtasks[0].ServiceKeys) != 4 {
			t.Fatal("merged service bindings missing", q.Environment, q.Subtasks)
		}

		// A normal catalog save must take precedence over the original ZIP.
		const originalManifest = `schema_version: 2
general: {name: Original}
attachments: [old.txt]
problems: [{id: one, name: One, answer: ''}, {id: two, name: Two, answer: old}, {id: removed, name: Removed}]
`
		zipBody := bundle(originalManifest, map[string][]byte{"guide.txt": []byte("guide"), "old.txt": []byte("old")})
		update := []byte(`{"version":1,"title":"Edited","category":"WEB","difficulty":"EASY","config":{"attachments":["guide.txt"],"problems":[{"id":"two","name":"Two","answer":"replacement"},{"id":"one","name":"One","answer":"filled"}]}}`)
		resourcePath := resources + "/" + saved.Data.ID
		if w := call("PUT", resourcePath, update, admin, adminCSRF, nil); w.Code != 200 {
			t.Fatal(w.Body.String())
		}
		post(zipBody, 409)
		url = resourcePath + "/instances?version=2"
		post(bundle(originalManifest, map[string][]byte{"old.txt": []byte("old")}), 400)
		id = post(zipBody, 201)
		q = decode(call("GET", "/sets/"+id, nil, admin, "", nil)).Questions[0]
		if q.Title != "Edited" || len(q.Subtasks) != 2 || q.Subtasks[0].Title != "Two" || q.Subtasks[0].Flag != "replacement" || q.Subtasks[1].Title != "One" || q.Subtasks[1].Flag != "filled" {
			t.Fatal("instance did not retain the saved title, subtask order and answers")
		}
		if len(q.Attachments) != 1 || q.Attachments[0].Name != "guide.txt" {
			t.Fatal("instance did not use the saved attachment selection")
		}
	})
}

// Kept as a small JSON map to exercise the public wire format.
func ginUploadInput(name string, size int64, fingerprint string) map[string]any {
	return map[string]any{"name": name, "size": size, "fingerprint": fingerprint}
}
