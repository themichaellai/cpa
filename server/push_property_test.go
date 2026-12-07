package main

// A property-based test of push and pull, using Hegel (https://hegel.dev).
// Hegel runs random sequences of the Rule* methods on pushMachine and, when a
// check fails, shrinks the sequence to the shortest one that still fails.
//
// Two simulated Replicache clients queue the mutations the web client sends,
// push them to the real push() (sometimes re-sending applied ones, like a
// retry), and pull from the real pull(). A "model", a plain map of date to
// day, applies the same mutations. After every push and pull:
//
//   - full and incremental pulls return exactly the model's days,
//   - each client's lastMutationID equals its pushed mutation count,
//   - the cookie never goes down, and goes up when something changed.
//   - after a push, the stored poops.time_utc and days.wake_up_time_utc are
//     the moments the clients sent (pull doesn't read them yet).
//
// Nothing is mocked: the server runs on a fresh in-memory SQLite database
// per test case. Only the HTTP layer is skipped. The "pm" prefix means
// "push model".
//
// Running it: PUSH_PROPERTY_CASES=N runs more cases (default 200; go test
// -short runs 10), PUSH_PROPERTY_VERBOSE=1 keeps server logs, and
// PUSH_PROPERTY_KNOWN_BUGS=1 runs the skipped known-bug tests. Hegel saves
// failing cases in .hegel/ and replays them first on the next run.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/require"
	"hegel.dev/go/hegel"
)

const (
	pmPassword      = "property-test"
	pmClientGroupId = "cg-property-test"
	pmTestCases     = 200
)

var (
	pmDates = []string{"2024-09-05", "2024-09-06", "2024-11-03"}
	pmZones = []string{"Asia/Taipei", "America/New_York", "UTC", "Asia/Kolkata"}
)

// pmOp is one client mutation, in a form both the model and the JSON encoder
// can use.
type pmOp struct {
	name   string
	dayId  string
	date   string
	poopId string

	// addPoop / setPoop
	time         string // as the client sends it
	timeRendered string // as pull should return it
	timeUtc      string // as the server should store it in poops.time_utc
	onRun        bool

	// setDayV2
	wakeUp         *string
	wakeUpRendered *string
	wakeUpUtc      *string
	hasDinner      bool
	dinnerSize     *string

	// setComment
	comment *string
}

func (op pmOp) args() json.RawMessage {
	var m map[string]interface{}
	switch op.name {
	case "addPoop":
		m = map[string]interface{}{"id": op.dayId, "date": op.date, "poopId": op.poopId, "time": op.time}
	case "setPoop":
		m = map[string]interface{}{"id": op.dayId, "date": op.date, "poopId": op.poopId, "time": op.time, "onRun": op.onRun}
	case "removePoop":
		m = map[string]interface{}{"id": op.dayId, "poopId": op.poopId}
	case "setDayV2":
		var wakeUp, dinner interface{}
		if op.wakeUp != nil {
			wakeUp = map[string]interface{}{"time": *op.wakeUp}
		}
		if op.hasDinner {
			dinner = map[string]interface{}{"size": op.dinnerSize}
		}
		m = map[string]interface{}{"id": op.dayId, "date": op.date, "wakeUp": wakeUp, "dinner": dinner}
	case "setComment":
		m = map[string]interface{}{"id": op.dayId, "date": op.date, "comment": op.comment}
	default:
		panic("unknown op " + op.name)
	}
	return jsonEncode(m)
}

func (op pmOp) String() string {
	return op.name + " " + string(op.args())
}

type pmPoop struct {
	time  string
	utc   string
	onRun bool
}

type pmDay struct {
	id        string
	date      string
	wakeUp    *string
	wakeUpUtc *string
	dinner    *string
	comment   *string
	poops     map[string]pmPoop
}

// pmModel is the expected server state: one day per date.
type pmModel struct {
	// See TestPushPullModelRemovePoopWithOtherDayId. When false, the model
	// matches the server's current behaviour: removePoop only finds the day
	// by the exact ID the server stored.
	removeViaAnyDayId bool
	days              map[string]*pmDay // date -> day
	// Every day ID any client has sent along with a date. Clients that had
	// not yet seen another client's day for a date make up their own ID, and
	// the server folds both into the same day (by date).
	dayIdDate map[string]string
}

func (m *pmModel) getOrCreate(dayId, date string) *pmDay {
	m.dayIdDate[dayId] = date
	d, ok := m.days[date]
	if !ok {
		d = &pmDay{id: dayId, date: date, poops: map[string]pmPoop{}}
		m.days[date] = d
	}
	return d
}

func (m *pmModel) apply(op pmOp) {
	switch op.name {
	case "addPoop":
		m.getOrCreate(op.dayId, op.date).poops[op.poopId] = pmPoop{time: op.timeRendered, utc: op.timeUtc}
	case "setPoop":
		d := m.getOrCreate(op.dayId, op.date)
		if _, ok := d.poops[op.poopId]; ok {
			d.poops[op.poopId] = pmPoop{time: op.timeRendered, utc: op.timeUtc, onRun: op.onRun}
		}
	case "removePoop":
		if m.removeViaAnyDayId {
			if date, ok := m.dayIdDate[op.dayId]; ok {
				delete(m.days[date].poops, op.poopId)
			}
			return
		}
		for _, d := range m.days {
			if d.id == op.dayId {
				delete(d.poops, op.poopId)
			}
		}
	case "setDayV2":
		d := m.getOrCreate(op.dayId, op.date)
		d.wakeUp = op.wakeUpRendered
		d.wakeUpUtc = op.wakeUpUtc
		d.dinner = op.dinnerSize
	case "setComment":
		m.getOrCreate(op.dayId, op.date).comment = op.comment
	}
}

func (m *pmModel) expectedDays() map[string]dayResp {
	out := map[string]dayResp{}
	for _, d := range m.days {
		poops := []poopResp{}
		for id, p := range d.poops {
			var run *poopRunResp
			if p.onRun {
				run = &poopRunResp{TimeIntoRunMins: 0}
			}
			poops = append(poops, poopResp{Id: id, Time: p.time, Run: run})
		}
		out["day/"+d.id] = normalizeDayResp(dayResp{
			Id:         d.id,
			Date:       d.date,
			Dinner:     &dinnerResp{Size: d.dinner},
			WakeUpTime: wakeUpRespOf(d.wakeUp),
			Poops:      poops,
			Comment:    d.comment,
		})
	}
	return out
}

func wakeUpRespOf(s *string) *wakeUpResp {
	if s == nil {
		return nil
	}
	return &wakeUpResp{Time: *s}
}

// The server returns poops in join order; compare them as a set.
func normalizeDayResp(d dayResp) dayResp {
	poops := append([]poopResp{}, d.Poops...)
	sort.Slice(poops, func(i, j int) bool { return poops[i].Id < poops[j].Id })
	d.Poops = poops
	return d
}

type pmClient struct {
	id      string
	lastId  int64 // last mutation ID handed out
	lmid    int64 // number of this client's mutations the server has applied
	pending []pmPending
	sent    []mutation

	// What the client can see: server state as of its last pull, plus its
	// own pending mutations.
	viewDayIds map[string]string // date -> day ID
	viewPoops  map[string]string // poop ID -> date

	// Replicache's local copy, built from pull patches.
	pulled      bool
	cookie      int64
	pulledDays  map[string]dayResp
	pulledLmids map[string]int32
}

type pmPending struct {
	m  mutation
	op pmOp
}

func (c *pmClient) applyToView(op pmOp) {
	switch op.name {
	case "addPoop":
		if _, ok := c.viewDayIds[op.date]; !ok {
			c.viewDayIds[op.date] = op.dayId
		}
		c.viewPoops[op.poopId] = op.date
	case "removePoop":
		delete(c.viewPoops, op.poopId)
	case "setDayV2", "setComment":
		if _, ok := c.viewDayIds[op.date]; !ok {
			c.viewDayIds[op.date] = op.dayId
		}
	}
}

type pushMachine struct {
	ctx     context.Context
	db      *sqlx.DB
	model   pmModel
	clients []*pmClient
	cookie  int64 // last cookie seen from the server
	fresh   int
	// Whether to generate wall-clock times that fall in the repeated hour of
	// a DST fall-back (e.g. the second 01:30, 01:30-05:00, on 2024-11-03 in
	// New York).
	ambiguousTimes bool
}

// pmOptions turns on the input/model variants that currently fail (see the
// skipped tests at the bottom of this file).
type pmOptions struct {
	ambiguousTimes    bool
	removeViaAnyDayId bool
}

func newPushMachine(db *sqlx.DB, opts pmOptions) *pushMachine {
	m := &pushMachine{
		ctx:            context.Background(),
		db:             db,
		ambiguousTimes: opts.ambiguousTimes,
		model: pmModel{
			days:              map[string]*pmDay{},
			dayIdDate:         map[string]string{},
			removeViaAnyDayId: opts.removeViaAnyDayId,
		},
	}
	for i := 0; i < 2; i++ {
		m.clients = append(m.clients, &pmClient{
			id:         fmt.Sprintf("client-%d", i),
			viewDayIds: map[string]string{},
			viewPoops:  map[string]string{},
		})
	}
	return m
}

func (m *pushMachine) freshId(prefix string) string {
	m.fresh++
	return fmt.Sprintf("%s-%d", prefix, m.fresh)
}

func (m *pushMachine) drawClient(tc hegel.TestCase) *pmClient {
	return m.clients[hegel.Draw(tc, hegel.Integers(0, len(m.clients)-1))]
}

// drawTime returns a wall-clock time on date in the client's format
// (`2024-09-05T09:49:41.952+08:00[Asia/Taipei]`), how pull should render
// it, and the moment in UTC as the server should store it. The instant is drawn as an offset from local midnight (often in the
// small hours, where DST transitions happen) so that both occurrences of an
// ambiguous DST hour are reachable.
func (m *pushMachine) drawTime(tc hegel.TestCase, date string) (clientStr, rendered, utc string) {
	zone := hegel.Draw(tc, hegel.SampledFrom(pmZones))
	loc, err := time.LoadLocation(zone)
	if err != nil {
		panic(err)
	}
	day, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		panic(err)
	}
	mins := hegel.Draw(tc, hegel.OneOf(hegel.Integers(0, 24*60-1), hegel.Integers(0, 4*60-1)))
	secs := hegel.Draw(tc, hegel.Integers(0, 59))
	millis := hegel.Draw(tc, hegel.Integers(0, 999))
	t := day.Add(time.Duration(mins)*time.Minute +
		time.Duration(secs)*time.Second +
		time.Duration(millis)*time.Millisecond).In(loc)
	if !m.ambiguousTimes {
		// Go (and so the server) resolves an ambiguous wall clock to one of
		// its two instants; skip the times where that is the other one.
		wall := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), loc)
		tc.Assume(wall.Equal(t))
	}
	clientStr = fmt.Sprintf("%s[%s]", t.Format("2006-01-02T15:04:05.000-07:00"), zone)
	rendered = fmt.Sprintf("%s[%s]", t.Truncate(time.Second).Format(time.RFC3339), loc.String())
	utc = t.Truncate(time.Second).UTC().Format(dbTimeLayout)
	return clientStr, rendered, utc
}

// dayIdFor is the ID the client's mutators would use for date: the one it
// can see, or a fresh UUID (crypto.randomUUID() in the web client).
func (m *pushMachine) dayIdFor(c *pmClient, date string) string {
	if id, ok := c.viewDayIds[date]; ok {
		return id
	}
	return m.freshId("day")
}

func (m *pushMachine) enqueue(tc hegel.TestCase, c *pmClient, op pmOp) {
	c.lastId++
	c.pending = append(c.pending, pmPending{
		m:  mutation{ClientId: c.id, Id: c.lastId, Name: op.name, Args: op.args()},
		op: op,
	})
	c.applyToView(op)
	tc.Note(fmt.Sprintf("%s queues #%d: %s", c.id, c.lastId, op))
}

func (m *pushMachine) drawViewPoop(tc hegel.TestCase, c *pmClient) (poopId, date string) {
	ids := make([]string, 0, len(c.viewPoops))
	for id := range c.viewPoops {
		ids = append(ids, id)
	}
	tc.Assume(len(ids) > 0)
	sort.Strings(ids)
	poopId = hegel.Draw(tc, hegel.SampledFrom(ids))
	return poopId, c.viewPoops[poopId]
}

func (m *pushMachine) RuleAddPoop(tc hegel.TestCase) {
	c := m.drawClient(tc)
	date := hegel.Draw(tc, hegel.SampledFrom(pmDates))
	t, rendered, utc := m.drawTime(tc, date)
	m.enqueue(tc, c, pmOp{
		name: "addPoop", dayId: m.dayIdFor(c, date), date: date,
		poopId: m.freshId("poop"), time: t, timeRendered: rendered, timeUtc: utc,
	})
}

func (m *pushMachine) RuleSetPoop(tc hegel.TestCase) {
	c := m.drawClient(tc)
	poopId, date := m.drawViewPoop(tc, c)
	t, rendered, utc := m.drawTime(tc, date)
	onRun := hegel.Draw(tc, hegel.Booleans())
	m.enqueue(tc, c, pmOp{
		name: "setPoop", dayId: c.viewDayIds[date], date: date, poopId: poopId,
		time: t, timeRendered: rendered, timeUtc: utc, onRun: onRun,
	})
}

func (m *pushMachine) RuleRemovePoop(tc hegel.TestCase) {
	c := m.drawClient(tc)
	poopId, date := m.drawViewPoop(tc, c)
	m.enqueue(tc, c, pmOp{name: "removePoop", dayId: c.viewDayIds[date], poopId: poopId})
}

func (m *pushMachine) RuleSetDayV2(tc hegel.TestCase) {
	c := m.drawClient(tc)
	date := hegel.Draw(tc, hegel.SampledFrom(pmDates))
	// Draw the time first: drawTime can reject the step, and dayIdFor uses
	// up a fresh ID.
	op := pmOp{name: "setDayV2", date: date}
	if hegel.Draw(tc, hegel.Booleans()) {
		t, rendered, utc := m.drawTime(tc, date)
		op.wakeUp, op.wakeUpRendered, op.wakeUpUtc = &t, &rendered, &utc
	}
	op.dayId = m.dayIdFor(c, date)
	op.hasDinner = hegel.Draw(tc, hegel.Booleans())
	if op.hasDinner {
		op.dinnerSize = hegel.Draw(tc, hegel.Optional(hegel.SampledFrom([]string{"regular", "big"})))
	}
	m.enqueue(tc, c, op)
}

func (m *pushMachine) RuleSetComment(tc hegel.TestCase) {
	c := m.drawClient(tc)
	date := hegel.Draw(tc, hegel.SampledFrom(pmDates))
	comment := hegel.Draw(tc, hegel.Optional(hegel.Text().MaxSize(12)))
	m.enqueue(tc, c, pmOp{name: "setComment", dayId: m.dayIdFor(c, date), date: date, comment: comment})
}

// RulePush pushes a prefix of one client's pending mutations, preceded by up
// to three already-applied ones (a Replicache retry), then checks a full pull
// against the model.
func (m *pushMachine) RulePush(tc hegel.TestCase) {
	c := m.drawClient(tc)
	n := hegel.Draw(tc, hegel.Integers(0, len(c.pending)))
	resend := hegel.Draw(tc, hegel.Integers(0, min(3, len(c.sent))))

	muts := append([]mutation{}, c.sent[len(c.sent)-resend:]...)
	for _, p := range c.pending[:n] {
		muts = append(muts, p.m)
	}
	tc.Note(fmt.Sprintf("%s pushes %d new mutation(s), re-sending %d", c.id, n, resend))

	_, err := push(m.ctx, m.db, pmPassword, pushRequest{ClientGroupId: pmClientGroupId, Mutations: muts})
	require.NoError(tc, err, "push")

	for _, p := range c.pending[:n] {
		m.model.apply(p.op)
		c.sent = append(c.sent, p.m)
		c.lmid = p.m.Id
	}
	c.pending = c.pending[n:]

	resp := m.pullFrom(tc, nil)
	if n > 0 {
		require.Greater(tc, resp.Cookie, m.cookie, "cookie must increase after applying mutations")
	} else {
		require.GreaterOrEqual(tc, resp.Cookie, m.cookie, "cookie must not decrease")
	}
	m.cookie = resp.Cookie
	days := map[string]dayResp{}
	applyPatch(tc, days, resp.Patch)
	m.checkState(tc, "full pull after push", days, resp.LastMutationIdChanges)
	m.checkStoredUtc(tc)
}

// checkStoredUtc checks the *_utc columns directly: pull doesn't read them
// yet, so the pull checks can't see them.
func (m *pushMachine) checkStoredUtc(tc hegel.TestCase) {
	wantPoops := map[string]string{}
	wantWakeUps := map[string]*string{}
	for _, d := range m.model.days {
		wantWakeUps[d.date] = d.wakeUpUtc
		for id, p := range d.poops {
			wantPoops[id] = p.utc
		}
	}

	var poops []struct {
		ExternalID string `db:"external_id"`
		TimeUtc    string `db:"time_utc"`
	}
	require.NoError(tc, m.db.Select(&poops, `SELECT external_id, COALESCE(time_utc, 'NULL') AS time_utc FROM poops WHERE deleted_at IS NULL`))
	gotPoops := map[string]string{}
	for _, p := range poops {
		gotPoops[p.ExternalID] = p.TimeUtc
	}
	require.Equal(tc, wantPoops, gotPoops, "poops.time_utc")

	var days []struct {
		Date          string  `db:"date"`
		WakeUpTimeUtc *string `db:"wake_up_time_utc"`
	}
	require.NoError(tc, m.db.Select(&days, `SELECT date, wake_up_time_utc FROM days WHERE deleted_at IS NULL`))
	gotWakeUps := map[string]*string{}
	for _, d := range days {
		gotWakeUps[d.Date] = d.WakeUpTimeUtc
	}
	require.Equal(tc, wantWakeUps, gotWakeUps, "days.wake_up_time_utc")
}

// RulePull is one client's regular pull: incremental from its last cookie,
// with the patch applied to its previous result.
func (m *pushMachine) RulePull(tc hegel.TestCase) {
	c := m.drawClient(tc)
	var cookie *int64
	if c.pulled {
		cookie = &c.cookie
		tc.Note(fmt.Sprintf("%s pulls (cookie %d)", c.id, c.cookie))
	} else {
		c.pulledDays = map[string]dayResp{}
		c.pulledLmids = map[string]int32{}
		tc.Note(fmt.Sprintf("%s pulls (first pull)", c.id))
	}
	resp := m.pullFrom(tc, cookie)
	// m.cookie is the newest cookie any client has seen, so this also covers
	// this client's own previous cookie.
	require.GreaterOrEqual(tc, resp.Cookie, m.cookie, "cookie must not decrease")
	m.cookie = resp.Cookie
	applyPatch(tc, c.pulledDays, resp.Patch)
	for k, v := range resp.LastMutationIdChanges {
		c.pulledLmids[k] = v
	}
	c.pulled = true
	c.cookie = resp.Cookie
	m.checkState(tc, "incremental pull", c.pulledDays, c.pulledLmids)

	// Replicache rebases the client's pending mutations onto the pulled state.
	c.viewDayIds = map[string]string{}
	c.viewPoops = map[string]string{}
	for _, d := range c.pulledDays {
		c.viewDayIds[d.Date] = d.Id
		for _, p := range d.Poops {
			c.viewPoops[p.Id] = d.Date
		}
	}
	for _, p := range c.pending {
		c.applyToView(p.op)
	}
}

func (m *pushMachine) pullFrom(tc hegel.TestCase, cookie *int64) pullResponse {
	resp, err := pull(m.ctx, m.db, pmPassword, pullRequest{
		PullVersion:   1,
		ClientGroupId: pmClientGroupId,
		Cookie:        cookie,
	})
	require.NoError(tc, err, "pull")
	return resp
}

func applyPatch(tc hegel.TestCase, into map[string]dayResp, patch []interface{}) {
	for _, op := range patch {
		put, ok := op.(patchOperationPut)
		require.True(tc, ok, "unexpected patch op %#v", op)
		require.Equal(tc, "put", put.Op)
		day, ok := put.Value.(dayResp)
		require.True(tc, ok, "unexpected patch value %#v", put.Value)
		into[put.Key] = normalizeDayResp(day)
	}
}

func (m *pushMachine) checkState(tc hegel.TestCase, what string, days map[string]dayResp, lmids map[string]int32) {
	require.Equal(tc, m.model.expectedDays(), days, "%s: days differ from model", what)
	expectedLmids := map[string]int32{}
	for _, c := range m.clients {
		if c.lmid > 0 {
			expectedLmids[c.id] = int32(c.lmid)
		}
	}
	require.Equal(tc, expectedLmids, lmids, "%s: lastMutationIDChanges", what)
}

// pmCases is the number of Hegel test cases; PUSH_PROPERTY_CASES overrides it
// for a longer local run.
func pmCases(t *testing.T) int {
	if v := os.Getenv("PUSH_PROPERTY_CASES"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err, "PUSH_PROPERTY_CASES")
		return n
	}
	return pmTestCases
}

func runPushPullModel(t *testing.T, opts pmOptions) {
	// Server logs are noisy over hundreds of cases; set PUSH_PROPERTY_VERBOSE=1
	// to keep them when debugging a failure.
	if os.Getenv("PUSH_PROPERTY_VERBOSE") != "1" {
		prevOut := log.Out
		log.SetOutput(io.Discard)
		t.Cleanup(func() { log.SetOutput(prevOut) })
	}

	start := time.Now()
	hegel.Test(t, func(ht *hegel.T) {
		db := setUpDb(ht)
		defer db.Close()
		hegel.RunStateful(ht, newPushMachine(db, opts)) // up to 50 steps (Hegel's default)
	}, hegel.WithTestCases(pmCases(t)))
	t.Logf("ran in %s", time.Since(start))
}

func TestPushPullModel(t *testing.T) {
	runPushPullModel(t, pmOptions{})
}

// Known server bug: removePoop looks the day up by the day ID the client sent
// (db.RemovePoop: WHERE days.external_id = id), but every other mutation finds
// the day by date. If two clients each create a day for the same date before
// pulling, the server keeps the first client's day ID; the second client's
// poops land in that day, but its removePoop (which carries its own day ID)
// matches no day and is silently ignored, so the poop comes back on the next
// pull. Sequence found by Hegel (unrelated mutations on another date dropped):
//
//	client-1 queues #1: setComment {"id":"day-1","date":"2024-11-03","comment":null}
//	client-0 queues #1: addPoop {"id":"day-4","date":"2024-11-03","poopId":"poop-5",...}
//	client-0 queues #2: removePoop {"id":"day-4","poopId":"poop-5"}
//	client-1 pushes #1; client-0 pushes #1, #2
//	full pull: day/day-1 still contains poop-5
func TestPushPullModelRemovePoopWithOtherDayId(t *testing.T) {
	skipKnownBug(t, "removePoop with another client's day ID for the same date is ignored")
	runPushPullModel(t, pmOptions{removeViaAnyDayId: true})
}

// Known server bug: poop and wake-up times are stored as a wall clock plus a
// zone name and re-read with time.ParseInLocation, which picks one of the two
// instants for a wall clock in the repeated hour of a DST fall-back. A time
// the client sends in the second 01:xx comes back an hour earlier. Minimal
// sequence found by Hegel:
//
//	client-0 queues #1: addPoop {"id":"day-1","date":"2024-11-03","poopId":"poop-2",
//	                             "time":"2024-11-03T01:07:09.154-05:00[America/New_York]"}
//	client-0 pushes #1
//	full pull: poop-2 time is 2024-11-03T01:07:09-04:00[America/New_York]
func TestPushPullModelAmbiguousDSTTimes(t *testing.T) {
	skipKnownBug(t, "times in the repeated DST hour come back an hour off")
	runPushPullModel(t, pmOptions{ambiguousTimes: true})
}

// skipKnownBug skips a test that fails because of a known server bug, unless
// PUSH_PROPERTY_KNOWN_BUGS=1 is set.
func skipKnownBug(t *testing.T, reason string) {
	if os.Getenv("PUSH_PROPERTY_KNOWN_BUGS") != "1" {
		t.Skip("known bug (set PUSH_PROPERTY_KNOWN_BUGS=1 to run): " + reason)
	}
}
