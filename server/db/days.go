package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/go-jet/jet/v2/sqlite"
	"github.com/jmoiron/sqlx"
	"github.com/sirupsen/logrus"
	"github.com/themichaellai/cpa/gen/table"
)

type DinnerSize string

const (
	DinnerSizeRegular DinnerSize = "regular"
	DinnerSizeBig     DinnerSize = "big"
)

func ParseToDinnerSize(s string) (DinnerSize, bool) {
	switch s {
	case "regular":
		return DinnerSizeRegular, true
	case "big":
		return DinnerSizeBig, true
	default:
		return "", false
	}
}

func (d *DinnerSize) ToSql() interface{} {
	if d == nil {
		return sqlite.NULL
	}
	return sqlite.String(string(*d))
}

func getOrCreateDay(
	ctx context.Context,
	tx *sqlx.Tx,
	spaceId int64,
	date ParsedDate,
	dayExternalId string,
) (dayId int32, _ error) {
	type dayIdResult struct {
		ID int32
	}
	var existingDayId dayIdResult
	existingDayQuery, existingDayArgs := sqlite.
		SELECT(table.Days.ID.AS("id")).
		FROM(table.Days).
		WHERE(
			table.Days.Date.EQ(sqlite.String(string(date))).
				AND(table.Days.SpaceID.EQ(sqlite.Int64(spaceId))),
		).Sql()

	if err := tx.GetContext(ctx, &existingDayId, existingDayQuery, existingDayArgs...); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("could not query day: %w", err)
		}
		newDayQuery, newDayArgs := table.Days.INSERT(
			table.Days.ExternalID,
			table.Days.Date,
			table.Days.SpaceID,
			table.Days.LastModifiedVersion,
		).VALUES(
			sqlite.String(dayExternalId),
			sqlite.String(string(date)),
			sqlite.Int64(spaceId),
			sqlite.Int64(0),
		).RETURNING(table.Days.ID.AS("id")).Sql()
		var newDayId dayIdResult
		if err := tx.GetContext(ctx, &newDayId, newDayQuery, newDayArgs...); err != nil {
			return 0, fmt.Errorf("could not insert day: %w", err)
		}
		return newDayId.ID, nil
	}
	return existingDayId.ID, nil
}

func timeToSqliteTime(t *time.Time) interface{} {
	if t == nil {
		return sqlite.NULL
	}

	return sqlite.DateTime(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), time.Duration(t.Nanosecond()))
}

// timeToSqliteUtcTime is t's exact moment in UTC, in the same text format as
// timeToSqliteTime, for the *_utc columns. Those sit next to the wall-clock
// columns, which keep the time as the user's wall clock (t's own fields), and
// tell the two occurrences of a repeated DST hour apart.
func timeToSqliteUtcTime(t *time.Time) interface{} {
	if t == nil {
		return sqlite.NULL
	}
	utc := t.UTC()
	return timeToSqliteTime(&utc)
}

func stringToSqliteString(s *string) interface{} {
	if s == nil {
		return sqlite.NULL
	}
	return sqlite.String(*s)
}

func SetDay(
	ctx context.Context,
	tx *sqlx.Tx,
	spaceId int64,
	lastModifiedVersion int64,
	date ParsedDate,
	dayExternalId string,
	wakeUpTime *time.Time,
	wakeUpTimeTz *time.Location,
	dinnerSize *DinnerSize,
	comment *string,
) error {
	dayId, err := getOrCreateDay(ctx, tx, spaceId, date, dayExternalId)
	if err != nil {
		return fmt.Errorf("SetWakeUpTime: %w", err)
	}
	res, err := table.Days.UPDATE(
		table.Days.WakeUpTime,
		table.Days.WakeUpTimeUtc,
		table.Days.WakeUpTimeTz,
		table.Days.LastModifiedVersion,
		table.Days.DinnerSize,
		table.Days.Comment,
	).
		SET(
			timeToSqliteTime(wakeUpTime),
			timeToSqliteUtcTime(wakeUpTime),
			sqlite.String(wakeUpTimeTz.String()),
			sqlite.Int64(lastModifiedVersion),
			dinnerSize.ToSql(),
			stringToSqliteString(comment),
		).
		WHERE(table.Days.ID.EQ(sqlite.Int32(dayId))).
		ExecContext(ctx, tx)
	if err != nil {
		return fmt.Errorf("could not update day: %w", err)
	}
	rowsChanged, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("could not check rows changed: %w", err)
	}
	if rowsChanged == 0 {
		return fmt.Errorf("no rows changed")
	}
	return nil
}

func SetDayV2(
	ctx context.Context,
	tx *sqlx.Tx,
	spaceId int64,
	lastModifiedVersion int64,
	date ParsedDate,
	dayExternalId string,
	wakeUpTime *time.Time,
	wakeUpTimeTz *time.Location,
	dinnerSize *DinnerSize,
) error {
	dayId, err := getOrCreateDay(ctx, tx, spaceId, date, dayExternalId)
	if err != nil {
		return fmt.Errorf("SetDayV2: %w", err)
	}
	res, err := table.Days.UPDATE(
		table.Days.WakeUpTime,
		table.Days.WakeUpTimeUtc,
		table.Days.WakeUpTimeTz,
		table.Days.LastModifiedVersion,
		table.Days.DinnerSize,
	).
		SET(
			timeToSqliteTime(wakeUpTime),
			timeToSqliteUtcTime(wakeUpTime),
			sqlite.String(wakeUpTimeTz.String()),
			sqlite.Int64(lastModifiedVersion),
			dinnerSize.ToSql(),
		).
		WHERE(table.Days.ID.EQ(sqlite.Int32(dayId))).
		ExecContext(ctx, tx)
	if err != nil {
		return fmt.Errorf("could not update day: %w", err)
	}
	rowsChanged, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("could not check rows changed: %w", err)
	}
	if rowsChanged == 0 {
		return fmt.Errorf("no rows changed")
	}
	return nil
}

func SetComment(
	ctx context.Context,
	tx *sqlx.Tx,
	spaceId int64,
	lastModifiedVersion int64,
	date ParsedDate,
	dayExternalId string,
	comment *string,
) error {
	dayId, err := getOrCreateDay(ctx, tx, spaceId, date, dayExternalId)
	if err != nil {
		return fmt.Errorf("SetComment: %w", err)
	}
	res, err := table.Days.UPDATE(
		table.Days.Comment,
		table.Days.LastModifiedVersion,
	).
		SET(
			stringToSqliteString(comment),
			sqlite.Int64(lastModifiedVersion),
		).
		WHERE(table.Days.ID.EQ(sqlite.Int32(dayId))).
		ExecContext(ctx, tx)
	if err != nil {
		return fmt.Errorf("could not update day comment: %w", err)
	}
	rowsChanged, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("could not check rows changed: %w", err)
	}
	if rowsChanged == 0 {
		return fmt.Errorf("no rows changed")
	}
	return nil
}

func AddPoop(
	ctx context.Context,
	log *logrus.Logger,
	tx *sqlx.Tx,
	spaceId int64,
	dayNewVersion int64,
	dayExternalId string,
	date ParsedDate,
	poopExternalId string,
	time time.Time,
	timeTz *time.Location,
) error {
	dayId, err := getOrCreateDay(ctx, tx, spaceId, date, dayExternalId)
	if err != nil {
		return err
	}
	newPoopQuery, newPoopArgs := table.Poops.INSERT(
		table.Poops.ExternalID,
		table.Poops.DayID,
		table.Poops.Time,
		table.Poops.TimeUtc,
		table.Poops.TimeTz,
	).VALUES(
		sqlite.String(poopExternalId),
		sqlite.Int32(dayId),
		timeToSqliteTime(&time),
		timeToSqliteUtcTime(&time),
		sqlite.String(timeTz.String()),
	).RETURNING(table.Poops.ID).Sql()
	var newPoopId int32
	if err := tx.GetContext(ctx, &newPoopId, newPoopQuery, newPoopArgs...); err != nil {
		return fmt.Errorf("could not insert poop: %w", err)
	}

	// Update version on the day
	res, err := table.Days.UPDATE(
		table.Days.LastModifiedVersion,
	).SET(
		sqlite.Int64(dayNewVersion),
	).WHERE(
		table.Days.ID.EQ(sqlite.Int32(dayId)),
	).ExecContext(ctx, tx)
	if err != nil {
		return fmt.Errorf("could not update day version: %w", err)
	}
	rowsChanged, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("could not check rows changed: %w", err)
	}
	if rowsChanged == 0 {
		err := fmt.Errorf("no rows changed when updating day")
		log.WithFields(logrus.Fields{
			"dayId":         dayId,
			"dayNewVersion": dayNewVersion,
		}).Error(err.Error())
		return err
	}

	return nil
}

func updateDayVersion(
	ctx context.Context,
	log *logrus.Logger,
	tx *sqlx.Tx,
	dayId int64,
	dayNewVersion int64,
) error {
	res, err := table.Days.UPDATE(
		table.Days.LastModifiedVersion,
	).SET(
		sqlite.Int64(dayNewVersion),
	).WHERE(
		table.Days.ID.EQ(sqlite.Int32(int32(dayId))),
	).ExecContext(ctx, tx)
	if err != nil {
		return fmt.Errorf("could not update day version: %w", err)
	}
	rowsChanged, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("could not check rows changed: %w", err)
	}
	if rowsChanged == 0 {
		err := fmt.Errorf("no rows changed when updating day")
		log.WithFields(logrus.Fields{
			"dayId":         dayId,
			"dayNewVersion": dayNewVersion,
		}).Error(err.Error())
		return err
	}
	return nil
}

func SetPoop(
	ctx context.Context,
	log *logrus.Logger,
	tx *sqlx.Tx,
	spaceId int64,
	dayNewVersion int64,
	dayExternalId string,
	date ParsedDate,
	poopExternalId string,
	time time.Time,
	timeTz *time.Location,
	onRun bool,
) error {
	dayId, err := getOrCreateDay(ctx, tx, spaceId, date, dayExternalId)
	if err != nil {
		return err
	}
	timeIntoRunMins := sqlite.NULL
	if onRun {
		timeIntoRunMins = sqlite.Int64(0)
	}
	updatedPoopRes, err := table.Poops.UPDATE(
		table.Poops.Time,
		table.Poops.TimeUtc,
		table.Poops.TimeTz,
		table.Poops.TimeIntoRunMinutes,
	).SET(
		timeToSqliteTime(&time),
		timeToSqliteUtcTime(&time),
		sqlite.String(timeTz.String()),
		timeIntoRunMins,
	).WHERE(
		table.Poops.ExternalID.EQ(sqlite.String(poopExternalId)).AND(
			table.Poops.DayID.EQ(sqlite.Int32(dayId)),
		)).ExecContext(ctx, tx)
	if err != nil {
		return fmt.Errorf("could not update poop: %w", err)
	}
	poopRowsChanged, err := updatedPoopRes.RowsAffected()
	if err != nil {
		return fmt.Errorf("could not check rows changed: %w", err)
	}
	if poopRowsChanged == 0 {
		log.WithFields(logrus.Fields{
			"day_id":           dayId,
			"poop_external_id": poopExternalId,
		}).Warn("no rows changed when updating poop")
	}

	if err := updateDayVersion(ctx, log, tx, int64(dayId), dayNewVersion); err != nil {
		return err
	}
	return nil
}

// RemovePoop soft-deletes the poop with the given external ID, if it belongs
// to a day in this space and isn't already deleted, and bumps that day's
// version. The poop is found by its own (globally unique) external ID rather
// than by the day ID the client sent: two clients can each make up a day ID
// for the same date, and the server keeps only the first, so the client's day
// ID may not be the one the poop is stored under.
func RemovePoop(
	ctx context.Context,
	log *logrus.Logger,
	tx *sqlx.Tx,
	spaceId int64,
	dayNewVersion int64,
	poopExternalId string,
) error {
	existingPoopQuery, existingPoopArgs := sqlite.SELECT(
		table.Poops.ID.AS("id"),
		table.Poops.DayID.AS("day_id"),
	).
		FROM(table.Poops.INNER_JOIN(table.Days, table.Poops.DayID.EQ(table.Days.ID))).
		WHERE(
			table.Poops.ExternalID.EQ(sqlite.String(poopExternalId)).
				AND(table.Days.SpaceID.EQ(sqlite.Int64(spaceId))).
				AND(table.Poops.DeletedAt.IS_NULL()),
		).Sql()
	var existingPoop struct {
		Id    int64 `db:"id"`
		DayId int64 `db:"day_id"`
	}
	if err := tx.GetContext(ctx, &existingPoop, existingPoopQuery, existingPoopArgs...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// Poop doesn't exist in this space, or is already deleted -- ignore
			log.WithFields(logrus.Fields{
				"space_id":         spaceId,
				"poop_external_id": poopExternalId,
			}).Warn("no poop to remove")
			return nil
		}
		return fmt.Errorf("could not query poop: %w", err)
	}
	deletedAt := time.Now()
	if _, err := table.Poops.UPDATE(
		table.Poops.DeletedAt,
	).SET(timeToSqliteTime(&deletedAt)).
		WHERE(
			table.Poops.ID.EQ(sqlite.Int64(existingPoop.Id)),
		).ExecContext(ctx, tx); err != nil {
		return fmt.Errorf("could not delete poop: %w", err)
	}

	if err := updateDayVersion(ctx, log, tx, existingPoop.DayId, dayNewVersion); err != nil {
		return err
	}
	return nil
}
