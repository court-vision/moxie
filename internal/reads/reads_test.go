package reads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/store"
	"github.com/court-vision/moxie/internal/testdb"
)

// noon is the last one that is two hours ago: what happens in the two hours around it is all on one day, and has happened.
func noon() time.Time { return theNoon }

var theNoon = midnight(time.Now().Add(-14 * time.Hour)).Add(12 * time.Hour)

func ready(t *testing.T) (*Reader, *store.Store, *pgxpool.Pool) {
	t.Helper()
	url, owner := testdb.Open(t)
	s, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	r, err := Open(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r, s, owner
}

func point(metric, subject string, outcome contract.Outcome, at time.Time, value float64) contract.Point {
	p := contract.Point{ID: uuid.New(), At: at, Metric: metric, Subject: subject, Outcome: outcome}
	if value >= 0 {
		p.Value = &value
	}
	return p
}

func take(t *testing.T, s *store.Store, service string, points ...contract.Point) {
	t.Helper()
	for some := range slices.Chunk(points, 5000) {
		if _, err := s.Take(context.Background(), contract.Points{Service: service, Points: some}); err != nil {
			t.Fatal(err)
		}
	}
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func text(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// near says whether a size from the daily totals is as near to the real one as they can say.
func near(got *float64, want float64) bool { return got != nil && math.Abs(*got-want) <= 0.05*want }

func until(at time.Time) *time.Time { return &at }

func apartBy(by ...contract.Apart) []contract.Apart { return by }

func requests() []contract.Point {
	var out []contract.Point
	for i := range 100 {
		p := point("api.request", "GET /v1/teams", contract.OK, noon().Add(time.Duration(i)*time.Minute), float64(i+1))
		p.Labels = map[string]string{"user": fmt.Sprint(i % 7), "status": "200"}
		p.Detail = json.RawMessage(`{"parts": {"espn": 2.5, "app": 1}, "calls": {"espn": 1}, "key": "k", "wrong": {"espn": "a lot"}}`)
		if i%10 == 0 {
			p.Outcome, p.Why, p.Labels["status"] = contract.Failed, "ESPN didn't answer", "502"
			p.Detail = json.RawMessage(`{"parts": 7}`)
		}
		out = append(out, p)
	}
	return append(out, point("api.request", "POST /v1/moves", contract.Refused, noon(), -1))
}

func TestTotalsOfAFewPoints(t *testing.T) {
	r, s, _ := ready(t)
	take(t, s, "backend", requests()...)
	take(t, s, "features", point("api.request", "GET /v1/teams", contract.OK, noon(), 1000))
	day := contract.Which{Metrics: []string{"api.request"}, Services: []string{"backend"}, Since: noon(), Until: until(noon().Add(3 * time.Hour))}

	found := must[contract.Totals](t)(r.Totals(context.Background(), contract.AskTotals{
		Which: day, By: apartBy("service", "subject"), Different: "user", Maps: []string{"parts", "calls", "wrong", "none"}}))
	if found.Read != contract.FromPoints || len(found.Totals) != 2 {
		t.Fatalf("%s", text(found))
	}
	of := found.Totals[0]
	if of.Service != "backend" || of.Subject != "GET /v1/teams" || of.Metric != "" || of.OK != 90 || of.Failed != 10 || of.Different != 7 {
		t.Errorf("who and how many: %s", text(of))
	}
	if *of.P50 != 50.5 || *of.P75 != 75.25 || math.Abs(*of.P95-95.05) > 1e-9 || math.Abs(*of.P99-99.01) > 1e-9 || *of.Longest != 100 || *of.Mean != 50.5 {
		t.Errorf("how big: %s", text(of))
	}
	if !of.First.Equal(noon()) || !of.Last.Equal(noon().Add(99*time.Minute)) || of.LastDay != dayOf(noon()) {
		t.Errorf("when: %s", text(of))
	}
	if again := must[contract.Totals](t)(r.Totals(context.Background(), contract.AskTotals{
		Which: day, By: apartBy("service", "subject"), Maps: []string{"calls", "parts", "calls"}})); again.Totals[0].Maps["calls"].Sums["espn"] != 90 {
		t.Errorf("a map that is asked for twice: %s", text(again))
	}
	if maps := text(of.Maps); maps != `{"calls":{"points":90,"sums":{"espn":90}},"parts":{"points":90,"sums":{"app":90,"espn":225}},"wrong":{"points":90,"sums":{}}}` {
		t.Errorf("maps: %s", maps)
	}
	if no := found.Totals[1]; no.Subject != "POST /v1/moves" || no.Refused != 1 || no.P50 != nil || no.Maps != nil {
		t.Errorf("one with no value: %s", text(no))
	}

	ask := func(ask contract.AskTotals, narrower func(*contract.Which)) []contract.Total {
		t.Helper()
		ask.Which = day
		narrower(&ask.Which)
		return must[contract.Totals](t)(r.Totals(context.Background(), ask)).Totals
	}
	if all := ask(contract.AskTotals{}, func(w *contract.Which) { w.Services = nil }); len(all) != 1 || all[0].OK != 91 {
		t.Errorf("told apart by nothing: %s", text(all))
	}
	if none := ask(contract.AskTotals{}, func(w *contract.Which) { w.Metrics = []string{"nothing"} }); len(none) != 0 {
		t.Errorf("of nothing: %s", text(none))
	}
	why := ask(contract.AskTotals{By: apartBy("outcome", "why")}, func(w *contract.Which) { w.Outcomes = []contract.Outcome{contract.Failed, contract.Refused} })
	if len(why) != 2 || why[0].Why != "ESPN didn't answer" || why[0].Outcome != contract.Failed || why[0].Failed != 10 || why[1].Why != "" {
		t.Errorf("reasons: %s", text(why))
	}
	label := ask(contract.AskTotals{ByLabels: []string{"status", "none"}}, func(w *contract.Which) { w.Labels = map[string]string{"user": "3"} })
	if len(label) != 2 || label[0].Labels["status"] != "200" || label[0].Labels["none"] != "" || label[0].OK+label[1].Failed != 14 {
		t.Errorf("by a label, of one user: %s", text(label))
	}
	if one := ask(contract.AskTotals{Slice: math.MaxInt}, func(*contract.Which) {}); len(one) != 1 || one[0].OK != 90 || one[0].At.Unix() != 0 {
		t.Errorf("in one long slice: %s", text(one))
	}
	slices := ask(contract.AskTotals{Slice: 1800}, func(w *contract.Which) { w.Subject = "GET /v1/teams" })
	if len(slices) != 4 || !slices[1].At.Equal(noon().Add(30*time.Minute)) || slices[1].OK+slices[1].Failed != 30 || slices[3].OK != 9 {
		t.Errorf("by time: %s", text(slices))
	}
}

func TestTheSizeOfSomethingElse(t *testing.T) {
	r, s, _ := ready(t)
	p := point("features.answer", "trades", contract.OK, noon(), 30)
	p.Detail = json.RawMessage(`{"service_ms": 12.5}`)
	q := point("features.answer", "trades", contract.OK, noon(), 40)
	q.Detail = json.RawMessage(`{"service_ms": "not said"}`)
	take(t, s, "backend", p, q)
	found := must[contract.Totals](t)(r.Totals(context.Background(), contract.AskTotals{
		Which: contract.Which{Since: noon(), Until: until(noon().Add(time.Hour))}, Of: "service_ms"}))
	if of := found.Totals[0]; of.OK != 2 || *of.P95 != 12.5 || *of.Longest != 12.5 {
		t.Errorf("%s", text(of))
	}
}

// many is more than may be read for a longer window than a day: 1 to 6,000 ms on each of two days.
func many() []contract.Point {
	var out []contract.Point
	for i := range 12_000 {
		p := point("job.run", "live-stats", contract.OK, noon().Add(-time.Duration(i%2)*24*time.Hour).Add(time.Duration(i/2)*time.Second/2), float64(i/2+1))
		p.Detail = json.RawMessage(`{"parts": {"a": 1}}`)
		if i == 1 { // on the earlier day
			p.Outcome, p.Why = contract.Failed, "a timeout"
		}
		out = append(out, p)
	}
	return out
}

func TestMorePointsThanMayBeRead(t *testing.T) {
	r, s, _ := ready(t)
	take(t, s, "clock", many()...)
	week := contract.Which{Metrics: []string{"job.run"}, Since: noon().Add(-6 * 24 * time.Hour), Until: until(time.Now().Add(time.Second))}
	ask := func(ask contract.AskTotals) contract.Totals {
		t.Helper()
		ask.Which.Metrics, ask.Which.Since, ask.Which.Until = week.Metrics, week.Since, week.Until
		return must[contract.Totals](t)(r.Totals(context.Background(), ask))
	}

	found := ask(contract.AskTotals{By: apartBy("subject"), Slice: 6 * 3600, Maps: []string{"parts"}, Different: "user"})
	if found.Read != contract.FromDays || found.Slice != oneDay || !found.Since.Equal(midnight(week.Since)) || len(found.Totals) != 2 {
		t.Fatalf("the daily totals: %s", text(found))
	}
	of := found.Totals[1]
	if !of.At.Equal(midnight(noon())) || of.OK != 6000 || of.LastDay != dayOf(noon()) || of.Maps != nil || of.First != nil {
		t.Errorf("a day: %s", text(of))
	}
	if *of.Mean != 3000.5 || *of.Longest != 6000 || !near(of.P50, 3000.5) || !near(of.P75, 4500) || !near(of.P95, 5700) || !near(of.P99, 5940) {
		t.Errorf("how big, within 5%%: %s", text(of))
	}

	// What the totals can't say is read from the last days, as far back as may be read
	why := ask(contract.AskTotals{By: apartBy("why")})
	if why.Read != contract.FromPoints || !why.Since.Equal(midnight(noon())) || len(why.Totals) != 1 || why.Totals[0].OK != 6000 {
		t.Errorf("the last day only: %s", text(why))
	}
	// They say on which days something failed, and nobody reads the others
	failed := ask(contract.AskTotals{Which: contract.Which{Outcomes: []contract.Outcome{contract.Failed}}, By: apartBy("why")})
	if !failed.Since.Equal(week.Since) || len(failed.Totals) != 1 || failed.Totals[0].Why != "a timeout" || failed.Totals[0].Failed != 1 {
		t.Errorf("why it failed: %s", text(failed))
	}

	// A day is read whole, however many there are
	day := must[contract.Totals](t)(r.Totals(context.Background(), contract.AskTotals{
		Which: contract.Which{Metrics: week.Metrics, Since: midnight(noon()), Until: until(midnight(noon()).Add(24 * time.Hour))}, Maps: []string{"parts"}}))
	if day.Read != contract.FromPoints || day.Totals[0].OK != 6000 || day.Totals[0].Maps["parts"].Sums["a"] != 6000 {
		t.Errorf("one day: %s", text(day))
	}

	newest := must[contract.PointsKept](t)(r.Points(context.Background(), contract.AskPoints{Which: week, Limit: 3}))
	if len(newest.Points) != 3 || *newest.Points[0].Value != 6000 || !newest.Since.Equal(week.Since) {
		t.Errorf("the newest: %s", text(newest))
	}
	slowest := must[contract.PointsKept](t)(r.Points(context.Background(), contract.AskPoints{Which: week, Order: contract.Slowest, Limit: 2}))
	if len(slowest.Points) != 2 || *slowest.Points[1].Value != 5999 || !slowest.Since.Equal(midnight(noon())) {
		t.Errorf("the slowest of what may be read: %s", text(slowest))
	}
}

// A cold disk can make five seconds of a few points. The daily totals are still there then, for a window that is told in days.
func TestPointsThatTakeTooLong(t *testing.T) {
	r, s, owner := ready(t)
	ctx := context.Background()
	take(t, s, "clock", point("job.run", "live-stats", contract.OK, noon(), 5), point("job.run", "live-stats", contract.Failed, noon(), 7))
	if _, err := r.pool.Exec(ctx, `SET statement_timeout = 300`); err != nil {
		t.Fatal(err)
	}
	busy := must[pgx.Tx](t)(owner.Begin(ctx))
	defer func() { _ = busy.Rollback(ctx) }()
	if _, err := busy.Exec(ctx, `LOCK TABLE ops.metric_points IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	ask := func(since time.Time, ask contract.AskTotals) (contract.Totals, error) {
		ask.Which.Metrics, ask.Which.Since, ask.Which.Until = []string{"job.run"}, since, until(midnight(noon()).Add(24*time.Hour))
		return r.Totals(ctx, ask)
	}

	week := noon().Add(-6 * 24 * time.Hour)
	found, err := ask(week, contract.AskTotals{By: apartBy("subject"), Slice: 3600, Maps: []string{"parts"}})
	if err != nil || found.Read != contract.FromDays || !found.Since.Equal(midnight(week)) || found.Slice != oneDay ||
		len(found.Totals) != 1 || found.Totals[0].OK != 1 || found.Totals[0].Failed != 1 || *found.Totals[0].Longest != 7 {
		t.Errorf("the daily totals instead: %s, %v", text(found), err)
	}
	if found, err := ask(week, contract.AskTotals{By: apartBy("why")}); !errors.Is(err, ErrTooSlow) {
		t.Errorf("the totals don't know why: %s, %v", text(found), err)
	}
	if found, err := ask(noon().Add(-time.Hour), contract.AskTotals{}); !errors.Is(err, ErrTooSlow) {
		t.Errorf("whole days for a question about hours: %s, %v", text(found), err)
	}
}

// How the disk is read is for one question: the newest points come out of the index, whatever was asked before.
func TestReadingInBlocksIsForOneQuestion(t *testing.T) {
	r, s, _ := ready(t)
	ctx := context.Background()
	take(t, s, "backend", requests()...)
	now := func(q interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	}) string {
		var by string
		if err := q.QueryRow(ctx, `SELECT current_setting('enable_indexscan')`).Scan(&by); err != nil {
			t.Fatal(err)
		}
		return by
	}
	before := now(r.pool)
	err := r.snapshot(ctx, func(tx pgx.Tx) error {
		err := readInBlocks(ctx, tx)
		if set := now(tx); set != "off" {
			t.Errorf("set to %s", set)
		}
		return err
	})
	if err != nil || now(r.pool) != before {
		t.Errorf("it stayed: %s, %v", now(r.pool), err)
	}
}

// A few among many are looked for in another way than the newest of all.
func TestTheNewestOfAFewAmongMany(t *testing.T) {
	r, s, _ := ready(t)
	var all []contract.Point
	for i := range 60 {
		for _, subject := range []string{"GET /v1/a", "GET /v1/b"} {
			p := point("api.request", subject, contract.OK, noon().Add(time.Duration(i)*time.Minute), float64(i))
			if subject == "GET /v1/a" && i%20 == 10 || subject == "GET /v1/b" && i == 45 {
				p.Outcome, p.Labels = contract.Failed, map[string]string{"status": "502"}
			}
			all = append(all, p)
		}
	}
	take(t, s, "backend", all...)
	which := contract.Which{Metrics: []string{"api.request"}, Since: noon().Add(-48 * time.Hour), Until: until(noon().Add(2 * time.Hour))}
	ask := func(also contract.Which, limit int) (got []string) {
		t.Helper()
		of := which
		of.Outcomes, of.Labels = also.Outcomes, also.Labels
		for _, p := range must[contract.PointsKept](t)(r.Points(context.Background(), contract.AskPoints{Which: of, Limit: limit})).Points {
			got = append(got, fmt.Sprintf("%s %v %s", p.Subject[8:], *p.Value, p.Outcome))
		}
		return got
	}
	for name, also := range map[string]contract.Which{"by outcome": {Outcomes: []contract.Outcome{contract.Failed}}, "by label": {Labels: map[string]string{"status": "502"}}} {
		if got := ask(also, 3); !slices.Equal(got, []string{"a 50 failed", "b 45 failed", "a 30 failed"}) {
			t.Errorf("%s: %v", name, got)
		}
	}
	if got := ask(contract.Which{Outcomes: []contract.Outcome{contract.OK}}, 2); len(got) != 2 || got[0][2:] != "59 ok" || got[1][2:] != "59 ok" {
		t.Errorf("the usual ones: %v", got)
	}
}

func TestPointsThatAreGone(t *testing.T) {
	r, s, owner := ready(t)
	take(t, s, "backend", point("espn.move", "add", contract.Failed, noon(), 5))
	long := noon().Add(-60 * 24 * time.Hour)
	if _, err := owner.Exec(context.Background(), `
		INSERT INTO ops.metric_days (day, service, metric, subject, points, ok, refused, failed, "values", total, longest, buckets)
		VALUES ($1::text::date, 'backend', 'espn.move', 'add', 3, 3, 0, 0, 3, 30, 10, '{"b26": 3}')`, dayOf(long)); err != nil {
		t.Fatal(err)
	}
	which := contract.Which{Metrics: []string{"espn.move"}, Since: midnight(long), Until: until(noon().Add(time.Hour))}
	found := must[contract.Totals](t)(r.Totals(context.Background(), contract.AskTotals{Which: which}))
	if found.Read != contract.FromDays || found.Totals[0].OK != 3 || found.Totals[0].Failed != 1 || !found.Since.Equal(which.Since) {
		t.Errorf("all of it: %s", text(found))
	}
	// The totals of a day are of all of it
	which.Until = until(midnight(long).Add(9 * time.Hour))
	if day := must[contract.Totals](t)(r.Totals(context.Background(), contract.AskTotals{Which: which})); day.Totals[0].OK != 3 || !day.Until.Equal(midnight(long).Add(24*time.Hour)) {
		t.Errorf("a part of a day: %s", text(day))
	}
	if gone := must[contract.PointsKept](t)(r.Points(context.Background(), contract.AskPoints{Which: which, Limit: 5})); len(gone.Points) != 0 || gone.Since.After(gone.Until) {
		t.Errorf("points that are all gone: %s", text(gone))
	}
	which.Until = until(noon().Add(time.Hour))
	// The day's totals also know how many went which way, and on which day last, but not how big those were
	ways := must[contract.Totals](t)(r.Totals(context.Background(), contract.AskTotals{Which: which, By: apartBy("subject", "outcome")}))
	if ways.Read != contract.FromDays || len(ways.Totals) != 2 {
		t.Fatalf("each way it went: %s", text(ways))
	}
	if ok := ways.Totals[0]; ok.Outcome != contract.OK || ok.Subject != "add" || ok.OK != 3 || ok.Failed != 0 || ok.LastDay != dayOf(long) || ok.P50 != nil || ok.Longest != nil {
		t.Errorf("when it went well: %s", text(ok))
	}
	if failed := ways.Totals[1]; failed.Outcome != contract.Failed || failed.Failed != 1 || failed.OK != 0 || failed.LastDay != dayOf(noon()) {
		t.Errorf("when it failed: %s", text(failed))
	}
	which.Outcomes = []contract.Outcome{contract.Refused, contract.Failed}
	if wrong := must[contract.Totals](t)(r.Totals(context.Background(), contract.AskTotals{Which: which})); len(wrong.Totals) != 1 || wrong.Totals[0].OK != 0 || wrong.Totals[0].Failed != 1 {
		t.Errorf("only what went wrong: %s", text(wrong))
	}
	// Why it went wrong is only in the points
	left := must[contract.Totals](t)(r.Totals(context.Background(), contract.AskTotals{Which: which, By: apartBy("why")}))
	if left.Read != contract.FromPoints || len(left.Totals) != 1 || !left.Since.After(which.Since) {
		t.Errorf("what is left of the points: %s", text(left))
	}
}

// Whole days are answered from the daily totals at once, where there is more than a little to read and they know all that is asked.
func TestWholeDays(t *testing.T) {
	r, s, _ := ready(t)
	var requests []contract.Point
	for i := range few + 100 {
		requests = append(requests, point("api.request", "GET /v1/teams", contract.OK, noon().Add(time.Duration(i)*time.Second), float64(i+1)))
	}
	take(t, s, "backend", append(requests, point("page.view", "home", contract.OK, noon(), 1))...)
	since, end := midnight(noon()).Add(-6*24*time.Hour), midnight(noon()).Add(24*time.Hour)
	for name, of := range map[string]struct {
		read   contract.Read
		change func(*contract.AskTotals)
	}{
		"whole days":                        {contract.FromDays, func(*contract.AskTotals) {}},
		"up to now":                         {contract.FromDays, func(ask *contract.AskTotals) { ask.Until = nil }},
		"in slices of days":                 {contract.FromDays, func(ask *contract.AskTotals) { ask.Slice = 2 * oneDay }},
		"a few points":                      {contract.FromPoints, func(ask *contract.AskTotals) { ask.Metrics = []string{"page.view"} }},
		"from some hour on":                 {contract.FromPoints, func(ask *contract.AskTotals) { ask.Since = since.Add(time.Hour) }},
		"until some hour":                   {contract.FromPoints, func(ask *contract.AskTotals) { ask.Until = until(end.Add(-11 * time.Hour)) }},
		"in slices of hours":                {contract.FromPoints, func(ask *contract.AskTotals) { ask.Slice = 6 * 3600 }},
		"one day":                           {contract.FromPoints, func(ask *contract.AskTotals) { ask.Since = midnight(noon()) }},
		"what only the points know":         {contract.FromPoints, func(ask *contract.AskTotals) { ask.Different = "user" }},
		"and what else":                     {contract.FromPoints, func(ask *contract.AskTotals) { ask.Maps = []string{"parts"} }},
		"how big those were that went well": {contract.FromPoints, func(ask *contract.AskTotals) { ask.Outcomes = []contract.Outcome{contract.OK} }},
	} {
		ask := contract.AskTotals{Which: contract.Which{Metrics: []string{"api.request"}, Since: since, Until: &end}, By: apartBy("subject")}
		of.change(&ask)
		found := must[contract.Totals](t)(r.Totals(context.Background(), ask))
		if found.Read != of.read || len(found.Totals) != 1 || found.Totals[0].Longest == nil || !found.Since.Equal(ask.Since) {
			t.Errorf("%s: %s", name, text(found))
		}
	}
}

// The newest of each subject is looked for on its own last day, however long ago that is and however many points the others have.
func TestTheNewestOfEach(t *testing.T) {
	r, s, _ := ready(t)
	day := 24 * time.Hour
	points := many()
	old := point("job.run", "playoffs", contract.OK, noon().Add(-5*day), 1)
	bad := point("job.run", "schedule", contract.Failed, noon().Add(-3*day), 2)
	bad.Labels = map[string]string{"status": "502"}
	later := point("job.run", "schedule", contract.OK, noon().Add(-2*day), 3)
	latest := point("job.run", "schedule", contract.OK, noon().Add(time.Minute), 4)
	take(t, s, "clock", append(points, old, bad, later, latest)...)
	ask := func(limit int, order contract.Order, narrower func(*contract.Which)) (got []string) {
		t.Helper()
		which := contract.Which{Metrics: []string{"job.run"}, Since: noon().Add(-20 * day), Until: until(noon().Add(2 * time.Hour))}
		if narrower != nil {
			narrower(&which)
		}
		found := must[contract.PointsKept](t)(r.Points(context.Background(), contract.AskPoints{Which: which, Each: true, Order: order, Limit: limit}))
		if !found.Since.Equal(which.Since) {
			t.Errorf("only back to %s", found.Since)
		}
		for _, p := range found.Points {
			got = append(got, fmt.Sprintf("%s %v", p.Subject, *p.Value))
		}
		return got
	}
	for name, of := range map[string]struct {
		got  []string
		want string
	}{
		"of each":              {ask(10, contract.Newest, nil), "[live-stats 6000 schedule 4 playoffs 1]"},
		"the two newest":       {ask(2, contract.Newest, nil), "[live-stats 6000 schedule 4]"},
		"the largest first":    {ask(10, contract.Slowest, nil), "[live-stats 6000 schedule 4 playoffs 1]"},
		"up to the day before": {ask(10, contract.Newest, func(w *contract.Which) { w.Subject, w.Until = "schedule", until(noon()) }), "[schedule 3]"},
		"by a label":           {ask(10, contract.Newest, func(w *contract.Which) { w.Labels = map[string]string{"status": "502"} }), "[schedule 2]"},
		"that failed": {ask(10, contract.Newest, func(w *contract.Which) {
			w.Subject, w.Outcomes = "schedule", []contract.Outcome{contract.Failed}
		}), "[schedule 2]"},
		"of nothing": {ask(10, contract.Newest, func(w *contract.Which) { w.Subject = "nobody" }), "[]"},
	} {
		if fmt.Sprint(of.got) != of.want {
			t.Errorf("%s: %v, not %s", name, of.got, of.want)
		}
	}
}

func TestPoints(t *testing.T) {
	r, s, _ := ready(t)
	up := func(service string, outcome contract.Outcome, ago time.Duration) contract.Point {
		return point("service.up", service, outcome, noon().Add(-ago), 12)
	}
	failed := up("sqlmate", contract.Failed, time.Minute)
	failed.Why, failed.Labels, failed.Detail = "a timeout", map[string]string{"run": "a:b"}, json.RawMessage(`{"tries": 3}`)
	take(t, s, "watcher", up("backend", contract.OK, time.Minute), up("backend", contract.Failed, 5*time.Minute), up("sqlmate", contract.OK, 5*time.Minute), failed)
	which := contract.Which{Services: []string{"watcher"}, Since: noon().Add(-time.Hour), Until: until(noon())}
	ask := func(ask contract.AskPoints, narrower func(*contract.Which)) []contract.Kept {
		t.Helper()
		ask.Which = which
		if narrower != nil {
			narrower(&ask.Which)
		}
		return must[contract.PointsKept](t)(r.Points(context.Background(), ask)).Points
	}
	each := ask(contract.AskPoints{Each: true, Limit: 100}, nil)
	if len(each) != 2 || each[0].Outcome == each[1].Outcome {
		t.Errorf("the newest of each: %s", text(each))
	}
	one := ask(contract.AskPoints{Limit: 100}, func(w *contract.Which) { w.Labels = map[string]string{"run": "a:b"} })
	if len(one) != 1 || one[0].ID != failed.ID || one[0].Why != "a timeout" || string(one[0].Detail) != `{"tries": 3}` || one[0].Service != "watcher" || one[0].StandsFor != 1 {
		t.Errorf("by a label: %s", text(one))
	}
	if two := ask(contract.AskPoints{Limit: 100}, func(w *contract.Which) {
		w.Outcomes, w.Until = []contract.Outcome{contract.OK}, until(noon().Add(-2*time.Minute))
	}); len(two) != 1 || two[0].Subject != "sqlmate" {
		t.Errorf("up to a time, of those that went well: %s", text(two))
	}
	if none := ask(contract.AskPoints{Limit: 100}, func(w *contract.Which) { w.Subject = "moxie" }); none == nil || len(none) != 0 {
		t.Errorf("none is an empty list: %s", text(none))
	}
	slow := up("backend", contract.OK, 10*time.Minute)
	*slow.Value = 900
	take(t, s, "watcher", slow)
	if each := ask(contract.AskPoints{Each: true, Order: contract.Slowest, Limit: 100}, nil); len(each) != 2 || *each[0].Value != 12 || *each[1].Value != 12 {
		t.Errorf("the newest of each, the slowest first: %s", text(each))
	}
}

// Days that seem to hold enough may not: a day's total counts what its points stand for.
func TestAShareOfThePoints(t *testing.T) {
	r, s, _ := ready(t)
	p := point("db.query", "", contract.OK, noon(), 1)
	p.StandsFor = 100
	before := point("db.query", "", contract.OK, noon().Add(-24*time.Hour), 2)
	take(t, s, "backend", p, before)
	which := contract.Which{Since: noon().Add(-48 * time.Hour), Until: until(noon().Add(time.Hour))}
	found := must[contract.PointsKept](t)(r.Points(context.Background(), contract.AskPoints{Which: which, Limit: 50}))
	if len(found.Points) != 2 || !found.Since.Equal(which.Since) {
		t.Errorf("%s", text(found))
	}
	totals := must[contract.Totals](t)(r.Totals(context.Background(), contract.AskTotals{Which: which}))
	if totals.Totals[0].OK != 101 {
		t.Errorf("%s", text(totals))
	}
}

// A service that sends a share of its successes still sends every failure. The sizes are those of what happened, from the points as
// from the daily totals.
func TestTheSizesOfAShareOfThePoints(t *testing.T) {
	r, s, _ := ready(t)
	ctx, at := context.Background(), time.Now().UTC().Add(-time.Minute)
	if _, err := s.Declare(ctx, contract.Metrics{Service: "backend", Metrics: []contract.Metric{{Name: "db.query", About: "A query."}}}); err != nil {
		t.Fatal(err)
	}
	quick, slow := point("db.query", "", contract.OK, at, 10), point("db.query", "", contract.Failed, at, 1000)
	quick.StandsFor, quick.Detail = 99, json.RawMessage(`{"parts": {"a": 2}}`)
	take(t, s, "backend", quick, slow)
	ask := contract.AskTotals{Which: contract.Which{Since: at.Add(-time.Hour), Until: until(at.Add(time.Second))}, Maps: []string{"parts"}}
	of := must[contract.Totals](t)(r.Totals(ctx, ask)).Totals[0]
	// 99 of 10 and one of 1,000, so the 99th of the hundred is 10 and the last is 1,000
	if *of.Mean != 19.9 || *of.P50 != 10 || *of.P95 != 10 || math.Abs(*of.P99-19.9) > 1e-9 || of.Maps["parts"].Points != 99 || of.Maps["parts"].Sums["a"] != 198 {
		t.Errorf("from the points: %s", text(of))
	}
	ask.Which.Since = at.Add(-60 * 24 * time.Hour)
	if days := must[contract.Totals](t)(r.Totals(ctx, ask)); days.Read != contract.FromDays || !near(days.Totals[0].Mean, 19.9) || !near(days.Totals[0].P95, 10) || !near(days.Totals[0].P99, 19.9) {
		t.Errorf("from the days: %s", text(days))
	}
	if now := must[contract.Now](t)(r.Now(ctx)).Metrics[0]; now.OK != 99 || *now.P50 != 10 || *now.P95 != 10 || *now.Longest != 1000 {
		t.Errorf("lately: %s", text(now))
	}
}

func TestAWindowWithNoTimeInIt(t *testing.T) {
	r, _, _ := ready(t)
	for _, end := range []time.Time{noon(), noon().Add(-time.Hour)} {
		which := contract.Which{Since: noon(), Until: &end}
		if _, err := r.Totals(context.Background(), contract.AskTotals{Which: which}); !errors.Is(err, ErrNoTime) {
			t.Errorf("totals: %v", err)
		}
		if _, err := r.Points(context.Background(), contract.AskPoints{Which: which, Limit: 1}); !errors.Is(err, ErrNoTime) {
			t.Errorf("points: %v", err)
		}
	}
}

func TestNowAndTheMetrics(t *testing.T) {
	r, s, owner := ready(t)
	rule := contract.Rule{Kind: contract.InARow, Count: 2, Level: contract.Critical, Title: "Moves fail", Do: "Look."}
	say := func(service string, metrics ...contract.Metric) {
		if _, err := s.Declare(context.Background(), contract.Metrics{Service: service, Metrics: metrics}); err != nil {
			t.Fatal(err)
		}
	}
	say("backend", contract.Metric{Name: "espn.move", About: "A move.", Unit: "ms", Rules: []contract.Rule{rule}}, contract.Metric{Name: "old", About: "Gone."})
	say("backend", contract.Metric{Name: "espn.move", About: "A move.", Unit: "ms", Rules: []contract.Rule{rule}})
	say("features", contract.Metric{Name: "quiet", About: "Nothing yet."})
	now := time.Now().UTC()
	take(t, s, "backend",
		point("espn.move", "add", contract.OK, now.Add(-90*time.Minute), 10),
		point("espn.move", "add", contract.Failed, now.Add(-20*time.Minute), 30),
		point("espn.move", "add", contract.Failed, now.Add(-10*time.Minute), 20),
		point("espn.move", "add", contract.Refused, now.Add(-30*time.Hour), -1),
		point("old", "", contract.OK, now.Add(-time.Hour), 1))

	found := must[contract.Now](t)(r.Now(context.Background()))
	if text(found.Services) != `["backend","features"]` || len(found.Metrics) != 1 || len(found.Alerts) != 1 {
		t.Fatalf("%s", text(found))
	}
	m := found.Metrics[0]
	if m.Unit != "ms" || m.OK != 1 || m.Failed != 2 || m.Refused != 0 || *m.P50 != 20 || *m.Longest != 30 || m.Hours[22] != 1 || m.Hours[23] != 2 || m.FailedHours[23] != 2 {
		t.Errorf("lately: %s", text(m))
	}
	if a := found.Alerts[0]; a.Kind != contract.InARow || a.Do != "Look." || a.Failures != 2 || a.ClosedAt != nil || a.Level != contract.Critical {
		t.Errorf("what is wrong: %s", text(a))
	}

	take(t, s, "backend", point("espn.move", "add", contract.OK, now, 10))
	if _, err := owner.Exec(context.Background(), `UPDATE ops.metric_days SET day = day - 40 WHERE metric = 'old'`); err != nil {
		t.Fatal(err)
	}
	all := must[contract.MetricsMeasured](t)(r.Metrics(context.Background(), contract.AskMetrics{Days: 7}))
	if len(all.Metrics) != 3 || all.Metrics[0].Name != "espn.move" || all.Metrics[1].Name != "quiet" || all.Metrics[2].GoneAt == nil {
		t.Fatalf("%s", text(all))
	}
	move := all.Metrics[0]
	var days int64
	for _, d := range move.Days {
		days += d.OK + d.Refused + d.Failed
	}
	if len(move.Days) != 7 || move.Days[6].Day != dayOf(now) || days != 5 || move.OK != 2 || move.Refused != 1 || move.Failed != 2 || !near(move.P95, 28.5) || *move.Longest != 30 {
		t.Errorf("over a week: %s", text(move))
	}
	if len(move.Rules) != 1 || move.Rules[0].Title != "Moves fail" || move.LastDay != dayOf(now) {
		t.Errorf("as it is declared: %s", text(move))
	}
	if old := all.Metrics[2]; old.OK != 0 || old.LastDay != dayOf(now.Add(-time.Hour-40*24*time.Hour)) {
		t.Errorf("one that went quiet: %s", text(old))
	}
	if all.Closed != 1 || len(all.Alerts) != 1 || all.Alerts[0].ClosedBy != "well" {
		t.Errorf("what was wrong: %s", text(all.Alerts))
	}
	one := must[contract.MetricsMeasured](t)(r.Metrics(context.Background(), contract.AskMetrics{Days: 1, Services: []string{"features"}, Metrics: []string{"quiet"}}))
	if len(one.Metrics) != 1 || len(one.Metrics[0].Days) != 1 || one.Closed != 0 {
		t.Errorf("one of them: %s", text(one))
	}
}

func TestAReadCanOnlyReadAndIsStopped(t *testing.T) {
	r, _, _ := ready(t)
	ctx := context.Background()
	if _, err := r.pool.Exec(ctx, `UPDATE ops.metrics SET about = ''`); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Errorf("it wrote: %v", err)
	}
	var most string
	if err := r.pool.QueryRow(ctx, `SHOW statement_timeout`).Scan(&most); err != nil || most != "5s" {
		t.Errorf("stopped after %s, %v", most, err)
	}
	if _, err := r.pool.Exec(ctx, `SET statement_timeout = 50`); err != nil {
		t.Fatal(err)
	}
	_, err := r.Now(ctx) // in time
	if err != nil {
		t.Error(err)
	}
	if err := r.snapshot(ctx, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, `SELECT pg_sleep(1)`); return err }); !errors.Is(err, ErrTooSlow) {
		t.Errorf("not stopped: %v", err)
	}
}
