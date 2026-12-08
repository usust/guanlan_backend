ALTER TABLE challenges ADD COLUMN source_id TEXT REFERENCES challenges(id) DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE challenges ADD COLUMN archived INTEGER NOT NULL DEFAULT 0;
ALTER TABLE subtasks ADD COLUMN source_id TEXT;

-- Keep old standalone questions whose source cannot be resolved.
UPDATE challenges AS q SET source_id=(
 SELECT src.id FROM question_sources link
 JOIN challenges src ON src.id=link.source_id JOIN question_library l ON l.set_id=src.set_id
 WHERE link.challenge_id=q.id
) WHERE NOT EXISTS (SELECT 1 FROM question_library WHERE set_id=q.set_id);

-- Keep the first occurrence visible. Retain duplicate identities for historical submissions and scores.
WITH duplicates AS (
 SELECT id, row_number() OVER (PARTITION BY set_id,source_id ORDER BY position,id) AS occurrence
 FROM challenges WHERE source_id IS NOT NULL
)
UPDATE challenges SET archived=1 WHERE id IN (SELECT id FROM duplicates WHERE occurrence>1);

CREATE UNIQUE INDEX challenges_set_source ON challenges(set_id,source_id) WHERE archived=0;
CREATE INDEX challenges_source ON challenges(source_id) WHERE source_id IS NOT NULL;

UPDATE subtasks AS t SET source_id=(
 SELECT link.source_id FROM subtask_sources link WHERE link.subtask_id=t.id
) WHERE EXISTS (SELECT 1 FROM challenges q WHERE q.id=t.challenge_id AND q.source_id IS NOT NULL);

CREATE INDEX subtasks_source ON subtasks(challenge_id,source_id);

UPDATE challenges
SET title='',description='',category='',difficulty='',environment_json='null',
    package_path='',package_sha256='',attachments_json='[]',solution_document_json='null',tags_json='[]'
WHERE source_id IS NOT NULL;

DELETE FROM subtask_resources WHERE subtask_id IN (
 SELECT t.id FROM subtasks t JOIN challenges q ON q.id=t.challenge_id WHERE q.source_id IS NOT NULL
);

UPDATE subtasks SET title='',content='',points=1,service_key='',flag_text='',position=0,difficulty=''
WHERE challenge_id IN (SELECT id FROM challenges WHERE source_id IS NOT NULL);

DROP VIEW pending_library_flag_updates;
DROP TABLE subtask_sources;
DROP TABLE question_sources;

CREATE VIEW competition_subtask_references_needed AS
SELECT q.id AS challenge_id,q.source_id AS question_source_id,t.id AS source_id
FROM challenges q JOIN subtasks t ON t.challenge_id=q.source_id
WHERE q.archived=0 AND NOT EXISTS (
 SELECT 1 FROM subtasks existing WHERE existing.challenge_id=q.id AND existing.source_id=t.id
);

INSERT INTO subtasks(id,challenge_id,title,content,points,service_key,flag_text,position,difficulty,source_id)
SELECT lower(hex(randomblob(32))),challenge_id,'','',1,'','',0,'',source_id FROM competition_subtask_references_needed;

CREATE VIEW resolved_questions AS
SELECT q.id,q.set_id,q.position,q.source_id,src.title,src.description,src.category,src.difficulty,
 src.environment_json,src.package_path,src.package_sha256,src.attachments_json,src.solution_document_json,src.tags_json
FROM challenges q JOIN challenges src ON src.id=COALESCE(q.source_id,q.id)
WHERE q.archived=0;

CREATE VIEW resolved_subtasks AS
SELECT t.id,t.challenge_id,t.source_id,src.title,src.content,src.points,src.flag_text,src.position,src.difficulty,
 COALESCE(r.attachments_json,'[]') AS attachments_json,COALESCE(r.service_keys_json,'[]') AS service_keys_json
FROM subtasks t
JOIN challenges q ON q.id=t.challenge_id AND q.archived=0
JOIN subtasks src ON src.id=COALESCE(t.source_id,t.id) AND src.challenge_id=COALESCE(q.source_id,q.id)
LEFT JOIN subtask_resources r ON r.subtask_id=src.id;

-- Existing containers may be running copied configuration or bindings.
UPDATE runtime_instances SET state='FAILED',details='[]' WHERE challenge_id IN (
 SELECT id FROM challenges WHERE source_id IS NOT NULL
 UNION ALL
 SELECT t.id FROM subtasks t JOIN challenges q ON q.id=t.challenge_id WHERE q.source_id IS NOT NULL
);

UPDATE challenge_sets SET version=version+1 WHERE id IN (SELECT set_id FROM challenges WHERE source_id IS NOT NULL);

CREATE VIEW competition_subtask_activity AS
SELECT id AS current_id,id AS original_id FROM subtasks
UNION ALL
SELECT t.id,old_task.id FROM challenges q JOIN subtasks t ON t.challenge_id=q.id
JOIN challenges old_question ON old_question.set_id=q.set_id AND old_question.source_id=q.source_id AND old_question.archived=1
JOIN subtasks old_task ON old_task.challenge_id=old_question.id AND old_task.source_id=t.source_id
WHERE q.archived=0;
