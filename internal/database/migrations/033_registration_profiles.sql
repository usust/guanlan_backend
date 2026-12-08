CREATE TABLE registration_profiles (
 user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 real_name TEXT NOT NULL,
 organization TEXT NOT NULL
);
