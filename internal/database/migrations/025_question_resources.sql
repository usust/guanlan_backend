CREATE TABLE question_resources (
 number INTEGER PRIMARY KEY AUTOINCREMENT,
 id TEXT NOT NULL UNIQUE,
 created_at INTEGER NOT NULL,
 version INTEGER NOT NULL DEFAULT 1 CHECK(version > 0),
 FOREIGN KEY(id,version) REFERENCES question_resource_versions(resource_id,version) DEFERRABLE INITIALLY DEFERRED
);

CREATE TABLE question_resource_versions (
 resource_id TEXT NOT NULL REFERENCES question_resources(id),
 version INTEGER NOT NULL CHECK(version > 0),
 action TEXT NOT NULL CHECK(action IN ('CREATE','UPDATE','DELETE','RESTORE')),
 change_note TEXT NOT NULL,
 snapshot_json TEXT NOT NULL CHECK(json_valid(snapshot_json)),
 deleted INTEGER NOT NULL CHECK(deleted IN (0,1)),
 actor_id TEXT REFERENCES users(id) ON DELETE SET NULL,
 created_at INTEGER NOT NULL,
 PRIMARY KEY(resource_id,version)
);

CREATE VIEW current_question_resources AS
SELECT r.number,r.id,r.created_at,v.version,v.snapshot_json,v.deleted,v.created_at AS updated_at
FROM question_resources r
JOIN question_resource_versions v ON v.resource_id=r.id AND v.version=r.version;

CREATE TABLE activity_archives (
 id TEXT PRIMARY KEY,
 set_id TEXT UNIQUE REFERENCES challenge_sets(id) ON DELETE SET NULL,
 title TEXT NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN ('COMPETITION','PRACTICE','OTHER')),
 starts_at INTEGER NOT NULL,
 ends_at INTEGER NOT NULL CHECK(ends_at >= starts_at),
 organizer TEXT NOT NULL,
 notes TEXT NOT NULL,
 created_at INTEGER NOT NULL
);

CREATE TABLE activity_archive_questions (
 archive_id TEXT NOT NULL REFERENCES activity_archives(id) ON DELETE CASCADE,
 position INTEGER NOT NULL CHECK(position > 0),
 title TEXT NOT NULL,
 points INTEGER CHECK(points >= 0),
 instance_id TEXT,
 resource_id TEXT,
 resource_version INTEGER,
 CHECK((resource_id IS NULL) = (resource_version IS NULL)),
 PRIMARY KEY(archive_id,position),
 FOREIGN KEY(resource_id,resource_version) REFERENCES question_resource_versions(resource_id,version)
);
CREATE INDEX activity_archive_questions_resource ON activity_archive_questions(resource_id,archive_id);
