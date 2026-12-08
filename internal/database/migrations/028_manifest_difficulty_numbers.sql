CREATE TABLE manifest_difficulty_numbers (
 number INTEGER PRIMARY KEY AUTOINCREMENT,
 code TEXT NOT NULL UNIQUE
);

INSERT INTO manifest_difficulty_numbers(number,code)
VALUES (1,'EASY'), (2,'MEDIUM'), (3,'HARD');

INSERT INTO manifest_difficulty_numbers(code)
SELECT code FROM difficulties
WHERE code NOT IN ('EASY','MEDIUM','HARD')
ORDER BY position,code;

-- Keep numbers reserved for their codes when settings replace or remove rows.
CREATE TRIGGER assign_manifest_difficulty_number
AFTER INSERT ON difficulties
WHEN NOT EXISTS (SELECT 1 FROM manifest_difficulty_numbers WHERE code=NEW.code)
BEGIN
 INSERT INTO manifest_difficulty_numbers(code) VALUES(NEW.code);
END;
