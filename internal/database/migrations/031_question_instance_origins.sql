CREATE TABLE question_instance_origins (
 set_id TEXT PRIMARY KEY REFERENCES question_library(set_id) ON DELETE CASCADE,
 resource_id TEXT NOT NULL,
 resource_version INTEGER NOT NULL,
 archive_file TEXT NOT NULL,
 request_key TEXT NOT NULL UNIQUE,
 FOREIGN KEY(resource_id,resource_version) REFERENCES question_resource_versions(resource_id,version)
);
