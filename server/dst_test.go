package main

import (
	"context"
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

// Pull reads only the UTC column. A wake-up time without a UTC value can't be
// written any more (push writes both, and older rows were backfilled), so
// pull reports it instead of guessing from the wall clock.
func TestPullErrorsWhenWakeUpUtcIsNull(t *testing.T) {
	db := setUpDb(t)
	clientGroupId := "3387a3ad-8cc4-46d2-b191-b9caca7ae2d4"
	pushOne(t, db, "test", clientGroupId, "client0", 1, "setDayV2", map[string]interface{}{
		"id":     "80491861-aeb7-4c7f-bdce-81fb7bbf5737",
		"date":   "2024-11-03",
		"wakeUp": map[string]interface{}{"time": "2024-11-03T07:15:00.000-05:00[America/New_York]"},
		"dinner": nil,
	})
	_, err := db.Exec(`UPDATE days SET wake_up_time_utc = NULL`)
	require.NoError(t, err)

	var cookie int64 = 0
	_, err = pull(context.Background(), db, "test", pullRequest{
		PullVersion:   1,
		ClientGroupId: clientGroupId,
		Cookie:        &cookie,
	})
	require.ErrorContains(t, err, "no wake_up_time_utc")
}

// The wall-clock columns are still written, but pull doesn't read them.
func TestPullIgnoresWallClockColumns(t *testing.T) {
	db := setUpDb(t)
	clientGroupId := "3387a3ad-8cc4-46d2-b191-b9caca7ae2d4"
	dayId := "80491861-aeb7-4c7f-bdce-81fb7bbf5737"
	pushOne(t, db, "test", clientGroupId, "client0", 1, "addPoop", map[string]interface{}{
		"id":     dayId,
		"date":   "2024-11-03",
		"poopId": "poop-0",
		"time":   "2024-11-03T01:30:00.000-05:00[America/New_York]",
	})
	pushOne(t, db, "test", clientGroupId, "client0", 2, "setDayV2", map[string]interface{}{
		"id":     dayId,
		"date":   "2024-11-03",
		"wakeUp": map[string]interface{}{"time": "2024-11-03T07:15:00.000-05:00[America/New_York]"},
		"dinner": nil,
	})
	_, err := db.Exec(`
		UPDATE poops SET time = '2000-01-01 00:00:00';
		UPDATE days SET wake_up_time = '2000-01-01 00:00:00';
	`)
	require.NoError(t, err)

	day := pullOnlyDay(t, db, clientGroupId)
	assert.Equal(t, []poopResp{
		{Id: "poop-0", Time: "2024-11-03T01:30:00-05:00[America/New_York]"},
	}, day.Poops)
	assert.Equal(t, &wakeUpResp{Time: "2024-11-03T07:15:00-05:00[America/New_York]"}, day.WakeUpTime)
}

// poops.time_utc is NOT NULL, so a poop without one can't be stored at all.
func TestPoopTimeUtcIsRequired(t *testing.T) {
	db := setUpDb(t)
	insertDay(t, db)
	_, err := db.Exec(`
		INSERT INTO poops (external_id, day_id, time, time_tz)
		SELECT 'poop-no-utc', id, '2024-11-03 01:30:00', 'America/New_York' FROM days`)
	require.ErrorContains(t, err, "NOT NULL constraint failed: poops.time_utc")
}

// insertDay creates the user, space and an empty day.
func insertDay(t *testing.T, db *sqlx.DB) {
	pushOne(t, db, "test", "3387a3ad-8cc4-46d2-b191-b9caca7ae2d4", "client0", 1, "setComment", map[string]interface{}{
		"id":      "80491861-aeb7-4c7f-bdce-81fb7bbf5737",
		"date":    "2024-11-03",
		"comment": nil,
	})
}
