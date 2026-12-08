-- Make poops.time_utc NOT NULL. Every poop has had it since the dual write
-- and backfill (20261207120000_add_utc_times), and pull now reads only it.
--
-- SQLite can't add NOT NULL to an existing column, so the table is rebuilt:
-- create the new table, copy the rows, drop the old one, rename the new one
-- and recreate its index. Nothing references poops by foreign key, so the
-- drop and rename leave no dangling references. If any row still has a NULL
-- time_utc, the copy fails and goose rolls the whole migration back.
--
-- The AUTOINCREMENT counter is carried over too, so IDs of poops that were
-- hard-deleted at the end of the table are never reused.
--
-- days.wake_up_time_utc stays nullable: it's NULL when a day has no wake-up
-- time.

-- +goose Up
-- +goose StatementBegin
CREATE TABLE poops_new (
  id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
  external_id TEXT NOT NULL,
  day_id INTEGER NOT NULL,

  time TEXT NOT NULL,
  time_tz TEXT NOT NULL,
  time_into_run_minutes INTEGER,

  deleted_at TEXT,
  time_utc TEXT NOT NULL,
  FOREIGN KEY (day_id) REFERENCES days (id)
);
INSERT INTO poops_new (id, external_id, day_id, time, time_tz, time_into_run_minutes, deleted_at, time_utc)
  SELECT id, external_id, day_id, time, time_tz, time_into_run_minutes, deleted_at, time_utc FROM poops;
DELETE FROM sqlite_sequence WHERE name = 'poops_new';
INSERT INTO sqlite_sequence (name, seq) SELECT 'poops_new', seq FROM sqlite_sequence WHERE name = 'poops';
DROP TABLE poops;
ALTER TABLE poops_new RENAME TO poops;
CREATE UNIQUE INDEX poops_external_id ON poops (external_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE TABLE poops_new (
  id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
  external_id TEXT NOT NULL,
  day_id INTEGER NOT NULL,

  time TEXT NOT NULL,
  time_tz TEXT NOT NULL,
  time_into_run_minutes INTEGER,

  deleted_at TEXT,
  time_utc TEXT,
  FOREIGN KEY (day_id) REFERENCES days (id)
);
INSERT INTO poops_new (id, external_id, day_id, time, time_tz, time_into_run_minutes, deleted_at, time_utc)
  SELECT id, external_id, day_id, time, time_tz, time_into_run_minutes, deleted_at, time_utc FROM poops;
DELETE FROM sqlite_sequence WHERE name = 'poops_new';
INSERT INTO sqlite_sequence (name, seq) SELECT 'poops_new', seq FROM sqlite_sequence WHERE name = 'poops';
DROP TABLE poops;
ALTER TABLE poops_new RENAME TO poops;
CREATE UNIQUE INDEX poops_external_id ON poops (external_id);
-- +goose StatementEnd
