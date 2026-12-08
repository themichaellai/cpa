package main

// A Hegel property test (https://hegel.dev) of the time round trip: a poop
// time and a wake-up time pushed through the real push mutations come back
// from pull as the same instant, in the same zone.
//
// Each test case draws two zoned times (instant + IANA zone) from Hegel's
// bundled time zone database, pushes them on a fresh in-memory database
// (addPoop, sometimes followed by setPoop, and setDayV2 or setDay), then pulls
// and checks, for both:
//
//   - the stored *_utc column is the pushed instant, to the second,
//   - pull returns that instant, named with the zone it was pushed with,
//   - and shows it with the offset the zone really has at that instant.
//
// Generation is biased toward DST and other offset transitions: Hegel's
// temporal.ZonedDatetimes already aims at them, and most draws are then moved
// to within a few hours (often a few seconds) of the nearest transition. Both
// occurrences of a repeated hour come up this way.
//
// Skipped hours: a time.Time can't hold a wall clock the clocks skipped, and
// the web client never sends one (it formats a native Date with the offset in
// force). A client could still send one, e.g. 02:30-05:00[America/New_York]
// on a spring-forward day, by pairing a wall clock with the offset from the
// other side of a transition. The test sends such strings too. The offset
// makes the instant unambiguous (07:30 UTC), so it is stored as that instant
// and pull returns it with the zone's real offset: 03:30-04:00, i.e. the
// skipped wall clock moves forward by the length of the gap.
//
// PULL_ROUNDTRIP_CASES=N runs more cases (default 300; go test -short runs
// fewer).

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/require"
	"hegel.dev/go/hegel"
	"hegel.dev/go/hegel/temporal"
)

const prtTestCases = 300

// The instants drawn. Phones and browsers only run in the present, but
// clocks are wrong and times get edited, so this is generous.
//
// It starts in 1972 because before then some zones had offsets with seconds
// in them (local mean time, e.g. Africa/Abidjan at -00:16:08 until 1912 and
// Africa/Monrovia at -00:44:30 until 1972-01-07). Pull formats times with
// time.RFC3339, whose offset drops the seconds, so for those instants the
// string it returns names a different instant (by up to 59 seconds) from the
// one stored. Known and not fixed: no real poop is that old.
var (
	prtMinInstant = time.Date(1972, time.January, 8, 0, 0, 0, 0, time.UTC)
	prtMaxInstant = time.Date(2200, time.December, 31, 23, 59, 59, 0, time.UTC)
)

// prtTime is a time as a client sends it, and what the server should make of
// it.
type prtTime struct {
	sent    string    // e.g. 2024-11-03T01:30:00-05:00[America/New_York]
	instant time.Time // the instant sent, to the second
	loc     *time.Location
}

// The kinds of time drawn, counted across a run to show the bias works.
var prtCounts struct {
	nearTransition, repeatedHour, skippedWallClock, otherOffset atomic.Int64
}

// prtDrawTime draws a zoned time and formats it the way a client would.
func prtDrawTime(tc hegel.TestCase) prtTime {
	t := hegel.Draw(tc, temporal.ZonedDatetimes().
		Zones(temporal.Zones().Source(temporal.BundledZoneSource())).
		Min(prtMinInstant).
		Max(prtMaxInstant).
		Precision(temporal.PrecisionMilliseconds))
	loc := t.Location()

	// Move most draws next to one of the transitions around t, if it has any.
	start, end := t.ZoneBounds()
	var bounds []time.Time
	for _, b := range []time.Time{start, end} {
		if !b.IsZero() && !b.Before(prtMinInstant) && !b.After(prtMaxInstant) {
			bounds = append(bounds, b)
		}
	}
	var bound time.Time
	if len(bounds) > 0 && hegel.Draw(tc, hegel.Integers(0, 3)) > 0 {
		bound = bounds[hegel.Draw(tc, hegel.Integers(0, len(bounds)-1))]
		secs := hegel.Draw(tc, hegel.OneOf(hegel.Integers(-3*3600, 3*3600), hegel.Integers(-2, 2)))
		millis := hegel.Draw(tc, hegel.Integers(0, 999))
		t = bound.Add(time.Duration(secs)*time.Second + time.Duration(millis)*time.Millisecond).In(loc)
		prtCounts.nearTransition.Add(1)
	}
	if prtInRepeatedHour(t) {
		prtCounts.repeatedHour.Add(1)
	}

	// Usually the offset in force, as the web client sends. Near a transition,
	// sometimes the offset from its other side: the same instant, with a wall
	// clock that may be one the clocks skipped.
	shown := t
	if !bound.IsZero() && hegel.Draw(tc, hegel.Integers(0, 2)) == 0 {
		_, before := bound.Add(-time.Second).In(loc).Zone()
		_, after := bound.In(loc).Zone()
		if _, now := t.Zone(); now == before {
			shown = t.In(time.FixedZone("", after))
		} else {
			shown = t.In(time.FixedZone("", before))
		}
		prtCounts.otherOffset.Add(1)
		if !prtWallClockExists(shown, loc) {
			prtCounts.skippedWallClock.Add(1)
		}
	}

	// The web client sends whole seconds; older clients sent milliseconds.
	layout := "2006-01-02T15:04:05Z07:00"
	if hegel.Draw(tc, hegel.Booleans()) {
		layout = "2006-01-02T15:04:05.000Z07:00"
	}
	formatted := shown.Format(layout)
	// The instant the string stands for. It's t (to the layout's precision)
	// unless the offset has seconds, which the layout drops.
	instant, err := time.Parse(time.RFC3339, formatted)
	require.NoError(tc, err)
	return prtTime{
		sent:    fmt.Sprintf("%s[%s]", formatted, loc.String()),
		instant: instant.Truncate(time.Second),
		loc:     loc,
	}
}

// prtInRepeatedHour says whether t's wall clock happens twice in its zone,
// i.e. t is within one of the transitions around it where the clocks go back
// by d, and no further than d from it.
func prtInRepeatedHour(t time.Time) bool {
	start, end := t.ZoneBounds()
	for _, b := range []time.Time{start, end} {
		if b.IsZero() {
			continue
		}
		_, before := b.Add(-time.Second).In(t.Location()).Zone()
		_, after := b.In(t.Location()).Zone()
		d := time.Duration(before-after) * time.Second
		if d > 0 && !t.Before(b.Add(-d)) && t.Before(b.Add(d)) {
			return true
		}
	}
	return false
}

// prtWallClockExists says whether shown's wall clock ever appears in loc.
func prtWallClockExists(shown time.Time, loc *time.Location) bool {
	in := time.Date(shown.Year(), shown.Month(), shown.Day(), shown.Hour(), shown.Minute(), shown.Second(), 0, loc)
	return in.Format(dbTimeLayout) == shown.Format(dbTimeLayout)
}

var prtZonedRegexp = regexp.MustCompile(`^(.+)\[(.+)\]$`)

// prtCheckPulled checks a time pull returned against the one pushed.
func prtCheckPulled(tc hegel.TestCase, what string, want prtTime, got string) {
	m := prtZonedRegexp.FindStringSubmatch(got)
	require.NotNil(tc, m, "%s: pull returned %q", what, got)
	gotInstant, err := time.Parse(time.RFC3339, m[1])
	require.NoError(tc, err, "%s: pull returned %q", what, got)
	require.Equal(tc, want.loc.String(), m[2], "%s: zone (sent %s, pulled %s)", what, want.sent, got)
	require.True(tc, gotInstant.Equal(want.instant),
		"%s: sent %s (%s UTC), pulled %s (%s UTC)", what, want.sent,
		want.instant.UTC().Format(dbTimeLayout), got, gotInstant.UTC().Format(dbTimeLayout))
	_, gotOffset := gotInstant.Zone()
	_, zoneOffset := want.instant.In(want.loc).Zone()
	require.Equal(tc, zoneOffset, gotOffset, "%s: offset of %s in %s (sent %s)", what, got, m[2], want.sent)
}

const prtClientGroupId = "cg-roundtrip"

// prtPush pushes one mutation through the real push. Unlike pushOne, a
// failure fails the Hegel test case, so Hegel can shrink it.
func prtPush(tc hegel.TestCase, db *sqlx.DB, id int64, name string, args map[string]interface{}) {
	_, err := push(context.Background(), db, "test", pushRequest{
		ClientGroupId: prtClientGroupId,
		Mutations:     []mutation{{ClientId: "client0", Id: id, Name: name, Args: jsonEncode(args)}},
	})
	require.NoError(tc, err, "push %s", name)
}

func prtPull(tc hegel.TestCase, db *sqlx.DB) pullResponse {
	resp, err := pull(context.Background(), db, "test", pullRequest{PullVersion: 1, ClientGroupId: prtClientGroupId})
	require.NoError(tc, err, "pull")
	return resp
}

func prtRoundTrip(ht *hegel.T) {
	db := setUpDb(ht)
	defer func() { _ = db.Close() }()
	dayId := "day-roundtrip"
	poopId := "poop-roundtrip"
	var mutationId int64
	nextId := func() int64 { mutationId++; return mutationId }

	poop := prtDrawTime(ht)
	date := poop.sent[:len("2006-01-02")]
	ht.Note("addPoop " + poop.sent)
	prtPush(ht, db, nextId(), "addPoop", map[string]interface{}{
		"id": dayId, "date": date, "poopId": poopId, "time": poop.sent,
	})
	if hegel.Draw(ht, hegel.Booleans()) {
		poop = prtDrawTime(ht)
		ht.Note("setPoop " + poop.sent)
		prtPush(ht, db, nextId(), "setPoop", map[string]interface{}{
			"id": dayId, "date": date, "poopId": poopId, "time": poop.sent, "onRun": false,
		})
	}

	wakeUp := prtDrawTime(ht)
	args := map[string]interface{}{
		"id": dayId, "date": date, "wakeUp": map[string]interface{}{"time": wakeUp.sent}, "dinner": nil,
	}
	mutator := hegel.Draw(ht, hegel.SampledFrom([]string{"setDayV2", "setDay"}))
	if mutator == "setDay" {
		args["comment"] = nil
	}
	ht.Note(mutator + " wakeUp " + wakeUp.sent)
	prtPush(ht, db, nextId(), mutator, args)

	var stored struct {
		Poop   string `db:"poop"`
		WakeUp string `db:"wake_up"`
	}
	require.NoError(ht, db.Get(&stored, `
		SELECT poops.time_utc AS poop, days.wake_up_time_utc AS wake_up
		FROM poops JOIN days ON poops.day_id = days.id`))
	require.Equal(ht, poop.instant.UTC().Format(dbTimeLayout), stored.Poop, "poops.time_utc (sent %s)", poop.sent)
	require.Equal(ht, wakeUp.instant.UTC().Format(dbTimeLayout), stored.WakeUp, "days.wake_up_time_utc (sent %s)", wakeUp.sent)

	resp := prtPull(ht, db)
	require.Len(ht, resp.Patch, 1)
	day := resp.Patch[0].(patchOperationPut).Value.(dayResp)
	require.Len(ht, day.Poops, 1)
	require.NotNil(ht, day.WakeUpTime)
	prtCheckPulled(ht, "poop", poop, day.Poops[0].Time)
	prtCheckPulled(ht, "wake-up", wakeUp, day.WakeUpTime.Time)
}

func TestPullRoundTripsPushedTimes(t *testing.T) {
	if os.Getenv("PUSH_PROPERTY_VERBOSE") != "1" {
		prevOut := log.Out
		log.SetOutput(io.Discard)
		t.Cleanup(func() { log.SetOutput(prevOut) })
	}
	cases := prtTestCases
	if testing.Short() {
		cases = 50
	}
	if v := os.Getenv("PULL_ROUNDTRIP_CASES"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err, "PULL_ROUNDTRIP_CASES")
		cases = n
	}
	hegel.Test(t, prtRoundTrip, hegel.WithTestCases(cases))
	t.Logf("times drawn near a transition: %d, in a repeated hour: %d, with the other side's offset: %d, of which skipped wall clocks: %d",
		prtCounts.nearTransition.Load(), prtCounts.repeatedHour.Load(),
		prtCounts.otherOffset.Load(), prtCounts.skippedWallClock.Load())
}
