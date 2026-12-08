CREATE VIEW pending_library_flag_updates AS
SELECT target.id AS subtask_id, target_question.set_id AS set_id,
       source_question.set_id AS source_set_id, source.flag_text
FROM subtask_sources link
JOIN subtasks source ON source.id=link.source_id
JOIN challenges source_question ON source_question.id=source.challenge_id
JOIN question_library library ON library.set_id=source_question.set_id
JOIN subtasks target ON target.id=link.subtask_id
JOIN challenges target_question ON target_question.id=target.challenge_id
WHERE source.flag_text<>'' AND target.flag_text<>source.flag_text
  AND NOT EXISTS (SELECT 1 FROM question_library WHERE set_id=target_question.set_id);

UPDATE challenge_sets
SET version=version+1, updated_at=CAST(unixepoch('subsec')*1000 AS INTEGER)
WHERE id IN (SELECT set_id FROM pending_library_flag_updates);

UPDATE subtasks AS target
SET flag_text=pending.flag_text
FROM pending_library_flag_updates pending
WHERE target.id=pending.subtask_id;
