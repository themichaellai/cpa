package main

// A property-based test of incremental pulls, using Hegel (https://hegel.dev).
//
// The property: for any history of changes, an incremental pull gives the
// same client view as a full pull. Replicache keeps the view it built as of
// each cookie and applies the next pull's patch on top of it, so for every
// cookie C the server ever returned, the view as of C plus pull(cookie C)
// must equal pull(no cookie) -- the same days, the same
// lastMutationIDChanges and the same new cookie.
//
// The machine pushes random mutations (every mutator push() supports, sent by
// several clients in two client groups of one space, and by a client in a
// second space) and soft-deletes days directly in the database, since no
// mutator deletes a day. After each change it takes a full pull for every
// client group and keeps it as the view as of the new cookie. RulePull then
// pulls from any earlier cookie (or none, or the current one) and compares.
//
// After every change it also checks that:
//   - each client's lastMutationID is the number of its mutations applied,
//   - the cookie went up,
//   - a space's pulls only hold days and poops its own clients created, and
//     the other space's pulls didn't change.
//
// Running it: PULL_PROPERTY_CASES=N runs more cases (default 200; go test
// -short runs 10) and PUSH_PROPERTY_VERBOSE=1 keeps server logs. The "pl"
// prefix means "pull".

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/require"
	"hegel.dev/go/hegel"
)

const plTestCases = 200

type plClient struct {
	id      string
	applied []mutation // mutations the server has applied, in order
}

type plGroup struct {
	id      string
	clients []*plClient
}

// plView is what a client group's Replicache holds as of a cookie.
type plView struct {
	cookie int64
	days   map[string]dayResp // key -> day
	// lmids is the lastMutationID of every client in the group that has
	// pushed anything.
	lmids map[string]int32
}

// plSnapshot is the state of a space as of one cookie: one view per group.
type plSnapshot struct {
	cookie int64
	views  map[string]plView // group ID -> view
}

type plSpace struct {
	name     string
	password string
	groups   []*plGroup

	// History of the space, oldest first. history[0] is the empty state
	// before anything was pushed, with cookie 0.
	history []plSnapshot

	// The day ID the server stores for each date: the first one sent for
	// it. Deleted days keep their row, so their date keeps its ID.
	dayIdByDate map[string]string
	deleted     map[string]bool // date -> day was soft-deleted
	// Every day and poop ID this space's clients sent, to check that
	// nothing from another space shows up.
	sentDayIds  map[string]bool
	sentPoopIds map[string]bool
	poopDates   map[string]string // poop ID -> date it was added on
	poopIds     []string          // in creation order, for sampling
}

func (s *plSpace) latest() plSnapshot {
	return s.history[len(s.history)-1]
}

type pullMachine struct {
	ctx    context.Context
	db     *sqlx.DB
	spaces []*plSpace
	fresh  int
}

func newPullMachine(db *sqlx.DB) *pullMachine {
	m := &pullMachine{ctx: context.Background(), db: db}
	// Space "a" has two client groups (two browsers), the first with two
	// clients (two tabs). Space "b" belongs to another user.
	for _, spec := range []struct {
		name   string
		groups []int
	}{{"a", []int{2, 1}}, {"b", []int{1}}} {
		s := &plSpace{
			name:        spec.name,
			password:    "pull-property-" + spec.name,
			dayIdByDate: map[string]string{},
			deleted:     map[string]bool{},
			sentDayIds:  map[string]bool{},
			sentPoopIds: map[string]bool{},
			poopDates:   map[string]string{},
		}
		empty := plSnapshot{views: map[string]plView{}}
		for gi, nClients := range spec.groups {
			g := &plGroup{id: fmt.Sprintf("cg-%s%d", spec.name, gi)}
			for ci := 0; ci < nClients; ci++ {
				g.clients = append(g.clients, &plClient{id: fmt.Sprintf("client-%s%d-%d", spec.name, gi, ci)})
			}
			s.groups = append(s.groups, g)
			empty.views[g.id] = plView{days: map[string]dayResp{}, lmids: map[string]int32{}}
		}
		s.history = []plSnapshot{empty}
		m.spaces = append(m.spaces, s)
	}
	return m
}

func (m *pullMachine) freshId(prefix string) string {
	m.fresh++
	return fmt.Sprintf("%s-%d", prefix, m.fresh)
}

func (m *pullMachine) drawSpace(tc hegel.TestCase) *plSpace {
	// Mostly space "a", which has the interesting client groups.
	return m.spaces[hegel.Draw(tc, hegel.SampledFrom([]int{0, 0, 0, 1}))]
}

func drawPlClient(tc hegel.TestCase, s *plSpace) (*plGroup, *plClient) {
	g := s.groups[hegel.Draw(tc, hegel.Integers(0, len(s.groups)-1))]
	return g, g.clients[hegel.Draw(tc, hegel.Integers(0, len(g.clients)-1))]
}

// drawDayId is the day ID a client sends for date: usually the one the
// server has, sometimes one it made up because it hadn't seen that day yet
// (the server folds it into the existing day).
func (m *pullMachine) drawDayId(tc hegel.TestCase, s *plSpace, date string) string {
	if id, ok := s.dayIdByDate[date]; ok && hegel.Draw(tc, hegel.Integers(0, 3)) > 0 {
		return id
	}
	return m.freshId("day-" + s.name)
}

// drawPlTime is a time on date in the client's format. The pull results are
// only compared with each other, so it doesn't matter how pull renders it.
func drawPlTime(tc hegel.TestCase, date string) string {
	zone := hegel.Draw(tc, hegel.SampledFrom(pmZones))
	loc, err := time.LoadLocation(zone)
	if err != nil {
		panic(err)
	}
	day, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		panic(err)
	}
	t := day.Add(time.Duration(hegel.Draw(tc, hegel.Integers(0, 24*60-1))) * time.Minute).In(loc)
	return fmt.Sprintf("%s[%s]", t.Format("2006-01-02T15:04:05.000-07:00"), zone)
}

func (m *pullMachine) drawPoop(tc hegel.TestCase, s *plSpace) (poopId, date string) {
	tc.Assume(len(s.poopIds) > 0)
	poopId = hegel.Draw(tc, hegel.SampledFrom(s.poopIds))
	return poopId, s.poopDates[poopId]
}

func (m *pullMachine) RuleAddPoop(tc hegel.TestCase) {
	s := m.drawSpace(tc)
	g, c := drawPlClient(tc, s)
	date := hegel.Draw(tc, hegel.SampledFrom(pmDates))
	poopId := m.freshId("poop-" + s.name)
	op := pmOp{name: "addPoop", dayId: m.drawDayId(tc, s, date), date: date, poopId: poopId, time: drawPlTime(tc, date)}
	s.sentPoopIds[poopId] = true
	s.poopDates[poopId] = date
	s.poopIds = append(s.poopIds, poopId)
	m.push(tc, s, g, c, op.name, op.args(), date, op.dayId)
}

// RuleSetPoop edits a poop's time and run, possibly one already removed.
func (m *pullMachine) RuleSetPoop(tc hegel.TestCase) {
	s := m.drawSpace(tc)
	g, c := drawPlClient(tc, s)
	poopId, date := m.drawPoop(tc, s)
	op := pmOp{
		name: "setPoop", dayId: m.drawDayId(tc, s, date), date: date, poopId: poopId,
		time: drawPlTime(tc, date), onRun: hegel.Draw(tc, hegel.Booleans()),
	}
	m.push(tc, s, g, c, op.name, op.args(), date, op.dayId)
}

// RuleRemovePoop removes a poop, possibly one already removed.
func (m *pullMachine) RuleRemovePoop(tc hegel.TestCase) {
	s := m.drawSpace(tc)
	g, c := drawPlClient(tc, s)
	poopId, date := m.drawPoop(tc, s)
	op := pmOp{name: "removePoop", dayId: m.drawDayId(tc, s, date), poopId: poopId}
	// removePoop finds the poop by its own ID and never creates a day.
	m.push(tc, s, g, c, op.name, op.args(), "", "")
}

func (m *pullMachine) drawWakeUpAndDinner(tc hegel.TestCase, date string) (wakeUp, dinner interface{}) {
	if hegel.Draw(tc, hegel.Booleans()) {
		wakeUp = map[string]interface{}{"time": drawPlTime(tc, date)}
	}
	if hegel.Draw(tc, hegel.Booleans()) {
		dinner = map[string]interface{}{"size": hegel.Draw(tc, hegel.Optional(hegel.SampledFrom([]string{"regular", "big"})))}
	}
	return wakeUp, dinner
}

func (m *pullMachine) RuleSetDayV2(tc hegel.TestCase) {
	s := m.drawSpace(tc)
	g, c := drawPlClient(tc, s)
	date := hegel.Draw(tc, hegel.SampledFrom(pmDates))
	dayId := m.drawDayId(tc, s, date)
	wakeUp, dinner := m.drawWakeUpAndDinner(tc, date)
	args := jsonEncode(map[string]interface{}{"id": dayId, "date": date, "wakeUp": wakeUp, "dinner": dinner})
	m.push(tc, s, g, c, "setDayV2", args, date, dayId)
}

// RuleSetDay is the older mutator that sets the comment too.
func (m *pullMachine) RuleSetDay(tc hegel.TestCase) {
	s := m.drawSpace(tc)
	g, c := drawPlClient(tc, s)
	date := hegel.Draw(tc, hegel.SampledFrom(pmDates))
	dayId := m.drawDayId(tc, s, date)
	wakeUp, dinner := m.drawWakeUpAndDinner(tc, date)
	comment := hegel.Draw(tc, hegel.Optional(hegel.Text().MaxSize(8)))
	args := jsonEncode(map[string]interface{}{"id": dayId, "date": date, "wakeUp": wakeUp, "dinner": dinner, "comment": comment})
	m.push(tc, s, g, c, "setDay", args, date, dayId)
}

func (m *pullMachine) RuleSetComment(tc hegel.TestCase) {
	s := m.drawSpace(tc)
	g, c := drawPlClient(tc, s)
	date := hegel.Draw(tc, hegel.SampledFrom(pmDates))
	op := pmOp{name: "setComment", dayId: m.drawDayId(tc, s, date), date: date,
		comment: hegel.Draw(tc, hegel.Optional(hegel.Text().MaxSize(8)))}
	m.push(tc, s, g, c, op.name, op.args(), date, op.dayId)
}

// RuleAddDay is the oldest mutator. It fails if the date already has a day
// with another ID, so it's only sent with the ID the server has.
func (m *pullMachine) RuleAddDay(tc hegel.TestCase) {
	s := m.drawSpace(tc)
	g, c := drawPlClient(tc, s)
	date := hegel.Draw(tc, hegel.SampledFrom(pmDates))
	dayId, ok := s.dayIdByDate[date]
	if !ok {
		dayId = m.freshId("day-" + s.name)
	}
	m.push(tc, s, g, c, "addDay", jsonEncode(map[string]interface{}{"id": dayId, "date": date}), date, dayId)
}

// RuleDeleteDay soft-deletes a day directly in the database, the way the
// schema allows (deleted_at, with a new version for the day and the space).
// No mutator deletes a day, so this stands in for one.
func (m *pullMachine) RuleDeleteDay(tc hegel.TestCase) {
	s := m.drawSpace(tc)
	dates := []string{}
	for date := range s.dayIdByDate {
		if !s.deleted[date] {
			dates = append(dates, date)
		}
	}
	tc.Assume(len(dates) > 0)
	sort.Strings(dates)
	date := hegel.Draw(tc, hegel.SampledFrom(dates))
	tc.Note(fmt.Sprintf("space %s: delete day %s (%s)", s.name, date, s.dayIdByDate[date]))
	softDeleteDay(tc, m.db, s.dayIdByDate[date])
	s.deleted[date] = true
	m.recordChange(tc, s)
}

// softDeleteDay marks a day deleted and bumps its version and its space's.
func softDeleteDay(t require.TestingT, db *sqlx.DB, dayExternalId string) {
	tx, err := db.Beginx()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var spaceId, version int64
	require.NoError(t, tx.QueryRow(`
    SELECT spaces.id, spaces.version
    FROM days JOIN spaces ON days.space_id = spaces.id
    WHERE days.external_id = $1
  `, dayExternalId).Scan(&spaceId, &version))
	_, err = tx.Exec(`UPDATE days SET deleted_at = $1, last_modified_version = $2 WHERE external_id = $3`,
		time.Now().UTC().Format(dbTimeLayout), version+1, dayExternalId)
	require.NoError(t, err)
	_, err = tx.Exec(`UPDATE spaces SET version = $1 WHERE id = $2`, version+1, spaceId)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
}

// push sends the client's next mutation, sometimes after re-sending up to
// two it already applied (a Replicache retry), then records the new state.
// date and dayId are the day the mutation creates if the date has none.
func (m *pullMachine) push(tc hegel.TestCase, s *plSpace, g *plGroup, c *plClient, name string, args json.RawMessage, date, dayId string) {
	resend := hegel.Draw(tc, hegel.Integers(0, min(2, len(c.applied))))
	mut := mutation{ClientId: c.id, Id: int64(len(c.applied) + 1), Name: name, Args: args}
	muts := append(append([]mutation{}, c.applied[len(c.applied)-resend:]...), mut)
	tc.Note(fmt.Sprintf("space %s: %s pushes #%d %s %s (re-sending %d)", s.name, c.id, mut.Id, name, args, resend))

	_, err := push(m.ctx, m.db, s.password, pushRequest{ClientGroupId: g.id, Mutations: muts})
	require.NoError(tc, err, "push")
	c.applied = append(c.applied, mut)
	if dayId != "" {
		s.sentDayIds[dayId] = true
		if _, ok := s.dayIdByDate[date]; !ok {
			s.dayIdByDate[date] = dayId
		}
	}
	m.recordChange(tc, s)
}

// recordChange takes a full pull for each of s's client groups after a
// change, checks it, and adds it to s's history as the view as of its
// cookie.
func (m *pullMachine) recordChange(tc hegel.TestCase, s *plSpace) {
	prev := s.latest()
	snap := plSnapshot{views: map[string]plView{}}
	for i, g := range s.groups {
		v := m.fullPull(tc, s, g)
		if i == 0 {
			snap.cookie = v.cookie
		} else {
			require.Equal(tc, snap.cookie, v.cookie, "client groups in a space get different cookies")
			require.Equal(tc, snap.views[s.groups[0].id].days, v.days, "client groups in a space see different days")
		}
		snap.views[g.id] = v

		expected := map[string]int32{}
		for _, c := range g.clients {
			if len(c.applied) > 0 {
				expected[c.id] = int32(len(c.applied))
			}
		}
		require.Equal(tc, expected, v.lmids, "%s: lastMutationIDChanges in a full pull", g.id)
	}
	require.Greater(tc, snap.cookie, prev.cookie, "cookie must go up after a change")

	for _, d := range snap.views[s.groups[0].id].days {
		require.True(tc, s.sentDayIds[d.Id], "space %s pull has day %s from another space", s.name, d.Id)
		for _, p := range d.Poops {
			require.True(tc, s.sentPoopIds[p.Id], "space %s pull has poop %s from another space", s.name, p.Id)
		}
	}
	s.history = append(s.history, snap)

	// Nothing that happened in s shows up in the other spaces.
	for _, other := range m.spaces {
		if other == s {
			continue
		}
		want := other.latest()
		for _, g := range other.groups {
			v := m.fullPull(tc, other, g)
			if len(other.history) == 1 {
				// Never changed: its cookie is 0 like the empty state.
				require.Empty(tc, v.days, "space %s changed by a change in %s", other.name, s.name)
				continue
			}
			require.Equal(tc, want.views[g.id], v, "space %s changed by a change in %s", other.name, s.name)
		}
	}
}

func (m *pullMachine) fullPull(tc hegel.TestCase, s *plSpace, g *plGroup) plView {
	resp := m.pull(tc, s, g, nil)
	v := plView{cookie: resp.Cookie, days: map[string]dayResp{}, lmids: map[string]int32{}}
	applyPlPatch(tc, v.days, resp.Patch)
	maps.Copy(v.lmids, resp.LastMutationIdChanges)
	return v
}

func (m *pullMachine) pull(tc hegel.TestCase, s *plSpace, g *plGroup, cookie *int64) pullResponse {
	resp, err := pull(m.ctx, m.db, s.password, pullRequest{PullVersion: 1, ClientGroupId: g.id, Cookie: cookie})
	require.NoError(tc, err, "pull")
	return resp
}

// RulePull is the property: a client group's view as of any earlier cookie,
// plus an incremental pull from that cookie, equals a full pull.
func (m *pullMachine) RulePull(tc hegel.TestCase) {
	s := m.drawSpace(tc)
	g := s.groups[hegel.Draw(tc, hegel.Integers(0, len(s.groups)-1))]

	// Which earlier state the client is in: none (a first pull), or any
	// cookie in the history, often the current one.
	idx := hegel.Draw(tc, hegel.OneOf(
		hegel.Integers(-1, len(s.history)-1),
		hegel.Just(len(s.history)-1),
	))
	base := plView{days: map[string]dayResp{}, lmids: map[string]int32{}}
	var cookie *int64
	from := "no cookie"
	if idx >= 0 {
		v := s.history[idx].views[g.id]
		base.cookie = v.cookie
		maps.Copy(base.days, v.days)
		maps.Copy(base.lmids, v.lmids)
		cookie = &v.cookie
		from = fmt.Sprintf("cookie %d", v.cookie)
		tc.Note(fmt.Sprintf("space %s: %s pulls from cookie %d (state %d of %d)", s.name, g.id, base.cookie, idx, len(s.history)-1))
	} else {
		tc.Note(fmt.Sprintf("space %s: %s pulls with no cookie", s.name, g.id))
	}

	resp := m.pull(tc, s, g, cookie)
	applyPlPatch(tc, base.days, resp.Patch)
	maps.Copy(base.lmids, resp.LastMutationIdChanges)
	base.cookie = resp.Cookie

	// Pull doesn't change anything, so a full pull now gives the newest
	// state.
	full := m.fullPull(tc, s, g)
	if len(s.history) > 1 {
		require.Equal(tc, s.latest().views[g.id], full, "full pull differs from the last one")
	}
	require.Equal(tc, full, base, "view as of %s plus incremental pull differs from a full pull", from)

	if cookie != nil && *cookie == full.cookie {
		require.Empty(tc, resp.LastMutationIdChanges, "pull from the current cookie changes lastMutationIDs")
	}
}

// applyPlPatch applies a pull patch the way Replicache does, after a JSON
// round trip like the real response: clear, put and del, in order.
func applyPlPatch(tc hegel.TestCase, into map[string]dayResp, patch []interface{}) {
	bs, err := json.Marshal(patch)
	require.NoError(tc, err)
	var ops []struct {
		Op    string          `json:"op"`
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}
	require.NoError(tc, json.Unmarshal(bs, &ops))
	for _, op := range ops {
		switch op.Op {
		case "clear":
			clear(into)
		case "put":
			var day dayResp
			require.NoError(tc, json.Unmarshal(op.Value, &day), "put %s", op.Key)
			into[op.Key] = normalizeDayResp(day)
		case "del":
			delete(into, op.Key)
		default:
			require.Fail(tc, "unknown patch op", "%q", op.Op)
		}
	}
}

func plCases(t *testing.T) int {
	if v := os.Getenv("PULL_PROPERTY_CASES"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err, "PULL_PROPERTY_CASES")
		return n
	}
	return plTestCases
}

func TestIncrementalPullModel(t *testing.T) {
	if os.Getenv("PUSH_PROPERTY_VERBOSE") != "1" {
		prevOut := log.Out
		log.SetOutput(io.Discard)
		t.Cleanup(func() { log.SetOutput(prevOut) })
	}

	start := time.Now()
	hegel.Test(t, func(ht *hegel.T) {
		db := setUpDb(ht)
		defer func() { _ = db.Close() }()
		hegel.RunStateful(ht, newPullMachine(db))
	}, hegel.WithTestCases(plCases(t)))
	t.Logf("ran in %s", time.Since(start))
}
