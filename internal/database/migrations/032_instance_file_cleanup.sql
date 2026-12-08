-- Track committed deletions until the corresponding private files are removed.
CREATE TABLE instance_file_cleanup (
 kind TEXT NOT NULL CHECK(kind IN ('attachment','package')),
 name TEXT NOT NULL,
 PRIMARY KEY(kind,name)
);
