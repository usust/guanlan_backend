ALTER TABLE question_resource_versions ADD COLUMN listed INTEGER NOT NULL DEFAULT 1 CHECK(listed IN (0,1));
