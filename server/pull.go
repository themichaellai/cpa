package main

import (
	"context"
	"fmt"
	"time"

	"github.com/go-jet/jet/v2/sqlite"
	"github.com/jmoiron/sqlx"
	"github.com/sirupsen/logrus"
	"github.com/themichaellai/cpa/gen/model"
	"github.com/themichaellai/cpa/gen/table"
)

type pullRequest struct {
	// Version of the type Replicache uses for the response JSON. The current
	// version is 1.
	PullVersion   int64  `json:"pullVersion"`
	ClientGroupId string `json:"clientGroupID"`
	// The cookie that was received last time a pull was done. null if this is
	// the first pull from this client.
	Cookie        *int64 `json:"cookie"`
	ProfileID     string `json:"profileID"`
	SchemaVersion string `json:"schemaVersion"`
}

// type PatchOperation =
//
//	| {
//	    op: 'put';
//	    key: string;
//	    value: JSONValue;
//	  }
//	| {op: 'del'; key: string}
//	| {op: 'clear'};
type patchOperationPut struct {
	Op    string      `json:"op"`
	Key   string      `json:"key"`
	Value interface{} `json:"value"`
}

type patchOperationDel struct {
	Op  string `json:"op"`
	Key string `json:"key"`
}

type pullResponse struct {
	Cookie                int64            `json:"cookie"`
	LastMutationIdChanges map[string]int32 `json:"lastMutationIDChanges"`
	Patch                 []interface{}    `json:"patch"`
}

type dayDb struct {
	model.Days
	Poops []model.Poops
}

func getDays(
	ctx context.Context,
	tx *sqlx.Tx,
	spaceId int64,
	previousVersion int64,
) ([]dayDb, error) {
	stmt := sqlite.SELECT(table.Days.AllColumns, table.Poops.AllColumns).FROM(
		table.Days.LEFT_JOIN(
			table.Poops,
			table.Poops.DayID.EQ(table.Days.ID).AND(table.Poops.DeletedAt.IS_NULL()),
		)).
		WHERE(table.Days.DeletedAt.IS_NULL().
			AND(table.Days.SpaceID.EQ(sqlite.Int64(spaceId))).
			AND(table.Days.LastModifiedVersion.GT(sqlite.Int64(previousVersion))),
		)
	var days []dayDb
	if err := stmt.QueryContext(ctx, tx, &days); err != nil {
		return nil, fmt.Errorf("could not get days: %w", err)
	}
	return days, nil
}

// getDeletedDayIds returns the external IDs of the space's days that were
// soft-deleted after previousVersion. Pull sends a del for each, so a client
// that still has one from an earlier pull drops it.
func getDeletedDayIds(
	ctx context.Context,
	tx *sqlx.Tx,
	spaceId int64,
	previousVersion int64,
) ([]string, error) {
	stmt := sqlite.SELECT(table.Days.ExternalID).FROM(table.Days).
		WHERE(table.Days.DeletedAt.IS_NOT_NULL().
			AND(table.Days.SpaceID.EQ(sqlite.Int64(spaceId))).
			AND(table.Days.LastModifiedVersion.GT(sqlite.Int64(previousVersion))),
		)
	var days []model.Days
	if err := stmt.QueryContext(ctx, tx, &days); err != nil {
		return nil, fmt.Errorf("could not get deleted days: %w", err)
	}
	ids := make([]string, 0, len(days))
	for _, d := range days {
		ids = append(ids, d.ExternalID)
	}
	return ids, nil
}

type poopRunResp struct {
	TimeIntoRunMins int64 `json:"timeIntoRunMinutes"`
}
type poopResp struct {
	Id   string       `json:"id"`
	Time string       `json:"time"`
	Run  *poopRunResp `json:"run"`
}

func newPoopResp(externalId string, t time.Time, loc *time.Location, timeIntoRunMinutes *int32) poopResp {
	var run *poopRunResp
	if timeIntoRunMinutes != nil {
		run = &poopRunResp{
			TimeIntoRunMins: int64(*timeIntoRunMinutes),
		}
	}
	return poopResp{
		Id:   externalId,
		Time: fmt.Sprintf("%s[%s]", t.Format(time.RFC3339), loc.String()),
		Run:  run,
	}
}

type wakeUpResp struct {
	Time string `json:"time"`
}

type dinnerResp struct {
	Size *string `json:"size"`
}
type dayResp struct {
	Id         string      `json:"id"`
	Date       string      `json:"date"`
	CoffeeTime *string     `json:"coffeeTime"`
	Dinner     *dinnerResp `json:"dinner"`
	WakeUpTime *wakeUpResp `json:"wakeUp"`
	Poops      []poopResp  `json:"poops"`
	Comment    *string     `json:"comment"`
}

// readDbTime returns the moment a stored time stands for, in its zone loc.
//
// It prefers the UTC column, the only one that tells apart the two
// occurrences of a repeated DST hour. If that's missing or no longer matches
// the wall clock (e.g. an older build edited the time after a rollback), it
// falls back to reading the wall clock in loc, which picks the first one.
func readDbTime(wallClock string, utc *string, loc *time.Location) (time.Time, error) {
	// The wall clock's own fields, without resolving them in loc.
	fields, err := time.Parse(dbTimeLayout, wallClock)
	if err != nil {
		return time.Time{}, fmt.Errorf("unexpected db time format %q: %w", wallClock, err)
	}
	if utc != nil {
		if u, err := time.Parse(dbTimeLayout, *utc); err == nil {
			if local := u.In(loc); local.Format(dbTimeLayout) == fields.Format(dbTimeLayout) {
				return local, nil
			}
		}
	}
	return time.ParseInLocation(dbTimeLayout, wallClock, loc)
}

func dayDbToResp(day dayDb) (dayResp, error) {
	var wakeUpTime *wakeUpResp
	if day.WakeUpTime != nil && day.WakeUpTimeTz != nil {
		loc, err := time.LoadLocation(*day.WakeUpTimeTz)
		if err != nil {
			return dayResp{}, fmt.Errorf("could not load location from db: %w", err)
		}
		t, err := readDbTime(*day.WakeUpTime, day.WakeUpTimeUtc, loc)
		if err != nil {
			return dayResp{}, err
		}
		wakeUpTime = &wakeUpResp{
			Time: fmt.Sprintf("%s[%s]", t.Format(time.RFC3339), loc.String()),
		}
	}
	poops := []poopResp{}
	for _, poop := range day.Poops {
		poopTimeTz, err := time.LoadLocation(poop.TimeTz)
		if err != nil {
			return dayResp{}, fmt.Errorf("could not load location from db: %w", err)
		}
		poopTime, err := readDbTime(poop.Time, poop.TimeUtc, poopTimeTz)
		if err != nil {
			return dayResp{}, err
		}
		poops = append(poops, newPoopResp(poop.ExternalID, poopTime, poopTimeTz, poop.TimeIntoRunMinutes))
	}
	return dayResp{
		Id:         day.ExternalID,
		Date:       day.Date,
		CoffeeTime: day.CoffeeTime,
		Dinner: &dinnerResp{
			Size: day.DinnerSize,
		},
		WakeUpTime: wakeUpTime,
		Poops:      poops,
		Comment:    day.Comment,
	}, nil
}

func getUpdatedClients(
	context context.Context,
	tx *sqlx.Tx,
	clientGroupId int64,
	previousVersion int64,
) ([]model.ReplicacheClients, error) {
	stmt := sqlite.SELECT(table.ReplicacheClients.AllColumns).FROM(table.ReplicacheClients).
		WHERE(table.ReplicacheClients.ReplicacheClientGroupID.EQ(sqlite.Int64(clientGroupId)).
			AND(table.ReplicacheClients.LastModifiedVersion.GT(sqlite.Int64(previousVersion))),
		)
	var clients []model.ReplicacheClients
	if err := stmt.QueryContext(context, tx, &clients); err != nil {
		return nil, fmt.Errorf("could not get clients: %w", err)
	}
	return clients, nil
}

func pull(
	ctx context.Context,
	db *sqlx.DB,
	userPassword string,
	req pullRequest,
) (pullResponse, error) {
	user, space, err := getUserAndSpace(ctx, db, userPassword)
	if err != nil {
		return pullResponse{}, err
	}
	pullResp, err := runInTransaction(ctx, db, func(tx *sqlx.Tx) (pullResponse, bool, error) {
		var previousVersion int64 = 0
		if req.Cookie != nil {
			previousVersion = *req.Cookie
		}
		log.WithFields(logrus.Fields{
			"req":              fmt.Sprintf("%#v", req),
			"previous_version": previousVersion,
		}).Info("processing pull request")
		clientGroup, err := getClientGroup(ctx, tx, req.ClientGroupId)
		if err != nil {
			return pullResponse{}, false, err
		}
		if clientGroup != nil {
			if clientGroup.UserId != user.Id {
				return pullResponse{}, false, UserError{
					Message:         "client group not found",
					internalMessage: "client group not owned by user",
				}
			}
			if clientGroup.SpaceExternalId != space.ExternalId {
				return pullResponse{}, false, UserError{
					Message:         "client group not found",
					internalMessage: "client group not in space",
				}
			}
		}
		// 7. Read all domain entities from the database that have spaceID ==
		// request.params.spaceID AND lastModifiedVersion > prevVersion
		days, err := getDays(ctx, tx, space.Id, previousVersion)
		if err != nil {
			return pullResponse{}, false, err
		}

		var clientGroupId int64 = -1
		if clientGroup != nil {
			clientGroupId = clientGroup.Id
		}
		// 8. Read all ReplicacheClient records for the requested client group that have lastModifiedVersion > prevVersion.
		clients, err := getUpdatedClients(ctx, tx, clientGroupId, previousVersion)
		if err != nil {
			return pullResponse{}, false, err
		}
		lastMutationIdChanges := map[string]int32{}
		for _, client := range clients {
			lastMutationIdChanges[client.ExternalID] = client.LastMutationID
		}
		patches := []interface{}{}
		// A pull without a cookie starts from an empty view, so it has
		// nothing to delete.
		if previousVersion > 0 {
			deletedDayIds, err := getDeletedDayIds(ctx, tx, space.Id, previousVersion)
			if err != nil {
				return pullResponse{}, false, err
			}
			for _, id := range deletedDayIds {
				patches = append(patches, patchOperationDel{
					Op:  "del",
					Key: fmt.Sprintf("day/%s", id),
				})
			}
		}
		for _, d := range days {
			putResp, err := dayDbToResp(d)
			if err != nil {
				return pullResponse{}, false, err
			}
			patches = append(patches, patchOperationPut{
				Op:    "put",
				Key:   fmt.Sprintf("day/%s", d.ExternalID),
				Value: putResp,
			})
		}

		return pullResponse{
			Cookie:                space.Version,
			LastMutationIdChanges: lastMutationIdChanges,
			Patch:                 patches,
		}, false, nil

	})
	if err != nil {
		return pullResponse{}, err
	}
	return pullResp, nil
}
