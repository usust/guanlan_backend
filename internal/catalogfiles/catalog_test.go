package catalogfiles

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"guanlan/internal/database"
)

func TestCatalogRoundTrip(t *testing.T) {
	ctx := context.Background()
	open := func() (*sql.DB, string, *Store) {
		t.Helper()
		dir := t.TempDir()
		db, err := database.Open(filepath.Join(dir, "test.db"), "test")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		store := NewStore(db, dir)
		if err = store.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		return db, dir, store
	}
	source, dir, store := open()
	target, targetDir, _ := open()
	_, err := source.Exec(`BEGIN;
 INSERT INTO knowledge_points(name,parent_name,position) VALUES('parent',NULL,2),('child','parent',1);
 INSERT INTO question_resources(number,id,created_at,version,manifest_code) VALUES(17,'res',100,2,'legacy-id');
 INSERT INTO question_resource_versions(resource_id,version,action,change_note,snapshot_json,deleted,actor_id,created_at,listed) VALUES('res',1,'CREATE','first','{"version_label":"v1"}',0,NULL,100,1),('res',2,'UPDATE','second','{"title":"赛题","locations":["旧目录"],"config":{"problems":[{"id":"p1","name":"小题","answer":"001"}]}}',0,NULL,101,1);
 INSERT INTO activity_archives VALUES('archive',NULL,'活动','COMPETITION',10,20,'','',30);
 INSERT INTO activity_archive_questions VALUES('archive',1,'用题',200,'previous-instance','res',1);
 COMMIT;`)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, kind := range []string{"question-attributes", "question-resources", "activity-archives"} {
		file, err := os.ReadFile(filepath.Join(dir, kind+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		files[kind] = file
		if kind == "activity-archives" {
			if err = Import(ctx, source, kind, bytes.NewReader(file)); err != nil {
				t.Fatal(err)
			}
		}
		if err = Import(ctx, target, kind, bytes.NewReader(file)); err != nil {
			t.Fatalf("import %s: %v", kind, err)
		}
		got, err := Export(ctx, target, kind)
		if err != nil || !bytes.Equal(got, file) {
			t.Fatalf("%s changed in transfer: %v", kind, err)
		}
	}
	// Start with pre-existing files, including an archive pointing at an older resource revision.
	// Changes to several files must take effect together, even if the archive is invalid.
	for _, kind := range catalogOrder {
		if err = os.WriteFile(filepath.Join(targetDir, kind+".yaml"), files[kind], 0600); err != nil {
			t.Fatal(err)
		}
	}
	restarted := NewStore(target, targetDir)
	if err = restarted.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	replaceFile := func(kind, before, after string) {
		t.Helper()
		data := bytes.Replace(files[kind], []byte(before), []byte(after), 1)
		if bytes.Equal(files[kind], data) {
			t.Fatal("fixture does not contain", before)
		}
		if err := os.WriteFile(filepath.Join(targetDir, kind+".yaml"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	replaceFile("question-resources", "赛题", "从配置读取的题名")
	replaceFile("activity-archives", "resource_version: 1", "resource_version: 100")
	if err = restarted.Refresh(ctx); !errors.Is(err, ErrInvalid) {
		t.Fatal("accepted a missing resource version", err)
	}
	data, err := Export(ctx, target, "question-resources")
	if err != nil || !bytes.Equal(data, files["question-resources"]) {
		t.Fatal("partial reload", err)
	}
	replaceFile("activity-archives", "title: 活动", "title: 新的归档")
	if err = restarted.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[string]string{"question-resources": "从配置读取的题名", "activity-archives": "新的归档"} {
		data, err := Export(ctx, target, kind)
		if err != nil || !bytes.Contains(data, []byte(want)) {
			t.Fatal(kind, err)
		}
	}
	for _, kind := range []string{"question-resources", "activity-archives"} {
		if err = os.WriteFile(filepath.Join(targetDir, kind+".yaml"), files[kind], 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err = restarted.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	// Resources may be restored repeatedly while an archive references a historical version.
	if err = Import(ctx, target, "question-resources", bytes.NewReader(files["question-resources"])); err != nil {
		t.Fatal(err)
	}
	empty := "schema_version: 1\nkind: question-resources\ndata:\n  question_resources: []\n  question_resource_versions: []\n"
	badAttrs := strings.Replace(string(files["question-attributes"]), "parent_name: parent", "parent_name: child", 1)
	for _, tc := range []struct{ kind, file string }{{"question-resources", empty}, {"activity-archives", string(files["question-attributes"])}, {"activity-archives", string(files["activity-archives"]) + "---\n{}\n"}, {"question-attributes", badAttrs}} {
		if err = Import(ctx, target, tc.kind, strings.NewReader(tc.file)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted invalid %s: %v", tc.kind, err)
		}
		got, err := Export(ctx, target, tc.kind)
		if err != nil || !bytes.Equal(got, files[tc.kind]) {
			t.Fatalf("failed import changed %s", tc.kind)
		}
	}
}
