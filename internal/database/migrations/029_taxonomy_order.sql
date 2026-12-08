-- Unordered entries retain their original alphabetical order after positioned siblings.
ALTER TABLE question_types ADD COLUMN position INTEGER NOT NULL DEFAULT 2147483647;
ALTER TABLE knowledge_points ADD COLUMN position INTEGER NOT NULL DEFAULT 2147483647;
