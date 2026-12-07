package db

import (
	"context"
	"time"

	"github.com/go-jet/jet/v2/sqlite"
	"github.com/jmoiron/sqlx"
	"github.com/themichaellai/cpa/gen/table"
)

type UsageStats struct {
	DailyUsage   int64 `json:"dailyUsage" db:"daily_usage"`
	WeeklyUsage  int64 `json:"weeklyUsage" db:"weekly_usage"`
	MonthlyUsage int64 `json:"monthlyUsage" db:"monthly_usage"`
}

func GetGlobalUsageStats(
	ctx context.Context,
	tx *sqlx.Tx,
) (UsageStats, error) {
	now := time.Now()

	// Calculate date boundaries
	today := now.Format("2006-01-02")
	weekAgo := now.AddDate(0, 0, -7).Format("2006-01-02")
	monthAgo := now.AddDate(0, -1, 0).Format("2006-01-02")

	// Count distinct spaces with data for each time period
	query, args := sqlite.
		SELECT(
			sqlite.COUNT(
				sqlite.DISTINCT(
					sqlite.CASE().
						WHEN(table.Days.Date.GT_EQ(sqlite.String(today))).
						THEN(table.Days.SpaceID).
						ELSE(sqlite.NULL),
				),
			).AS("daily_usage"),
			sqlite.COUNT(
				sqlite.DISTINCT(
					sqlite.CASE().
						WHEN(table.Days.Date.GT_EQ(sqlite.String(weekAgo))).
						THEN(table.Days.SpaceID).
						ELSE(sqlite.NULL),
				),
			).AS("weekly_usage"),
			sqlite.COUNT(
				sqlite.DISTINCT(
					sqlite.CASE().
						WHEN(table.Days.Date.GT_EQ(sqlite.String(monthAgo))).
						THEN(table.Days.SpaceID).
						ELSE(sqlite.NULL),
				),
			).AS("monthly_usage"),
		).
		FROM(table.Days.LEFT_JOIN(table.Poops, table.Poops.DayID.EQ(table.Days.ID).AND(table.Poops.DeletedAt.IS_NULL()))).
		WHERE(
			table.Days.DeletedAt.IS_NULL().
				AND(table.Days.Date.GT_EQ(sqlite.String(monthAgo))).
				AND(
					table.Days.WakeUpTime.IS_NOT_NULL().
						OR(table.Days.DinnerSize.IS_NOT_NULL()).
						OR(table.Days.Comment.IS_NOT_NULL()).
						OR(table.Poops.ID.IS_NOT_NULL()),
				),
		).
		Sql()

	var stats UsageStats
	if err := tx.GetContext(ctx, &stats, query, args...); err != nil {
		return UsageStats{}, err
	}

	return stats, nil
}
