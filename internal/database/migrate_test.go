package database

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func legacyDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ddl := strings.ReplaceAll(strings.ReplaceAll(initialSQL, "CREATE TABLE ", "CREATE TABLE IF NOT EXISTS "), "CREATE INDEX ", "CREATE INDEX IF NOT EXISTS ")
	if _, err = db.Exec(ddl + `; INSERT INTO metadata VALUES('platform_id','p'); PRAGMA user_version=1;
 INSERT INTO users VALUES('u','alice','Alice','hash','PLAYER','ACTIVE',123);
 INSERT INTO sessions VALUES('token','u','csrf',456);
 INSERT INTO audit_logs VALUES('a','u','created','u',123);`); err != nil {
		t.Fatal(err)
	}
	return db
}

func scalar(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLegacyMigrationPreservesData(t *testing.T) {
	db := legacyDB(t)
	for i := 0; i < 2; i++ {
		if err := migrate(db, "p", []migration{{initialSQL}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"users", "sessions", "audit_logs", "schema_migrations"} {
		if scalar(t, db, "SELECT count(*) FROM "+table) != 1 {
			t.Fatalf("lost or duplicated %s", table)
		}
	}
	var hash string
	if err := db.QueryRow("SELECT password_hash FROM users WHERE id='u'").Scan(&hash); err != nil || hash != "hash" {
		t.Fatal("credential changed", err)
	}
}

func TestRejectedMigrationDoesNotWrite(t *testing.T) {
	for _, kind := range []string{"identity", "incomplete", "future"} {
		t.Run(kind, func(t *testing.T) {
			db := legacyDB(t)
			id := "p"
			switch kind {
			case "identity":
				id = "other"
			case "incomplete":
				if _, err := db.Exec("DROP INDEX sessions_expiry"); err != nil {
					t.Fatal(err)
				}
			case "future":
				if _, err := db.Exec("PRAGMA user_version=99"); err != nil {
					t.Fatal(err)
				}
			}
			if err := migrate(db, id, []migration{{initialSQL}}); err == nil {
				t.Fatal("accepted invalid database")
			}
			if scalar(t, db, "SELECT count(*) FROM sqlite_master WHERE name='schema_migrations'") != 0 {
				t.Fatal("wrote migration ledger")
			}
		})
	}
}

func TestMigrationRollbackAndChecksum(t *testing.T) {
	db := legacyDB(t)
	if err := migrate(db, "p", []migration{{initialSQL}, {"CREATE TABLE partial(id TEXT); INVALID SQL;"}}); err == nil {
		t.Fatal("expected failure")
	}
	if scalar(t, db, "SELECT count(*) FROM sqlite_master WHERE name IN ('partial','schema_migrations')") != 0 {
		t.Fatal("partial transaction persisted")
	}
	if scalar(t, db, "PRAGMA user_version") != 1 {
		t.Fatal("version advanced")
	}
	if err := migrate(db, "p", []migration{{initialSQL}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE schema_migrations SET checksum='tampered'"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(db, "p", []migration{{initialSQL}}); err == nil {
		t.Fatal("checksum ignored")
	}
}

func TestProductionUpgradeFromLegacyV1(t *testing.T) {
	db := legacyDB(t)
	var seq int
	var name, path string
	if err := db.QueryRow("PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(path, "p")
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if scalar(t, upgraded, "PRAGMA user_version") != len(schemaMigrations) {
		t.Fatal("wrong version")
	}
	for _, table := range []string{"users", "sessions", "audit_logs"} {
		if scalar(t, upgraded, "SELECT count(*) FROM "+table) != 1 {
			t.Fatal("legacy data lost", table)
		}
	}
	if scalar(t, upgraded, "SELECT count(*) FROM metadata WHERE key='flag_hmac_key'") != 0 {
		t.Fatal("obsolete flag key retained")
	}
	if scalar(t, upgraded, "SELECT count(*) FROM pragma_table_info('subtasks') WHERE name='flag_hash'") != 0 {
		t.Fatal("obsolete flag hash column retained")
	}
}

func TestHierarchyUpgradePreservesFlatTypes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v13.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	migrations := []migration{{initialSQL}, {competitionsSQL}, {runtimeSQL}, {questionLibrarySQL}, {attachmentsSQL}, {stagedPackagesSQL}, {packageUploadsSQL}, {subtaskResourcesSQL}, {questionSourcesSQL}, {solutionDocumentsSQL}, {attachmentUploadsSQL}, {runtimeBindingsSQL}, {questionTaxonomySQL}}
	if err = migrate(db, "p", migrations); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO question_types(name) VALUES('自定义分类')"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO challenge_sets VALUES('s','原题','', 'DRAFT',0,100,7,0,0)"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO challenges(id,set_id,title,description,category,difficulty,position,environment_json,tags_json) VALUES('q','s','原题','','自定义分类','EASY',0,'null','[\"考点\"]')"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	upgraded, err := Open(path, "p")
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if scalar(t, upgraded, "SELECT count(*) FROM question_types WHERE name='自定义分类' AND parent_name IS NULL") != 1 {
		t.Fatal("flat type lost")
	}
	if scalar(t, upgraded, "SELECT count(*) FROM challenges WHERE category='自定义分类' AND tags_json='[\"考点\"]'") != 1 {
		t.Fatal("question metadata changed")
	}
	if scalar(t, upgraded, "SELECT version FROM challenge_sets WHERE id='s'") != 7 {
		t.Fatal("version changed during hierarchy upgrade")
	}
}

func TestKnowledgeMigrationPreservesLegacyTags(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v14.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	migrations := []migration{{initialSQL}, {competitionsSQL}, {runtimeSQL}, {questionLibrarySQL}, {attachmentsSQL}, {stagedPackagesSQL}, {packageUploadsSQL}, {subtaskResourcesSQL}, {questionSourcesSQL}, {solutionDocumentsSQL}, {attachmentUploadsSQL}, {runtimeBindingsSQL}, {questionTaxonomySQL}, {questionTypeHierarchySQL}}
	if err = migrate(db, "p", migrations); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO challenge_sets VALUES('s','旧题库','','DRAFT',0,100,7,0,0)"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO challenges(id,set_id,title,description,category,difficulty,position,environment_json,tags_json) VALUES('q','s','旧题','','WEB','EASY',0,'null','["JWT","SQL注入"]')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	upgraded, err := Open(path, "p")
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if scalar(t, upgraded, "SELECT count(*) FROM knowledge_points WHERE name IN ('JWT','SQL注入') AND parent_name IS NULL") != 2 {
		t.Fatal("tags not migrated")
	}
	if scalar(t, upgraded, "SELECT count(*) FROM sqlite_master WHERE name='knowledge_point_types'") != 0 {
		t.Fatal("invented type associations")
	}
	if scalar(t, upgraded, "SELECT version FROM challenge_sets WHERE id='s'") != 7 {
		t.Fatal("question version changed")
	}
	var raw string
	if err = upgraded.QueryRow("SELECT tags_json FROM challenges WHERE id='q'").Scan(&raw); err != nil || raw != `["JWT","SQL注入"]` {
		t.Fatal(raw, err)
	}
}

func TestIndependentKnowledgeMigrationPreservesHierarchy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v18.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	migrations := []migration{{initialSQL}, {competitionsSQL}, {runtimeSQL}, {questionLibrarySQL}, {attachmentsSQL}, {stagedPackagesSQL}, {packageUploadsSQL}, {subtaskResourcesSQL}, {questionSourcesSQL}, {solutionDocumentsSQL}, {attachmentUploadsSQL}, {runtimeBindingsSQL}, {questionTaxonomySQL}, {questionTypeHierarchySQL}, {knowledgePointsSQL}, {knowledgeOwnershipSQL}, {difficultiesSQL}, {subtaskDifficultySQL}}
	if err = migrate(db, "p", migrations); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO knowledge_points(name,parent_name) VALUES('认证',NULL),('JWT','认证'),('跨方向',NULL),('交叉子级','跨方向'),('未设置',NULL);
 UPDATE knowledge_points SET owner_type='WEB' WHERE name IN ('认证','JWT');
 INSERT INTO knowledge_point_types VALUES('认证','WEB'),('跨方向','WEB'),('交叉子级','逆向');`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	upgraded, err := Open(path, "p")
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if scalar(t, upgraded, "SELECT count(*) FROM knowledge_points") != 5 ||
		scalar(t, upgraded, "SELECT count(*) FROM knowledge_points WHERE (name='JWT' AND parent_name='认证') OR (name='交叉子级' AND parent_name='跨方向')") != 2 {
		t.Fatal("knowledge hierarchy changed")
	}
	if scalar(t, upgraded, "SELECT count(*) FROM sqlite_master WHERE name='knowledge_point_types'") != 0 ||
		scalar(t, upgraded, "SELECT count(*) FROM pragma_table_info('knowledge_points') WHERE name='owner_type'") != 0 {
		t.Fatal("type associations remain in the schema")
	}
}

func TestResetSubtaskFlagsClearsExistingValues(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "flags.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`
		CREATE TABLE metadata (key TEXT PRIMARY KEY, value TEXT);
		CREATE TABLE subtasks (id TEXT PRIMARY KEY, flag_hash TEXT NOT NULL, flag_text TEXT NOT NULL DEFAULT '');
		INSERT INTO metadata VALUES ('flag_hmac_key', 'key');
		INSERT INTO subtasks VALUES ('legacy', 'digest', ''), ('plaintext', 'digest', 'flag{old}');
	`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(resetSubtaskFlagsSQL); err != nil {
		t.Fatal(err)
	}
	if scalar(t, db, "SELECT count(*) FROM subtasks WHERE flag_text = ''") != 2 {
		t.Fatal("existing subtasks were lost or kept their flags")
	}
}

func TestMigrationConvertsExistingCompetitionCopiesToReferences(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v22.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = migrate(db, "p", schemaMigrations[:22]); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`
INSERT INTO challenge_sets VALUES
 ('library','Library','','DRAFT',0,100,7,0,0),
 ('linked','Linked','','PUBLISHED',0,100,7,0,0),
 ('unlinked','Unlinked','','PUBLISHED',0,100,7,0,0);
INSERT INTO question_library VALUES ('library');
INSERT INTO challenges(id,set_id,title,description,category,difficulty,position,environment_json) VALUES
 ('source-question','library','Question','','WEB','MEDIUM',0,'null'),
 ('linked-question','linked','Question','','WEB','MEDIUM',0,'null'),
 ('linked-duplicate','linked','Question','','WEB','MEDIUM',1,'null'),
 ('unlinked-question','unlinked','Question','','WEB','MEDIUM',0,'null');
INSERT INTO subtasks(id,challenge_id,title,content,points,service_key,flag_text,position) VALUES
 ('source-task','source-question','Task','',100,'','flag{new}',0),
 ('source-empty','source-question','Empty','',100,'','',1),
 ('linked-task','linked-question','Task','',100,'','flag{old}',0),
 ('duplicate-task','linked-duplicate','Task','',100,'','flag{old}',0),
 ('linked-empty','linked-question','Empty','',100,'','flag{configured}',1),
 ('unlinked-task','unlinked-question','Task','',100,'','flag{old}',0);
INSERT INTO question_sources VALUES ('linked-question','source-question'), ('linked-duplicate','source-question');
INSERT INTO subtask_sources VALUES ('linked-task','source-task'), ('linked-empty','source-empty'), ('duplicate-task','source-task');
`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(path, "p")
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if scalar(t, upgraded, "SELECT count(*) FROM resolved_subtasks WHERE (id='linked-task' AND flag_text='flag{new}') OR (id='unlinked-task' AND flag_text='flag{old}') OR (id='linked-empty' AND flag_text='')") != 3 {
		t.Fatal("migration did not resolve current flags")
	}
	if scalar(t, upgraded, "SELECT count(*) FROM resolved_questions WHERE set_id='linked'") != 1 ||
		scalar(t, upgraded, "SELECT count(*) FROM competition_subtask_activity WHERE current_id='linked-task' AND original_id='duplicate-task'") != 1 {
		t.Fatal("duplicate question was still visible or its history was disconnected")
	}
	if scalar(t, upgraded, "SELECT count(*) FROM subtasks WHERE id='linked-task' AND flag_text='' AND title=''") != 1 {
		t.Fatal("competition row still stores a question copy")
	}
	if scalar(t, upgraded, "SELECT version FROM challenge_sets WHERE id='linked'") != 9 ||
		scalar(t, upgraded, "SELECT version FROM challenge_sets WHERE id='unlinked'") != 7 {
		t.Fatal("migration updated the wrong competition versions")
	}
}

func TestQuestionManifestMigrationPreservesExistingResources(t *testing.T) {
	db := legacyDB(t)
	if err := migrate(db, "p", schemaMigrations[:26]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO question_resources(id,created_at) VALUES('existing',123);
	 INSERT INTO question_resource_versions(resource_id,version,action,change_note,snapshot_json,deleted,actor_id,created_at)
	 VALUES('existing',1,'CREATE','','{"title":"Existing","location":"old/file","version_label":"first"}',0,'u',123)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO difficulties(code,name,position) VALUES('EXPERT','专家',3)"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := migrate(db, "p", schemaMigrations); err != nil {
			t.Fatal(err)
		}
	}
	if scalar(t, db, `SELECT count(*) FROM current_question_resources c JOIN question_resources r ON r.id=c.id
	 WHERE r.manifest_code='' AND c.number=1 AND c.version=1
	 AND json_extract(c.snapshot_json,'$.location')='old/file'
	 AND json_extract(c.snapshot_json,'$.version_label')='first'`) != 1 {
		t.Fatal("migration changed the old resource")
	}
	if scalar(t, db, `SELECT count(*) FROM legacy_difficulties d JOIN manifest_difficulty_numbers n ON n.code=d.code
	 WHERE d.code='EXPERT' AND d.name='专家' AND n.number=4`) != 1 {
		t.Fatal("migration did not assign a number to the existing custom difficulty")
	}
	if _, err := db.Exec("INSERT INTO question_resources(id,created_at,manifest_code) VALUES('first',0,'Demo')"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO question_resources(id,created_at,manifest_code) VALUES('second',0,'demo')"); err == nil {
		t.Fatal("migration did not enforce case-insensitive uniqueness")
	}
}
