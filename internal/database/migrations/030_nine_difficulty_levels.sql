-- Earlier releases accepted arbitrary user-defined codes. Keep their names and
-- manifest identifiers for existing questions, snapshots and archived YAML.
CREATE TABLE legacy_difficulties (code TEXT PRIMARY KEY, name TEXT NOT NULL);
INSERT INTO legacy_difficulties SELECT code,name FROM difficulties WHERE code NOT IN ('EASY','MEDIUM','HARD');

CREATE VIEW default_difficulty_levels(code,name,position) AS VALUES
 ('EASY-1','简单偏低',0), ('EASY','简单',1), ('EASY+1','简单偏高',2),
 ('MEDIUM-1','中等偏低',3), ('MEDIUM','中等',4), ('MEDIUM+1','中等偏高',5),
 ('HARD-1','困难偏低',6), ('HARD','困难',7), ('HARD+1','困难偏高',8);
DELETE FROM difficulties;
INSERT INTO difficulties(code,name,position) SELECT code,name,position FROM default_difficulty_levels ORDER BY position;

CREATE VIEW difficulty_catalog AS
 SELECT code,name,position FROM difficulties
 UNION ALL SELECT code,name,NULL FROM legacy_difficulties;
