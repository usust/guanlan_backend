ALTER TABLE question_resources ADD COLUMN manifest_code TEXT NOT NULL COLLATE NOCASE DEFAULT '';
CREATE UNIQUE INDEX question_resources_manifest_code ON question_resources(manifest_code) WHERE manifest_code <> '';
