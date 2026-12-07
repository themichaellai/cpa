package main

import (
	"testing"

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
