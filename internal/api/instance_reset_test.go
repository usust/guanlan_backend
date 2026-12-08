package api

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"guanlan/internal/auth"
	"guanlan/internal/database"
	"guanlan/internal/runtime"
	"guanlan/internal/storage"
)

func TestBulkInstanceReset(t *testing.T) {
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
	manager, err := runtime.NewManager(db, path, root.PlatformID, "unix:///nonexistent")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{auth: auth.New(db), root: root, runtime: manager, packageSlots: make(chan struct{}, 1)}
	router := gin.New()
	router.POST("/instances", s.resetInstances)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	count := func(query string, want int) {
		t.Helper()
		var n int
		if err := db.QueryRow(query).Scan(&n); err != nil || n != want {
			t.Fatalf("%s: got %d want %d: %v", query, n, want, err)
		}
	}
	exec(`INSERT INTO users VALUES('player','player','Player','','PLAYER','ACTIVE',0)`)
	for _, id := range []string{"library", "one", "two", "keep"} {
		exec(`INSERT INTO challenge_sets VALUES(?,?, '','CLOSED',1,2,1,1,1)`, id, id)
		exec(`INSERT INTO challenges(id,set_id,title,description,category,difficulty,position,environment_json) VALUES(?,?,?,'','','',0,'null')`, id, id, id)
		exec(`INSERT INTO subtasks(id,challenge_id,title,content,points,service_key,position) VALUES(?,?,'','',1,'',0)`, id+"-task", id)
		exec(`INSERT INTO submissions VALUES(?,'player',?,1,0)`, id, id+"-task")
		exec(`INSERT INTO solves VALUES('player',?,?,1,0)`, id+"-task", id)
		exec(`INSERT INTO runtime_verifications VALUES(?,'','','',1)`, id)
	}
	exec(`INSERT INTO question_library VALUES('library'); UPDATE challenges SET source_id='library' WHERE id IN ('one','two'); INSERT INTO runtime_instances VALUES('kept-runtime','player','keep-task','RUNNING','[]',10)`)
	private, shared, pkg := auth.RandomToken(), auth.RandomToken(), auth.RandomToken()+".tar"
	archive := auth.RandomToken()
	for _, file := range []string{private, shared, archive} {
		exec(`INSERT INTO attachment_uploads(id,actor_id,fingerprint,name,size,state,updated_at) VALUES(?,'player',?,'file',1,'done',0)`, file, file)
		if err = os.WriteFile(filepath.Join(path, "uploads/attachments", file), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	exec(`BEGIN;
 INSERT INTO question_resources(id,created_at) VALUES('resource',1);
 INSERT INTO question_resource_versions(resource_id,version,action,change_note,snapshot_json,deleted,created_at) VALUES('resource',1,'CREATE','','{}',0,1);
 COMMIT`)
	exec(`INSERT INTO question_instance_origins VALUES('library','resource',1,?,'request')`, archive)
	exec(`UPDATE challenges SET attachments_json=json_array(json_object('file_id',?)) WHERE id='keep'`, shared)
	exec(`INSERT INTO subtask_resources VALUES('library-task',json_array(json_object('file_id',?),json_object('file_id',?)),'[]')`, private, shared)
	exec(`UPDATE challenges SET package_path=? WHERE id='library'`, pkg)
	if err = os.WriteFile(filepath.Join(path, "uploads/packages", pkg), []byte("pkg"), 0600); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO activity_archives VALUES('archive','one','snapshot','COMPETITION',1,2,'','',2)`)
	remove := func(body gin.H, wantStatus, wantCount int) {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", "/instances", bytes.NewReader(raw)))
		if w.Code != wantStatus {
			t.Fatalf("reset status %d: %s", w.Code, w.Body)
		}
		if wantStatus == 200 {
			var result struct{ Data struct{ Deleted int } }
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Data.Deleted != wantCount {
				t.Fatalf("reset count: %s", w.Body)
			}
		}
	}
	clear := func(kind string, n int) {
		t.Helper()
		remove(gin.H{"confirmation": "重置系统", "kind": kind}, 200, n)
	}
	remove(gin.H{"kind": "question"}, 400, 0)
	remove(gin.H{"confirmation": "重置系统", "kind": "all"}, 400, 0)
	remove(gin.H{"confirmation": "重置系统", "instances": []string{"library"}}, 400, 0)
	count(`SELECT count(*) FROM challenge_sets`, 4)
	clear("question", 1)
	count(`SELECT count(*) FROM challenge_sets`, 3)
	count(`SELECT count(*) FROM challenge_sets WHERE version=2 AND id IN ('one','two')`, 2)
	count(`SELECT count(*) FROM activity_archives WHERE set_id='one'`, 1)
	for _, table := range []string{"challenges", "subtasks", "submissions", "solves", "runtime_verifications", "runtime_instances", "attachment_uploads"} {
		count("SELECT count(*) FROM "+table, 1)
	}
	clear("question", 0)
	count(`SELECT count(*) FROM instance_file_cleanup`, 0)
	count(`SELECT count(*) FROM question_instance_origins`, 0)
	count(`SELECT count(*) FROM current_question_resources`, 1)
	for _, file := range []string{filepath.Join("uploads/attachments", private), filepath.Join("uploads/attachments", archive), filepath.Join("uploads/packages", pkg)} {
		if _, err = os.Stat(filepath.Join(path, file)); !os.IsNotExist(err) {
			t.Fatalf("expected file removed: %s %v", file, err)
		}
	}
	if _, err = os.Stat(filepath.Join(path, "uploads/attachments", shared)); err != nil {
		t.Fatal(err)
	}
	// Repopulate the library and reference it from a competition; clearing all competitions leaves the source intact.
	exec(`INSERT INTO challenge_sets VALUES('source','source','','DRAFT',1,2,1,1,1); INSERT INTO question_library VALUES('source');
 INSERT INTO challenges(id,set_id,title,description,category,difficulty,position,environment_json) VALUES('src','source','source','','','',0,'null'); UPDATE challenges SET source_id='src' WHERE id='keep'`)
	// Docker is offline. Content remains intact if a scoped container cannot be cleaned up.
	remove(gin.H{"confirmation": "重置系统", "kind": "competition"}, 500, 0)
	count(`SELECT count(*) FROM challenge_sets`, 4)
	exec(`DELETE FROM runtime_instances WHERE id='kept-runtime'`)
	clear("competition", 3)
	clear("competition", 0)
	count(`SELECT count(*) FROM challenge_sets`, 1)
	count(`SELECT count(*) FROM challenges WHERE id='src'`, 1)
	count(`SELECT count(*) FROM solves`, 0)
	count(`SELECT count(*) FROM activity_archives WHERE set_id IS NULL`, 1)

}
