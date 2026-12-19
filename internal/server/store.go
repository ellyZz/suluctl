package server

import (
	"database/sql"
	"fmt"

	_ "modernc.org/sqlite"
)

// Numbered schema changes, applied in order and never edited once released:
// PRAGMA user_version records how many have run.
var migrations = []string{`
CREATE TABLE projects (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	name        TEXT NOT NULL,
	key         TEXT NOT NULL UNIQUE,
	description TEXT,
	created_at  TEXT NOT NULL,
	updated_at  TEXT NOT NULL
);
CREATE TABLE launches (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id  INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	number      INTEGER NOT NULL,
	uuid        TEXT NOT NULL UNIQUE,
	name        TEXT NOT NULL,
	environment TEXT,
	started_at  TEXT NOT NULL,
	ended_at    TEXT,
	UNIQUE (project_id, number)
);
CREATE TABLE test_cases (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	number     INTEGER NOT NULL,
	test_id    TEXT NOT NULL,
	name       TEXT NOT NULL,
	created_at TEXT NOT NULL,
	UNIQUE (project_id, test_id),
	UNIQUE (project_id, number)
);
-- One row per reported item, as on the real server: a TEST, or a STEP or
-- fixture hanging under one. Only TEST rows have a case and count in totals.
CREATE TABLE test_results (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	launch_id     INTEGER NOT NULL REFERENCES launches(id) ON DELETE CASCADE,
	item_type     TEXT NOT NULL DEFAULT 'TEST',
	test_case_id  INTEGER REFERENCES test_cases(id) ON DELETE CASCADE,
	parent_id     INTEGER REFERENCES test_results(id) ON DELETE CASCADE,
	root_id       INTEGER REFERENCES test_results(id) ON DELETE CASCADE,
	name          TEXT,
	uuid          TEXT,
	history_id    TEXT,
	status        TEXT NOT NULL,
	duration_ms   INTEGER,
	start_ms      INTEGER,
	stop_ms       INTEGER NOT NULL DEFAULT 0,
	error_message TEXT,
	stack_trace   TEXT,
	created_at    TEXT NOT NULL,
	UNIQUE (launch_id, history_id)
);
CREATE INDEX test_results_root ON test_results(root_id);
CREATE INDEX test_results_launch ON test_results(launch_id);
-- A reference from an item to a file uploaded beside the report. The file may
-- arrive before or after the reference; it is looked up by name when read.
CREATE TABLE attachments (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	launch_id  INTEGER NOT NULL REFERENCES launches(id) ON DELETE CASCADE,
	item_id    INTEGER NOT NULL REFERENCES test_results(id) ON DELETE CASCADE,
	name       TEXT NOT NULL,
	source     TEXT NOT NULL,
	file_type  TEXT,
	is_log     INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);
CREATE INDEX attachments_item ON attachments(item_id);
CREATE TABLE fixture_children (
	fixture_id INTEGER NOT NULL REFERENCES test_results(id) ON DELETE CASCADE,
	child_uuid TEXT NOT NULL
);
CREATE INDEX test_results_case ON test_results(test_case_id);
CREATE TABLE import_files (
	launch_id INTEGER NOT NULL REFERENCES launches(id) ON DELETE CASCADE,
	file_name TEXT NOT NULL,
	kind      TEXT NOT NULL,
	status    TEXT NOT NULL
);
`, `
CREATE TABLE spec_documents (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
	path       TEXT NOT NULL,
	title      TEXT NOT NULL,
	content    TEXT NOT NULL,
	revision   TEXT,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	synced_at  TEXT NOT NULL,
	UNIQUE (project_id, path)
);
CREATE TABLE spec_requirements (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	document_id INTEGER NOT NULL REFERENCES spec_documents(id) ON DELETE CASCADE,
	ordinal     INTEGER NOT NULL,
	name        TEXT NOT NULL,
	body        TEXT NOT NULL
);
CREATE TABLE spec_scenarios (
	id             INTEGER PRIMARY KEY AUTOINCREMENT,
	requirement_id INTEGER NOT NULL REFERENCES spec_requirements(id) ON DELETE CASCADE,
	ordinal        INTEGER NOT NULL,
	name           TEXT NOT NULL,
	body           TEXT NOT NULL
);
-- A link names its test by id, not by case row: the repository can declare
-- it before that test has ever been reported. requirement '' = the spec as a whole.
CREATE TABLE spec_links (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	document_id INTEGER NOT NULL REFERENCES spec_documents(id) ON DELETE CASCADE,
	requirement TEXT NOT NULL DEFAULT '',
	test_id     TEXT NOT NULL,
	UNIQUE (document_id, requirement, test_id)
);
`}

// OpenDB opens (and creates or upgrades) the database file. synchronous=NORMAL
// is the documented pairing with WAL: a power cut can lose the last commits
// but cannot corrupt the file. One connection:
// one user on one machine needs no pool, and SQLite then never sees two writers.
func OpenDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return nil, err
	}
	if version > len(migrations) {
		return nil, fmt.Errorf("%s was written by a newer suluctl (schema %d, this build knows %d)", path, version, len(migrations))
	}
	for i := version; i < len(migrations); i++ {
		tx, err := db.Begin()
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return nil, fmt.Errorf("schema change %d: %w", i+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
	}
	return db, nil
}
