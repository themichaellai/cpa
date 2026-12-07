package main

// `run-app backfill-utc` fills poops.time_utc and days.wake_up_time_utc for
// rows written before those columns existed. Each row's wall clock is read in
// its zone with time.ParseInLocation, as pull reads it, so the UTC value is
// the moment pull returns. Only rows whose UTC column is NULL
// and whose wall clock and zone are set are touched, so it is safe to run more
// than once, and while the server is running.
//
// In production, after the migration has run and the new build is deployed:
//
//	fly ssh console -C "run-app backfill-utc"
//
// It uses the server's DB_PATH (a Fly secret, set in the ssh session too).

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/go-jet/jet/v2/sqlite"
	"github.com/jmoiron/sqlx"
	"github.com/plaid/go-envvar/envvar"
	"github.com/themichaellai/cpa/gen/table"
)

type backfillResult struct {
	Poops int64
	Days  int64
}

func runBackfillUtc() error {
	var env struct {
		DbPath string `envvar:"DB_PATH"`
	}
	if err := envvar.Parse(&env); err != nil {
		return fmt.Errorf("could not parse env vars: %w", err)
	}
	// mode=rw: a wrong DB_PATH fails here instead of creating an empty
	// database file there.
	db, err := sqlx.Connect("sqlite3", backfillDsn(env.DbPath))
	if err != nil {
		return fmt.Errorf("could not open database %q: %w", env.DbPath, err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	setPragmas(db)

	res, err := backfillUtc(context.Background(), db)
	if err != nil {
		return err
	}
	fmt.Printf("backfill-utc: updated %d poop(s) and %d day(s)\n", res.Poops, res.Days)
	return nil
}

// backfillDsn opens dbPath as the server does (_txlock=immediate), but only if
// the file already exists.
func backfillDsn(dbPath string) string {
	if !strings.HasPrefix(dbPath, "file:") {
		dbPath = "file:" + dbPath
	}
	return dbPath + "?mode=rw&_txlock=immediate"
}

func backfillUtc(ctx context.Context, db *sqlx.DB) (backfillResult, error) {
	return runInTransaction(ctx, db, func(tx *sqlx.Tx) (backfillResult, bool, error) {
		var res backfillResult

		var poops []struct {
			ID     int32  `db:"id"`
			Time   string `db:"time"`
			TimeTz string `db:"time_tz"`
		}
		q, args := sqlite.SELECT(table.Poops.ID.AS("id"), table.Poops.Time.AS("time"), table.Poops.TimeTz.AS("time_tz")).
			FROM(table.Poops).
			WHERE(table.Poops.TimeUtc.IS_NULL()).
			Sql()
		if err := tx.SelectContext(ctx, &poops, q, args...); err != nil {
			return res, false, fmt.Errorf("could not query poops: %w", err)
		}
		for _, p := range poops {
			utc, err := wallClockToUtc(p.Time, p.TimeTz)
			if err != nil {
				return res, false, fmt.Errorf("poop %d: %w", p.ID, err)
			}
			if _, err := table.Poops.UPDATE(table.Poops.TimeUtc).SET(sqlite.String(utc)).
				WHERE(table.Poops.ID.EQ(sqlite.Int32(p.ID)).AND(table.Poops.TimeUtc.IS_NULL())).
				ExecContext(ctx, tx); err != nil {
				return res, false, fmt.Errorf("could not update poop %d: %w", p.ID, err)
			}
			res.Poops++
		}

		var days []struct {
			ID           int32  `db:"id"`
			WakeUpTime   string `db:"wake_up_time"`
			WakeUpTimeTz string `db:"wake_up_time_tz"`
		}
		q, args = sqlite.SELECT(table.Days.ID.AS("id"), table.Days.WakeUpTime.AS("wake_up_time"), table.Days.WakeUpTimeTz.AS("wake_up_time_tz")).
			FROM(table.Days).
			WHERE(table.Days.WakeUpTimeUtc.IS_NULL().
				AND(table.Days.WakeUpTime.IS_NOT_NULL()).
				AND(table.Days.WakeUpTimeTz.IS_NOT_NULL())).
			Sql()
		if err := tx.SelectContext(ctx, &days, q, args...); err != nil {
			return res, false, fmt.Errorf("could not query days: %w", err)
		}
		for _, d := range days {
			utc, err := wallClockToUtc(d.WakeUpTime, d.WakeUpTimeTz)
			if err != nil {
				return res, false, fmt.Errorf("day %d: %w", d.ID, err)
			}
			if _, err := table.Days.UPDATE(table.Days.WakeUpTimeUtc).SET(sqlite.String(utc)).
				WHERE(table.Days.ID.EQ(sqlite.Int32(d.ID)).AND(table.Days.WakeUpTimeUtc.IS_NULL())).
				ExecContext(ctx, tx); err != nil {
				return res, false, fmt.Errorf("could not update day %d: %w", d.ID, err)
			}
			res.Days++
		}
		return res, false, nil
	})
}

// dbTimeLayout is the text format of the time columns, as SQLite's
// datetime() writes them.
const dbTimeLayout = "2006-01-02 15:04:05"

// wallClockToUtc reads a stored wall clock in its zone the way pull does, and
// formats the moment in UTC for a *_utc column. In the repeated hour of a DST
// fall-back this picks the first occurrence, as pull does.
func wallClockToUtc(wallClock, zone string) (string, error) {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return "", fmt.Errorf("could not load location %q: %w", zone, err)
	}
	t, err := time.ParseInLocation(dbTimeLayout, wallClock, loc)
	if err != nil {
		return "", fmt.Errorf("unexpected db time format %q: %w", wallClock, err)
	}
	return t.UTC().Format(dbTimeLayout), nil
}
