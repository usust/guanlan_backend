CREATE TABLE users_new(
 id TEXT PRIMARY KEY,username TEXT NOT NULL UNIQUE,display_name TEXT NOT NULL,password_hash TEXT NOT NULL,
 role TEXT NOT NULL CHECK(role IN ('ADMIN','TESTER','PLAYER')),
 status TEXT NOT NULL CHECK(status IN ('ACTIVE','DISABLED')),
 created_at INTEGER NOT NULL
);
INSERT INTO users_new SELECT id,username,display_name,password_hash,role,status,created_at FROM users;
DROP TABLE users;
ALTER TABLE users_new RENAME TO users;
