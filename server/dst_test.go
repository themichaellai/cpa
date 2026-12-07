package main

import (
	"testing"

	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 01:30 happens twice in New York on 2024-11-03: first at -04:00 (EDT, 05:30
// UTC), then an hour later at -05:00 (EST, 06:30 UTC). The wall-clock column
// can't tell them apart; the UTC column keeps the moment the client sent.

func TestPushAddAndSetPoopStoresUtc(t *testing.T) {
	db := setUpDb(t)
	clientGroupId := "3387a3ad-8cc4-46d2-b191-b9caca7ae2d4"
	dayId := "80491861-aeb7-4c7f-bdce-81fb7bbf5737"
	poopId := "f25411c9-bb88-4e03-9a00-2b4410f93e0f"

	pushOne(t, db, "test", clientGroupId, "client0", 1, "addPoop", map[string]interface{}{
		"id":     dayId,
		"date":   "2024-11-03",
		"poopId": poopId,
		"time":   "2024-11-03T01:30:00.000-05:00[America/New_York]",
	})
	var row struct {
		Time    string  `db:"time"`
		TimeUtc *string `db:"time_utc"`
		TimeTz  string  `db:"time_tz"`
	}
	require.NoError(t, db.Get(&row, `SELECT time, time_utc, time_tz FROM poops`))
	assert.Equal(t, "2024-11-03 01:30:00", row.Time)
	assert.Equal(t, "America/New_York", row.TimeTz)
	assert.Equal(t, ptr("2024-11-03 06:30:00"), row.TimeUtc)

	pushOne(t, db, "test", clientGroupId, "client0", 2, "setPoop", map[string]interface{}{
		"id":     dayId,
		"date":   "2024-11-03",
		"poopId": poopId,
		"time":   "2024-11-03T09:49:41.952+08:00[Asia/Taipei]",
		"onRun":  false,
	})
	require.NoError(t, db.Get(&row, `SELECT time, time_utc, time_tz FROM poops`))
	assert.Equal(t, "2024-11-03 09:49:41", row.Time)
	assert.Equal(t, "Asia/Taipei", row.TimeTz)
	assert.Equal(t, ptr("2024-11-03 01:49:41"), row.TimeUtc)
}

type wakeUpRow struct {
	WakeUpTime    *string `db:"wake_up_time"`
	WakeUpTimeUtc *string `db:"wake_up_time_utc"`
}

func TestPushSetDayV2StoresAndClearsWakeUpUtc(t *testing.T) {
	db := setUpDb(t)
	clientGroupId := "3387a3ad-8cc4-46d2-b191-b9caca7ae2d4"
	dayId := "80491861-aeb7-4c7f-bdce-81fb7bbf5737"

	pushOne(t, db, "test", clientGroupId, "client0", 1, "setDayV2", map[string]interface{}{
		"id":     dayId,
		"date":   "2024-11-03",
		"wakeUp": map[string]interface{}{"time": "2024-11-03T01:30:00.000-05:00[America/New_York]"},
		"dinner": nil,
	})
	var row wakeUpRow
	require.NoError(t, db.Get(&row, `SELECT wake_up_time, wake_up_time_utc FROM days`))
	assert.Equal(t, wakeUpRow{
		WakeUpTime:    ptr("2024-11-03 01:30:00"),
		WakeUpTimeUtc: ptr("2024-11-03 06:30:00"),
	}, row)

	pushOne(t, db, "test", clientGroupId, "client0", 2, "setDayV2", map[string]interface{}{
		"id":     dayId,
		"date":   "2024-11-03",
		"wakeUp": nil,
		"dinner": nil,
	})
	require.NoError(t, db.Get(&row, `SELECT wake_up_time, wake_up_time_utc FROM days`))
	assert.Equal(t, wakeUpRow{}, row)
}

func TestPushSetDayStoresAndClearsWakeUpUtc(t *testing.T) {
	db := setUpDb(t)
	clientGroupId := "3387a3ad-8cc4-46d2-b191-b9caca7ae2d4"
	dayId := "80491861-aeb7-4c7f-bdce-81fb7bbf5737"

	pushOne(t, db, "test", clientGroupId, "client0", 1, "setDay", map[string]interface{}{
		"id":      dayId,
		"date":    "2024-11-03",
		"wakeUp":  map[string]interface{}{"time": "2024-11-03T01:30:00.000-05:00[America/New_York]"},
		"dinner":  nil,
		"comment": nil,
	})
	var row wakeUpRow
	require.NoError(t, db.Get(&row, `SELECT wake_up_time, wake_up_time_utc FROM days`))
	assert.Equal(t, wakeUpRow{
		WakeUpTime:    ptr("2024-11-03 01:30:00"),
		WakeUpTimeUtc: ptr("2024-11-03 06:30:00"),
	}, row)

	pushOne(t, db, "test", clientGroupId, "client0", 2, "setDay", map[string]interface{}{
		"id":      dayId,
		"date":    "2024-11-03",
		"wakeUp":  nil,
		"dinner":  nil,
		"comment": nil,
	})
	require.NoError(t, db.Get(&row, `SELECT wake_up_time, wake_up_time_utc FROM days`))
	assert.Equal(t, wakeUpRow{}, row)
}

func ptr[T any](v T) *T { return &v }

// pullOnlyDay pulls everything and returns the one day.
func pullOnlyDay(t *testing.T, db *sqlx.DB, clientGroupId string) dayResp {
	resp := pullAll(t, db, "test", clientGroupId)
	require.Len(t, resp.Patch, 1)
	return normalizeDayResp(resp.Patch[0].(patchOperationPut).Value.(dayResp))
}

func TestPullReturnsBothOccurrencesOfRepeatedHour(t *testing.T) {
	db := setUpDb(t)
	clientGroupId := "3387a3ad-8cc4-46d2-b191-b9caca7ae2d4"
	dayId := "80491861-aeb7-4c7f-bdce-81fb7bbf5737"

	pushOne(t, db, "test", clientGroupId, "client0", 1, "addPoop", map[string]interface{}{
		"id":     dayId,
		"date":   "2024-11-03",
		"poopId": "poop-first",
		"time":   "2024-11-03T01:30:00.000-04:00[America/New_York]",
	})
	pushOne(t, db, "test", clientGroupId, "client0", 2, "addPoop", map[string]interface{}{
		"id":     dayId,
		"date":   "2024-11-03",
		"poopId": "poop-second",
		"time":   "2024-11-03T01:30:00.000-05:00[America/New_York]",
	})

	day := pullOnlyDay(t, db, clientGroupId)
	assert.Equal(t, []poopResp{
		{Id: "poop-first", Time: "2024-11-03T01:30:00-04:00[America/New_York]"},
		{Id: "poop-second", Time: "2024-11-03T01:30:00-05:00[America/New_York]"},
	}, day.Poops)
}

func TestPullReturnsWakeUpInRepeatedHour(t *testing.T) {
	for _, tt := range []struct{ sent, want string }{
		{"2024-11-03T01:30:00.000-04:00[America/New_York]", "2024-11-03T01:30:00-04:00[America/New_York]"},
		{"2024-11-03T01:30:00.000-05:00[America/New_York]", "2024-11-03T01:30:00-05:00[America/New_York]"},
	} {
		t.Run(tt.sent, func(t *testing.T) {
			db := setUpDb(t)
			clientGroupId := "3387a3ad-8cc4-46d2-b191-b9caca7ae2d4"
			pushOne(t, db, "test", clientGroupId, "client0", 1, "setDayV2", map[string]interface{}{
				"id":     "80491861-aeb7-4c7f-bdce-81fb7bbf5737",
				"date":   "2024-11-03",
				"wakeUp": map[string]interface{}{"time": tt.sent},
				"dinner": nil,
			})
			day := pullOnlyDay(t, db, clientGroupId)
			assert.Equal(t, &wakeUpResp{Time: tt.want}, day.WakeUpTime)
		})
	}
}

// Rows with a NULL UTC column (written before it existed, not yet
// backfilled) read the wall clock in its zone, as pull always did: the first
// occurrence of a repeated hour.
func TestPullFallsBackWhenUtcIsNull(t *testing.T) {
	db := setUpDb(t)
	insertOldStyleRows(t, db)

	day := oldRowsDay(t, db)
	assert.Equal(t, []poopResp{
		{Id: "poop-ambiguous", Time: "2024-11-03T01:30:00-04:00[America/New_York]"},
		{Id: "poop-taipei", Time: "2024-11-03T09:49:41+08:00[Asia/Taipei]"},
	}, day.Poops)
	assert.Equal(t, &wakeUpResp{Time: "2024-11-03T07:15:00-05:00[America/New_York]"}, day.WakeUpTime)
}

// A UTC value that doesn't match the wall clock (e.g. a build without the
// dual write edited the time) is ignored, and the wall clock wins.
func TestPullFallsBackWhenUtcIsStale(t *testing.T) {
	db := setUpDb(t)
	insertOldStyleRows(t, db)
	_, err := db.Exec(`
		UPDATE poops SET time_utc = '2024-11-03 06:30:00' WHERE external_id = 'poop-ambiguous';
		UPDATE poops SET time_utc = '2024-11-02 01:49:41' WHERE external_id = 'poop-taipei';
		UPDATE days SET wake_up_time_utc = '2024-11-03 11:00:00';
	`)
	require.NoError(t, err)
	// poop-ambiguous: 06:30 UTC is 01:30 in New York, so it matches and is
	// used (the second 01:30). Then a stale edit moves the wall clock alone.
	day := oldRowsDay(t, db)
	assert.Equal(t, "2024-11-03T01:30:00-05:00[America/New_York]", day.Poops[0].Time)

	_, err = db.Exec(`UPDATE poops SET time = '2024-11-03 01:45:00' WHERE external_id = 'poop-ambiguous'`)
	require.NoError(t, err)

	day = oldRowsDay(t, db)
	assert.Equal(t, []poopResp{
		{Id: "poop-ambiguous", Time: "2024-11-03T01:45:00-04:00[America/New_York]"},
		{Id: "poop-taipei", Time: "2024-11-03T09:49:41+08:00[Asia/Taipei]"},
	}, day.Poops)
	assert.Equal(t, &wakeUpResp{Time: "2024-11-03T07:15:00-05:00[America/New_York]"}, day.WakeUpTime)
}

// A stale UTC value can't come from a time in another zone either: the zone
// column is part of the check.
func TestPullFallsBackWhenZoneChangedWithoutUtc(t *testing.T) {
	db := setUpDb(t)
	insertOldStyleRows(t, db)
	// Correct for New York, then a rollback build moves it to Taipei, keeping
	// the wall clock.
	_, err := db.Exec(`
		UPDATE poops SET time_utc = '2024-11-03 06:30:00', time_tz = 'Asia/Taipei'
		WHERE external_id = 'poop-ambiguous';
	`)
	require.NoError(t, err)
	day := oldRowsDay(t, db)
	assert.Equal(t, "2024-11-03T01:30:00+08:00[Asia/Taipei]", day.Poops[0].Time)
}
