package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jmoiron/sqlx"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	oldRowsClientGroup = "3387a3ad-8cc4-46d2-b191-b9caca7ae2d4"
	oldRowsDayId       = "80491861-aeb7-4c7f-bdce-81fb7bbf5737"
)

// insertOldStyleRows writes rows the way a server build without the UTC
// columns did: wall clock and zone only, UTC columns NULL.
func insertOldStyleRows(t *testing.T, db *sqlx.DB) {
	// Creates the user, space and day.
	pushOne(t, db, "test", oldRowsClientGroup, "client0", 1, "setComment", map[string]interface{}{
		"id":      oldRowsDayId,
		"date":    "2024-11-03",
		"comment": nil,
	})
	_, err := db.Exec(`
		INSERT INTO poops (external_id, day_id, time, time_tz)
		SELECT 'poop-ambiguous', id, '2024-11-03 01:30:00', 'America/New_York' FROM days WHERE external_id = ?;
		INSERT INTO poops (external_id, day_id, time, time_tz)
		SELECT 'poop-taipei', id, '2024-11-03 09:49:41', 'Asia/Taipei' FROM days WHERE external_id = ?;
		UPDATE days SET wake_up_time = '2024-11-03 07:15:00', wake_up_time_tz = 'America/New_York'
		WHERE external_id = ?;
	`, oldRowsDayId, oldRowsDayId, oldRowsDayId)
	require.NoError(t, err)
}

func oldRowsDay(t *testing.T, db *sqlx.DB) dayResp {
	resp := pullAll(t, db, "test", oldRowsClientGroup)
	require.Len(t, resp.Patch, 1)
	return normalizeDayResp(resp.Patch[0].(patchOperationPut).Value.(dayResp))
}

func TestBackfillUtc(t *testing.T) {
	db := setUpDb(t)
	insertOldStyleRows(t, db)
	// A row written by the new code already has its UTC value; leave it.
	pushOne(t, db, "test", oldRowsClientGroup, "client0", 2, "addPoop", map[string]interface{}{
		"id":     oldRowsDayId,
		"date":   "2024-11-03",
		"poopId": "poop-new",
		"time":   "2024-11-03T01:30:00.000-05:00[America/New_York]",
	})
	before := oldRowsDay(t, db)

	res, err := backfillUtc(context.Background(), db)
	require.NoError(t, err)
	assert.Equal(t, backfillResult{Poops: 2, Days: 1}, res)

	var poopUtc []struct {
		ExternalID string `db:"external_id"`
		TimeUtc    string `db:"time_utc"`
	}
	require.NoError(t, db.Select(&poopUtc, `SELECT external_id, time_utc FROM poops ORDER BY external_id`))
	assert.Equal(t, []struct {
		ExternalID string `db:"external_id"`
		TimeUtc    string `db:"time_utc"`
	}{
		{"poop-ambiguous", "2024-11-03 05:30:00"},
		{"poop-new", "2024-11-03 06:30:00"},
		{"poop-taipei", "2024-11-03 01:49:41"},
	}, poopUtc)
	var wakeUpUtc string
	require.NoError(t, db.Get(&wakeUpUtc, `SELECT wake_up_time_utc FROM days`))
	assert.Equal(t, "2024-11-03 12:15:00", wakeUpUtc)

	assert.Equal(t, before, oldRowsDay(t, db), "pull output changed")

	res, err = backfillUtc(context.Background(), db)
	require.NoError(t, err)
	assert.Equal(t, backfillResult{}, res, "second run")
	assert.Equal(t, before, oldRowsDay(t, db), "pull output changed")
}

// A row the backfill can't convert fails the whole run, and nothing is
// written: the earlier rows' updates are rolled back with it.
func TestBackfillUtcBadRowWritesNothing(t *testing.T) {
	for _, tt := range []struct{ name, sql string }{
		{"unknown zone", `UPDATE days SET wake_up_time_tz = 'Mars/Olympus_Mons'`},
		{"malformed time", `UPDATE days SET wake_up_time = '2024-11-03T07:15:00Z'`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := setUpDb(t)
			insertOldStyleRows(t, db)
			_, err := db.Exec(tt.sql)
			require.NoError(t, err)

			_, err = backfillUtc(context.Background(), db)
			require.Error(t, err)

			var n int
			require.NoError(t, db.Get(&n, `
				SELECT (SELECT COUNT(*) FROM poops WHERE time_utc IS NOT NULL)
				     + (SELECT COUNT(*) FROM days WHERE wake_up_time_utc IS NOT NULL)`))
			assert.Equal(t, 0, n)
		})
	}
}

// runBackfillUtc on a database file, as `run-app backfill-utc` runs it.
func TestRunBackfillUtcOnFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.sqlite")
	fileDb, err := sqlx.Open("sqlite3", path)
	require.NoError(t, err)
	defer func() { _ = fileDb.Close() }()
	require.NoError(t, goose.SetDialect("sqlite3"))
	require.NoError(t, goose.Up(fileDb.DB, "../migrations"))
	insertOldStyleRows(t, fileDb)

	t.Setenv("DB_PATH", path)
	require.NoError(t, runBackfillUtc())

	var n int
	require.NoError(t, fileDb.Get(&n, `SELECT COUNT(*) FROM poops WHERE time_utc IS NULL`))
	assert.Equal(t, 0, n)
	require.NoError(t, fileDb.Get(&n, `SELECT COUNT(*) FROM days WHERE wake_up_time_utc IS NULL`))
	assert.Equal(t, 0, n)
}

// A wrong DB_PATH is an error, and doesn't leave an empty database behind.
func TestRunBackfillUtcMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.sqlite")
	t.Setenv("DB_PATH", path)
	require.Error(t, runBackfillUtc())
	_, err := os.Stat(path)
	assert.True(t, os.IsNotExist(err), "created %s", path)
}
