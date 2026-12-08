package api

import (
	"bytes"
	"context"
	"guanlan/internal/auth"
	"guanlan/internal/database"
	"guanlan/internal/storage"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestSystemReset(t *testing.T) {
	path, _ := filepath.EvalSymlinks(t.TempDir())
	root, err := storage.Open(path)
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
	service := auth.New(db)
	for _, name := range []string{"admin", "player"} {
		role := "PLAYER"
		if name == "admin" {
			role = "ADMIN"
		}
		if _, err = service.CreateUser(context.Background(), "", name, name, "test-password-123", role, name == "admin"); err != nil {
			t.Fatal(err)
		}
	}
	_, token, csrf, err := service.Login(context.Background(), "admin", "test-password-123")
	if err != nil {
		t.Fatal(err)
	}
	_, player, pc, _ := service.Login(context.Background(), "player", "test-password-123")
	handler := New(service, root, Config{DockerEndpoint: "unix:///nonexistent"})
	call := func(session, csrf, body string) int {
		req := httptest.NewRequest("POST", "/api/v1/admin/system/reset", bytes.NewBufferString(body))
		req.AddCookie(&http.Cookie{Name: "huashan_session", Value: session})
		req.Header.Set("X-CSRF-Token", csrf)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}
	for _, tc := range []struct {
		token, csrf, body string
		code              int
	}{
		{"", "", `{"confirmation":"重置系统"}`, 401}, {player, pc, `{"confirmation":"重置系统"}`, 403}, {token, "", `{"confirmation":"重置系统"}`, 403}, {token, csrf, `{}`, 400},
	} {
		if code := call(tc.token, tc.csrf, tc.body); code != tc.code {
			t.Fatalf("got %d want %d", code, tc.code)
		}
	}
	if _, err = db.Exec(`INSERT INTO challenge_sets VALUES('set','测试','说明','DRAFT',1,2,1,1,1); INSERT INTO knowledge_points(name,parent_name) VALUES('root',NULL),('child','root');
 INSERT INTO challenges(id,set_id,title,description,category,difficulty,position,environment_json,tags_json) VALUES('question','set','题目','说明','WEB','EASY',0,'{}','["root"]');
 INSERT INTO subtasks(id,challenge_id,title,content,points,service_key,flag_text,position) VALUES('subtask','question','子题','内容',100,'','flag{fixture}',0);
 INSERT INTO submissions(id,user_id,subtask_id,correct,created_at) SELECT 'submission',id,'subtask',1,1 FROM users WHERE username='player';
 INSERT INTO solves(user_id,subtask_id,submission_id,points,solved_at) SELECT id,'subtask','submission',100,1 FROM users WHERE username='player'`); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(path, "uploads/attachments/test.txt")
	if err = os.WriteFile(file, []byte("content"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"confirmation":"重置系统"}`, `{"confirmation":"重置系统","groups":["unknown"]}`, `{"confirmation":"重置系统","groups":["content","results","runtime"]}`} {
		if code := call(token, csrf, body); code != 400 {
			t.Fatalf("invalid groups status %d", code)
		}
	}
	// A stale page that still offers taxonomy must not delete any selected group.
	if code := call(token, csrf, `{"confirmation":"重置系统","groups":["results","taxonomy"]}`); code != 400 {
		t.Fatalf("protected taxonomy reset status %d", code)
	}
	var intact int
	if err = db.QueryRow(`SELECT count(*) FROM submissions WHERE id='submission'`).Scan(&intact); err != nil || intact != 1 {
		t.Fatal("rejected request deleted results", intact, err)
	}
	if code := call(token, csrf, `{"confirmation":"重置系统","groups":["results"]}`); code != 200 {
		t.Fatalf("results reset status %d", code)
	}
	for table, want := range map[string]int{"submissions": 0, "solves": 0, "users": 2, "challenges": 1, "sessions": 2} {
		var n int
		if err = db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != want {
			t.Fatalf("results reset %s: got %d want %d err %v", table, n, want, err)
		}
	}
	for _, group := range []string{"branding", "logs", "backups"} {
		target := filepath.Join(path, group, "test.txt")
		if group == "branding" {
			target = filepath.Join(path, "config/platform.json")
		}
		if err = os.WriteFile(target, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
		if code := call(token, csrf, `{"confirmation":"重置系统","groups":["`+group+`"]}`); code != 200 {
			t.Fatalf("%s reset status %d", group, code)
		}
		if _, err = os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("%s file retained", group)
		}
		if _, err = os.Stat(file); err != nil {
			t.Fatal("unselected attachment deleted", err)
		}
	}
	// Removing users preserves content and classifications when those groups are not selected.
	if _, err = db.Exec("INSERT INTO question_types(name) VALUES('保留类型')"); err != nil {
		t.Fatal(err)
	}
	if code := call(token, csrf, `{"confirmation":"重置系统","groups":["users","results","runtime"]}`); code != 200 {
		t.Fatalf("users reset status %d", code)
	}
	for table, want := range map[string]int{"users": 1, "challenges": 1, "sessions": 0} {
		var n int
		if err = db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != want {
			t.Fatalf("users reset %s: got %d want %d err %v", table, n, want, err)
		}
	}
	_, token, csrf, err = service.Login(context.Background(), "admin", "test-password-123")
	if err != nil {
		t.Fatal(err)
	}

	// A staged package may still be used by a question. Only unbound paths and
	// their completed uploads may be removed by the independent cleanup option.
	bound, unused := auth.RandomToken(), auth.RandomToken()
	for _, id := range []string{bound, unused} {
		if _, err = db.Exec(`INSERT INTO staged_packages SELECT ?,id,'{}',?,'sha',1 FROM users WHERE username='admin'`, id, id+".tar"); err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(`INSERT INTO package_uploads(id,actor_id,fingerprint,name,size,state,updated_at) SELECT ?,id,?,'file',1,'done',1 FROM users WHERE username='admin'`, id, id); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(path, "uploads/packages", id+".tar"), []byte("package"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec(`UPDATE challenges SET package_path=? WHERE id='question'`, bound+".tar"); err != nil {
		t.Fatal(err)
	}
	if code := call(token, csrf, `{"confirmation":"重置系统","groups":["staged_packages"]}`); code != 200 {
		t.Fatal("staged packages", code)
	}
	for _, table := range []string{"staged_packages", "package_uploads", "challenges"} {
		var n int
		if err = db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 1 {
			t.Fatal(table, n, err)
		}
	}
	if _, err = os.Stat(filepath.Join(path, "uploads/packages", unused+".tar")); !os.IsNotExist(err) {
		t.Fatal("unbound package", err)
	}
	if _, err = os.Stat(filepath.Join(path, "uploads/packages", bound+".tar")); err != nil {
		t.Fatal("bound package", err)
	}
	if _, err = db.Exec(`INSERT INTO challenge_sets VALUES('lib','source','','DRAFT',1,2,1,0,0); INSERT INTO question_library VALUES('lib');
 INSERT INTO challenges(id,set_id,title,description,category,difficulty,position,environment_json) VALUES('src','lib','source','','','',0,'null'); UPDATE challenges SET source_id='src' WHERE id='question'`); err != nil {
		t.Fatal(err)
	}
	const snapshot = `{"title":"共享赛题","category":"保留类型","difficulty":"EASY","locations":["resource.zip"]}`
	if _, err = db.Exec(`BEGIN;
 UPDATE difficulties SET name='自定义入门' WHERE code='EASY';
 INSERT INTO question_resources(id,created_at) VALUES('resource',1);
 INSERT INTO question_resource_versions(resource_id,version,action,change_note,snapshot_json,deleted,created_at) VALUES('resource',1,'CREATE','',?,0,1);
 INSERT INTO activity_archives VALUES('archive','set','历史活动','COMPETITION',1,2,'','',2);
 INSERT INTO activity_archive_questions(archive_id,position,title,resource_id,resource_version) VALUES('archive',1,'共享赛题','resource',1);
 COMMIT`, snapshot); err != nil {
		t.Fatal(err)
	}
	if code := call(token, csrf, `{"confirmation":"重置系统","groups":["question","competition","staged_packages","logs"]}`); code != 200 {
		t.Fatal("combined reset", code)
	}
	for _, table := range []string{"staged_packages", "package_uploads", "challenge_sets", "audit_logs", "instance_file_cleanup"} {
		var n int
		if err = db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatal(table, n, err)
		}
	}
	if _, err = os.Stat(filepath.Join(path, "uploads/packages", bound+".tar")); !os.IsNotExist(err) {
		t.Fatal("package after combined reset", err)
	}

	if code := call(token, csrf, `{"confirmation":"重置系统","groups":["question","competition","staged_packages","results","users","runtime","branding","logs","backups"]}`); code != 200 {
		t.Fatalf("reset status %d", code)
	}
	for _, table := range []string{"sessions", "challenge_sets", "audit_logs"} {
		var n int
		if err = db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s: count %d err %v", table, n, err)
		}
	}
	var n int
	db.QueryRow("SELECT count(*) FROM users").Scan(&n)
	if n != 1 {
		t.Fatal("unexpected users", n)
	}
	for _, query := range []string{
		`SELECT count(*) FROM knowledge_points WHERE name='child' AND parent_name='root'`,
		`SELECT count(*) FROM question_types WHERE name='保留类型'`,
		`SELECT count(*) FROM difficulties WHERE code='EASY' AND name='自定义入门'`,
		`SELECT count(*) FROM activity_archives WHERE id='archive' AND title='历史活动' AND set_id IS NULL`,
		`SELECT count(*) FROM activity_archive_questions WHERE archive_id='archive' AND resource_id='resource' AND resource_version=1`,
	} {
		if err = db.QueryRow(query).Scan(&n); err != nil || n != 1 {
			t.Fatal(query, n, err)
		}
	}
	var saved string
	if err = db.QueryRow(`SELECT snapshot_json FROM current_question_resources WHERE id='resource' AND version=1 AND deleted=0`).Scan(&saved); err != nil || saved != snapshot {
		t.Fatal("resource version changed", saved, err)
	}
	if _, err = os.Stat(file); err != nil {
		t.Fatal("unrelated file removed", err)
	}
	if _, token, _, err = service.Login(context.Background(), "admin", "test-password-123"); err != nil {
		t.Fatal("cannot log back in", err)
	}
	// Verify the retained configuration through the same read routes as the three menus.
	for route, text := range map[string]string{
		"/admin/question-types":              "保留类型",
		"/admin/question-resources/resource": "resource.zip",
		"/admin/activity-archives/archive":   "共享赛题",
	} {
		req := httptest.NewRequest("GET", "/api/v1"+route, nil)
		req.AddCookie(&http.Cookie{Name: "huashan_session", Value: token})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(text)) {
			t.Fatalf("retained data unavailable at %s: %d %s", route, w.Code, w.Body.String())
		}
	}

}
