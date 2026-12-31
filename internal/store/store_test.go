package store

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/testdb"
)

func open(t *testing.T) (*Store, *pgxpool.Pool) {
	t.Helper()
	url, owner := testdb.Open(t)
	s, err := Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, owner
}

func one[T any](t *testing.T, db *pgxpool.Pool, sql string, args ...any) T {
	t.Helper()
	var v T
	if err := db.QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return v
}

// now is a time of day that a minute or two before is still the same day.
func now() time.Time { return time.Now().UTC().Truncate(time.Second) }

func point(metric, subject string, outcome contract.Outcome, at time.Time) contract.Point {
	return contract.Point{ID: uuid.New(), At: at, Metric: metric, Subject: subject, Outcome: outcome}
}

func (s *Store) mustTake(t *testing.T, points ...contract.Point) Took {
	t.Helper()
	took, err := s.Take(context.Background(), contract.Points{Service: "backend", Points: points})
	if err != nil {
		t.Fatal(err)
	}
	return took
}

func (s *Store) mustSay(t *testing.T, metrics ...contract.Metric) map[string]float64 {
	t.Helper()
	shares, err := s.Declare(context.Background(), contract.Metrics{Service: "backend", Metrics: metrics})
	if err != nil {
		t.Fatal(err)
	}
	return shares
}

func inARow(level contract.Level, count int, across string) contract.Rule {
	return contract.Rule{Kind: contract.InARow, Count: count, Across: across, Level: level, Title: "Moves fail", Do: "Look."}
}

func TestABatchSentTwiceIsKeptOnce(t *testing.T) {
	s, db := open(t)
	value := 120.0
	p := point("api.request", "GET /v1/teams", contract.OK, now())
	p.Value, p.StandsFor, p.Labels, p.Detail = &value, 10, map[string]string{"team": "25"}, json.RawMessage(`{"db": 12}`)
	q := point("api.request", "GET /v1/teams", contract.Failed, now())
	q.Why = "a timeout"

	if took := s.mustTake(t, p, q); took.Saved != 2 || took.Known != 0 {
		t.Errorf("first: %+v", took)
	}
	r := point("api.request", "GET /v1/teams", contract.Refused, now())
	if took := s.mustTake(t, p, q, r, r); took.Saved != 1 || took.Known != 3 {
		t.Errorf("again, with one more that is in it twice: %+v", took)
	}
	if n := one[int](t, db, `SELECT count(*) FROM ops.metric_points`); n != 3 {
		t.Errorf("%d points", n)
	}
	total := one[string](t, db, `SELECT concat_ws(' ', points, ok, refused, failed, "values", total, longest, buckets) FROM ops.metric_days`)
	if total != `12 10 1 1 10 1200 120 {"b55": 10}` {
		t.Errorf("the day's total is %s", total)
	}
	kept := one[string](t, db, `SELECT concat_ws(' ', labels->>'team', detail->>'db', stands_for) FROM ops.metric_points WHERE value IS NOT NULL`)
	if kept != "25 12 10" {
		t.Errorf("kept %s", kept)
	}
}

func TestAValueThatIsPastAnything(t *testing.T) {
	s, db := open(t)
	p, q := point("m", "", contract.OK, now()), point("m", "", contract.OK, now())
	p.Value, q.Value = ptr(math.MaxFloat64), ptr(math.MaxFloat64)
	s.mustTake(t, p, q)
	if total := one[string](t, db, `SELECT concat_ws(' ', total, longest) FROM ops.metric_days`); total != "2e+100 1e+100" {
		t.Errorf("the day's total is %s", total)
	}
	size, any := Percentile(map[string]int64{Bucket(mostValue): 2}, 0.5)
	if !any || math.IsInf(size, 0) || math.IsNaN(size) {
		t.Errorf("%v", size)
	}
}

func TestADayOfItsOwn(t *testing.T) {
	s, db := open(t)
	today := now()
	took := s.mustTake(t,
		point("m", "", contract.OK, today),
		point("m", "", contract.OK, today.Add(-24*time.Hour)),
		point("m", "", contract.OK, today.Add(-6*24*time.Hour)),
		point("m", "", contract.OK, today.Add(-8*24*time.Hour)), // too old
		point("m", "", contract.OK, today.Add(time.Hour)))       // not yet
	if took.Saved != 3 || took.LeftOut != 2 {
		t.Errorf("%+v", took)
	}
	if n := one[int](t, db, `SELECT count(*) FROM ops.metric_days`); n != 3 {
		t.Errorf("%d days", n)
	}
	if n := one[int](t, db, `SELECT count(DISTINCT tableoid) FROM ops.metric_points`); n != 3 {
		t.Errorf("%d tables", n)
	}
}

func TestWhatCountsOnceADayHasTheSameIDTheNextDay(t *testing.T) {
	s, db := open(t)
	value := 1.0
	today := point("person.seen", "", contract.OK, now())
	today.Value = &value
	before := today
	before.At = today.At.Add(-24 * time.Hour)
	if took := s.mustTake(t, before); took.Saved != 1 {
		t.Errorf("the day before: %+v", took)
	}
	if took := s.mustTake(t, before, today); took.Saved != 1 || took.Known != 1 {
		t.Errorf("that one again, and today's: %+v", took)
	}
	later, much := today, today
	later.ID = uuid.New()
	much.ID, much.At = later.ID, before.At
	if took := s.mustTake(t, later, much); took.Saved != 2 {
		t.Errorf("two days at once: %+v", took)
	}
	if days := one[string](t, db, `SELECT string_agg(points::text, ' ') FROM ops.metric_days`); days != "2 2" {
		t.Errorf("the days have %s points", days)
	}
}

func TestWhatPostgresCantKeepIsKeptWithoutIt(t *testing.T) {
	s, db := open(t)
	bad := point("m", "a\x00b", contract.Failed, now())
	bad.Why = strings.Repeat("é", 900)
	bad.Detail = json.RawMessage(`{"a": "x\u0000y", "b": "\ud800", "in": [{"c\u0000": "\u0000"}], "id": 9007199254740993, "text": "\\u0000"}`)
	bad.Labels = map[string]string{"team": strings.Repeat("9", 500)}
	long := point("m", "long", contract.OK, now())
	long.Detail = json.RawMessage(`"` + strings.Repeat("x", 20_000) + `"`)
	if took := s.mustTake(t, bad, long, point("m", "fine", contract.OK, now())); took.Saved != 3 {
		t.Errorf("%+v", took)
	}
	if n := one[int](t, db, `SELECT length(why) FROM ops.metric_points WHERE subject = 'ab'`); n != 500 {
		t.Errorf("the reason has %d characters", n)
	}
	kept := one[string](t, db, `SELECT concat_ws(' ', detail->>'a', detail->>'b', detail->'in'->0->>E'c\uFFFD', detail->>'id', detail->>'text')
		FROM ops.metric_points WHERE subject = 'ab'`)
	if kept != "x\uFFFDy \uFFFD \uFFFD 9007199254740993 \\u0000" {
		t.Errorf("the detail is %q", kept)
	}
	if d := one[string](t, db, `SELECT detail->>'left_out' FROM ops.metric_points WHERE subject = 'long'`); d != "20002 bytes" {
		t.Errorf("the long detail is %q", d)
	}
}

func TestARuleGoesAcrossTheSubjects(t *testing.T) {
	s, _ := open(t)
	s.mustSay(t, contract.Metric{Name: "features.answer", About: "a question", Subject: "question",
		Rules: []contract.Rule{inARow(contract.Critical, 2, "question")}})
	at := now().Add(-10 * time.Minute)
	fail := func(question string) contract.Point {
		at = at.Add(time.Second)
		return point("features.answer", question, contract.Failed, at)
	}
	if s.mustTake(t, fail("day_plan"), fail("day_plan"), fail("day_plan")).Changed {
		t.Error("one question's failures opened it")
	}
	if !s.mustTake(t, fail("trades_find")).Changed {
		t.Error("a second question's failure didn't open it")
	}
}

func TestAnAlertOpensOnceAndCloses(t *testing.T) {
	s, db := open(t)
	ctx := context.Background()
	s.mustSay(t, contract.Metric{Name: "espn.move", About: "a move", Rules: []contract.Rule{inARow(contract.Critical, 2, "team")}})
	at := now().Add(-10 * time.Minute)
	fail := func(team, why string) contract.Point {
		at = at.Add(time.Second)
		p := point("espn.move", "pickup", contract.Failed, at)
		p.Labels, p.Why = map[string]string{"team": team}, why
		return p
	}
	if s.mustTake(t, fail("25", "no"), fail("25", "no"), fail("25", "no")).Changed {
		t.Error("one team's failures opened it")
	}
	refused := fail("24", "roster is full")
	refused.Outcome = contract.Refused
	if s.mustTake(t, refused).Changed {
		t.Error("an ordinary no opened it")
	}
	second := fail("24", "ESPN gave no reason")
	second.Subject = "lineup" // across teams, whatever the subject
	if !s.mustTake(t, second).Changed {
		t.Fatal("a second team's failure didn't open it")
	}
	if s.mustTake(t, fail("23", "again"), fail("25", "again")).Changed {
		t.Error("more of the same is news")
	}
	untold, err := s.Untold(ctx)
	if err != nil || len(untold) != 1 {
		t.Fatalf("%v %+v", err, untold)
	}
	if a := untold[0]; a.Failures != 6 || a.Why != "again" || a.ClosedAt != nil || a.Do != "Look." {
		t.Errorf("%+v", a)
	}
	if err := s.Told(ctx, untold[0].ID, false); err != nil {
		t.Fatal(err)
	}

	// Another build of us, after a deploy
	s2, err := Open(ctx, os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.mustTake(t, fail("25", "still")).Changed {
		t.Error("a deploy made it news again")
	}
	if untold, _ = s2.Untold(ctx); len(untold) != 0 {
		t.Errorf("a deploy tells it again: %+v", untold)
	}

	// A failure from an hour before, which comes late, isn't part of it
	before := one[int](t, db, `SELECT failures FROM ops.alerts`)
	s.mustTake(t, point("espn.move", "pickup", contract.Failed, at.Add(-time.Hour)))
	if after := one[int](t, db, `SELECT failures FROM ops.alerts`); after != before {
		t.Errorf("%d failures became %d", before, after)
	}

	// A success that happened before the last failure, and comes late, doesn't close it
	late := point("espn.move", "pickup", contract.OK, at.Add(-500*time.Millisecond))
	if s.mustTake(t, late).Changed {
		t.Error("an older success closed it")
	}
	at = at.Add(time.Second)
	if !s.mustTake(t, point("espn.move", "auto", contract.OK, at)).Changed {
		t.Error("a success didn't close it")
	}
	untold, _ = s.Untold(ctx)
	if len(untold) != 1 || untold[0].ClosedAt == nil {
		t.Fatalf("nobody is told that it recovered: %+v", untold)
	}
	_ = s.Told(ctx, untold[0].ID, true)
	if untold, _ = s.Untold(ctx); len(untold) != 0 {
		t.Errorf("told twice: %+v", untold)
	}
	if n := one[int](t, db, `SELECT count(*) FROM ops.alerts`); n != 1 {
		t.Errorf("%d alerts", n)
	}
}

func TestOneThatWasOverBeforeItCouldBeTold(t *testing.T) {
	s, _ := open(t)
	s.mustSay(t, contract.Metric{Name: "m", About: "a thing", Rules: []contract.Rule{inARow(contract.Critical, 1, "")}})
	at := now()
	for subject, ago := range map[string]time.Duration{"today": time.Minute, "before": 25 * time.Hour} {
		s.mustTake(t, point("m", subject, contract.Failed, at.Add(-ago-2*time.Second)))
		s.mustTake(t, point("m", subject, contract.OK, at.Add(-ago)))
	}
	untold, err := s.Untold(context.Background())
	if err != nil || len(untold) != 1 || untold[0].Subject != "today" || untold[0].ClosedAt == nil {
		t.Errorf("%v %+v", err, untold)
	}
}

// What a row of points comes to, oldest first and all in one batch: "x" failed, "." went well, "r" was refused, and any
// other letter is a failure of that team.
func TestWhenAnAlertOpens(t *testing.T) {
	three, teams := inARow(contract.Warning, 3, ""), inARow(contract.Warning, 2, "team")
	for _, c := range []struct {
		name     string
		rule     contract.Rule
		row      string
		opens    bool
		failures int
		since    int // which point it says that it started with
	}{
		{"two are not three", three, ".xx", false, 0, 0},
		{"three are", three, ".xxx", true, 3, 1},
		{"all five of them are counted", three, ".xxxxx", true, 5, 1},
		{"one that was refused is neither", three, ".xxrx", true, 3, 1},
		{"one that went well starts it over", three, "xx.xx", false, 0, 0},
		{"it went well last", three, "xxx.", false, 0, 0},
		{"one team again and again is one", teams, "aaaa", false, 0, 0},
		{"two teams", teams, "aab", true, 3, 0},
		{"one that went well in between", teams, "a.b", false, 0, 0},
		{"the other team long before", teams, "b" + strings.Repeat("a", 400), true, 401, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, db := open(t)
			s.mustSay(t, contract.Metric{Name: "m", About: "a thing", Rules: []contract.Rule{c.rule}})
			start := now().Add(-time.Hour)
			var points []contract.Point
			for i, letter := range c.row {
				p := point("m", "", contract.Failed, start.Add(time.Duration(i)*time.Second))
				switch letter {
				case '.':
					p.Outcome = contract.OK
				case 'r':
					p.Outcome = contract.Refused
				case 'x':
				default:
					p.Labels = map[string]string{"team": string(letter)}
				}
				points = append(points, p)
			}
			if opened := s.mustTake(t, points...).Changed; opened != c.opens {
				t.Fatalf("opened: %v", opened)
			}
			if !c.opens {
				return
			}
			if n := one[int](t, db, `SELECT failures FROM ops.alerts`); n != c.failures {
				t.Errorf("%d failures", n)
			}
			if at := one[time.Time](t, db, `SELECT opened_at FROM ops.alerts`); !at.Equal(points[c.since].At) {
				t.Errorf("since %s, not %s", at, points[c.since].At)
			}
		})
	}
}

// The rules about the last ones, a batch at a time: "x" failed, "." went well at once, "s" went well and was slow, "r" was refused.
// After each batch: whether the alert is open.
func TestTheLastOnes(t *testing.T) {
	limit := 5000.0
	often := contract.Rule{Kind: contract.Often, Count: 4, Of: 10, Level: contract.Critical, Title: "Moves often fail", Do: "Look."}
	over := contract.Rule{Kind: contract.Over, Count: 4, Of: 10, Limit: &limit, Level: contract.Critical, Title: "Moves are slow", Do: "Look."}
	limited := often
	limited.Limit = &limit
	for _, c := range []struct {
		name     string
		rule     contract.Rule
		batches  []string
		open     []bool
		failures int
		why      string
	}{
		{"never two in a row", often, []string{".x.x.x", "..x"}, []bool{false, true}, 4, "4 of the last 9 failed, the newest of them with: a timeout"},
		{"spread further than it looks", often, []string{"x...x...x...x"}, []bool{false}, 0, ""},
		{"a refusal isn't one of the last", often, []string{"x.x.rrrrrrrrrrx.x"}, []bool{true}, 4, "4 of the last 7 failed, the newest of them with: a timeout"},
		{"more of them are counted", often, []string{"xxxx", "x", ".x"}, []bool{true, true, true}, 6, "6 of the last 7 failed, the newest of them with: a timeout"},
		{"over only once there are half as many", often, []string{"xxxx", ".......", "."}, []bool{true, true, false}, 4, "4 of the last 4 failed, the newest of them with: a timeout"},
		{"slow ones aren't failures", often, []string{"ssssssss"}, []bool{false}, 0, ""},
		{"not even with a limit that it has no use for", limited, []string{"ssssssss", "xxxx"}, []bool{false, true}, 4, "4 of the last 10 failed, the newest of them with: a timeout"},
		{"slow", over, []string{"s.s.s", ".s"}, []bool{false, true}, 4, "4 of the last 7 were over 5000 ms, the newest of them at 8210 ms"},
		{"failures aren't slow", over, []string{"xxxxxxxx", "sss"}, []bool{false, false}, 0, ""},
		{"quick again", over, []string{"ssss", "......", "xx", "..", "s"}, []bool{true, true, true, false, false}, 4, "4 of the last 4 were over 5000 ms, the newest of them at 8210 ms"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, db := open(t)
			s.mustSay(t, contract.Metric{Name: "m", About: "a thing", Unit: "ms", Rules: []contract.Rule{c.rule}})
			at := now().Add(-time.Hour)
			before := false
			for i, row := range c.batches {
				var points []contract.Point
				for _, letter := range row {
					at = at.Add(time.Second)
					quick, slow := 5000.0, 8210.0
					p := point("m", "a", contract.OK, at)
					p.Value = &quick
					switch letter {
					case 'x':
						p.Outcome, p.Why = contract.Failed, "a timeout"
						p.Value = &slow
					case 'r':
						p.Outcome = contract.Refused
					case 's':
						p.Value = &slow
					}
					points = append(points, p, point("m", "another subject", contract.OK, at))
				}
				took := s.mustTake(t, points...)
				open := one[bool](t, db, `SELECT EXISTS (SELECT 1 FROM ops.alerts WHERE closed_at IS NULL)`)
				if open != c.open[i] || took.Changed != (open != before) {
					t.Fatalf("after %q: open %v, changed %v", row, open, took.Changed)
				}
				before = open
			}
			if c.why == "" {
				return
			}
			if got := one[string](t, db, `SELECT concat_ws('|', failures, why, subject) FROM ops.alerts`); got != fmt.Sprintf("%d|%s|a", c.failures, c.why) {
				t.Errorf("it says %s", got)
			}
			found, err := s.Untold(t.Context())
			if err != nil || len(found) != 1 || found[0].Kind != c.rule.Kind {
				t.Errorf("%v %+v", err, found)
			}
		})
	}
}

func TestWhatIsLongAgoIsntOneOfTheLast(t *testing.T) {
	s, db := open(t)
	s.mustSay(t, contract.Metric{Name: "m", About: "a thing", Rules: []contract.Rule{
		{Kind: contract.Often, Count: 2, Of: 10, Level: contract.Warning, Title: "t", Do: "d"}}})
	at := now().Add(-lookBack - 2*time.Hour)
	s.now = func() time.Time { return at }
	s.mustTake(t, point("m", "", contract.Failed, at.Add(-lookBack+time.Minute)))
	s.now = func() time.Time { return at.Add(2 * time.Minute) }
	if s.mustTake(t, point("m", "", contract.Failed, at)).Changed {
		t.Error("one from over a week ago is counted")
	}
	if !s.mustTake(t, point("m", "", contract.Failed, at)).Changed {
		t.Error("two are not enough")
	}
	if since := one[time.Time](t, db, `SELECT opened_at FROM ops.alerts`); !since.Equal(at) {
		t.Errorf("since %s", since)
	}
	if s.mustTake(t, point("m", "", contract.Refused, at)).Changed {
		t.Error("a refusal ends it")
	}
	s.now = func() time.Time { return at.Add(lookBack + time.Hour) }
	if !s.mustTake(t, point("m", "", contract.Refused, s.now())).Changed {
		t.Error("what it is about is over a week ago, and it is still open")
	}
}

func TestEachSubjectByItselfAndAWarningThatComesBack(t *testing.T) {
	s, db := open(t)
	s.mustSay(t, contract.Metric{Name: "job.run", About: "a job", Rules: []contract.Rule{inARow(contract.Warning, 2, "")}})
	at := now().Add(-time.Hour)
	next := func(subject string, outcome contract.Outcome) contract.Point {
		at = at.Add(time.Second)
		return point("job.run", subject, outcome, at)
	}
	s.mustTake(t, next("a", contract.Failed), next("b", contract.Failed), next("a", contract.OK), next("b", contract.Failed))
	if subject := one[string](t, db, `SELECT string_agg(subject, ',') FROM ops.alerts`); subject != "b" {
		t.Errorf("opened for %s", subject)
	}
	s.mustTake(t, next("b", contract.OK), next("b", contract.Failed), next("b", contract.Failed))
	if n := one[int](t, db, `SELECT count(*) FROM ops.alerts WHERE closed_at IS NULL`); n != 1 {
		t.Errorf("a batch that ends in failures leaves %d open", n)
	}
	s.mustTake(t, next("b", contract.OK))
	s.mustTake(t, next("b", contract.Failed), next("b", contract.Failed))
	if quiet := one[string](t, db, `SELECT string_agg(quiet::text, ',' ORDER BY id) FROM ops.alerts`); quiet != "false,true" {
		t.Errorf("quiet: %s", quiet)
	}
	if untold, _ := s.Untold(context.Background()); len(untold) != 0 {
		t.Errorf("a warning is sent at once: %+v", untold)
	}
}

func TestWhatAServiceMeasures(t *testing.T) {
	s, db := open(t)
	ctx := context.Background()
	m := contract.Metric{Name: "m", About: "a thing", Rules: []contract.Rule{inARow(contract.Critical, 1, "")}}
	s.mustSay(t, m, contract.Metric{Name: "n", About: "another"})
	took := s.mustTake(t, point("m", "a", contract.Failed, now()), point("never.said", "", contract.Failed, now()))
	if len(took.Unsaid) != 1 || took.Unsaid[0] != "never.said" {
		t.Errorf("unsaid: %v", took.Unsaid)
	}
	if _, err := s.Declare(ctx, contract.Metrics{Service: "backend", Adds: true, Metrics: []contract.Metric{{Name: "never.said", About: "said late"}}}); err != nil {
		t.Fatal(err)
	}
	if n := one[int](t, db, `SELECT count(*) FROM ops.metrics WHERE gone_at IS NULL`); n != 3 {
		t.Errorf("adding one leaves %d", n)
	}
	if n := one[int](t, db, `SELECT count(*) FROM ops.alerts WHERE closed_at IS NULL`); n != 1 {
		t.Error("adding one closed another's alert")
	}
	if _, err := db.Exec(ctx, `UPDATE ops.metrics SET share = 0.25`); err != nil {
		t.Fatal(err)
	}
	m.Rules[0].Title = "Another wording"
	// Only one without a rule: a rule needs every success
	if shares := s.mustSay(t, m, contract.Metric{Name: "n", About: "another"}); len(shares) != 1 || math.Abs(shares["n"]-0.25) > 1e-6 {
		t.Errorf("saying it again changed its share: %v", shares)
	}
	if took := s.mustTake(t, point("m", "b", contract.Refused, now())); len(took.Shares) != 1 || took.Shares["n"] == 0 {
		t.Errorf("the shares that who sends hears: %v", took.Shares)
	}
	s.mustSay(t, m)
	// It is off the list, and something still sends it: it is asked for again, and judged as before
	if took := s.mustTake(t, point("n", "", contract.OK, now())); len(took.Unsaid) != 1 || len(took.Shares) != 0 {
		t.Errorf("one that is gone: %+v", took)
	}
	if gone := one[string](t, db, `SELECT string_agg(name, ',' ORDER BY name) FROM ops.metrics WHERE gone_at IS NOT NULL`); gone != "n,never.said" {
		t.Errorf("gone: %s", gone)
	}
	if n := one[int](t, db, `SELECT count(*) FROM ops.alerts WHERE closed_at IS NULL`); n != 1 {
		t.Error("a new wording closed the alert")
	}
	m.Rules = nil
	s.mustSay(t, m)
	if by := one[string](t, db, `SELECT closed_by FROM ops.alerts`); by != "rule gone" {
		t.Errorf("closed by %s", by)
	}
	if untold, _ := s.Untold(ctx); len(untold) != 0 {
		t.Errorf("that is no recovery: %+v", untold)
	}
	m.Rules = []contract.Rule{inARow(contract.Critical, 1, "")}
	s.mustSay(t, m)
	s.mustSay(t) // an older build came back for a moment, without it
	if took := s.mustTake(t, point("m", "a", contract.Failed, now())); !took.Changed || len(took.Unsaid) != 1 {
		t.Errorf("a failure of one that is off the list: %+v", took)
	}
}

func TestTheRoleCanDoNothingElse(t *testing.T) {
	s, _ := open(t)
	s.mustTake(t, point("m", "", contract.OK, now()))
	for _, sql := range []string{
		`DELETE FROM ops.metric_points`, `UPDATE ops.metric_points SET why = 'x'`, `DROP TABLE ops.alerts`,
		`CREATE TABLE ops.mine (id int)`, `DELETE FROM ops.alerts`, `SELECT ops.metric_points_day('2020-01-01')`,
	} {
		if _, err := s.pool.Exec(context.Background(), sql); err == nil {
			t.Errorf("may: %s", sql)
		}
	}
}

func TestBucket(t *testing.T) {
	for value, want := range map[float64]string{0: "0", -3: "n12", 1: "b0", 1.05: "b0", 2: "b8", 100: "b53", 0.5: "b-8"} {
		if got := Bucket(value); got != want {
			t.Errorf("%v is in %s, not %s", value, got, want)
		}
	}
}

func TestPercentileBelowZero(t *testing.T) {
	low, any := Percentile(map[string]int64{Bucket(-10): 599, Bucket(0): 1, Bucket(10): 1}, 0.5)
	if !any || math.Abs(low+10) > 0.5 {
		t.Errorf("half are at or under %v, not about -10", low)
	}
}

func TestARuleForSomeSubjects(t *testing.T) {
	s, db := open(t)
	rest, named := inARow(contract.Critical, 2, ""), inARow(contract.Warning, 1, "")
	long := strings.Repeat("x", maxLabel+1) // its points are kept under a shorter name, and the rule still has to find them
	named.Subjects = []string{"rows_agree", long}
	s.mustSay(t, contract.Metric{Name: "quality.check", About: "x", Rules: []contract.Rule{rest, named}})
	at := now().Add(-time.Minute)
	s.mustTake(t, point("quality.check", "rows_agree", contract.Failed, at), point("quality.check", "no_orphans", contract.Failed, at),
		point("quality.check", long, contract.Failed, at))
	const open = `SELECT string_agg(left(subject, 10) || ' ' || level, ', ' ORDER BY subject) FROM ops.alerts WHERE closed_at IS NULL`
	if got := one[string](t, db, open); got != "rows_agree warning, xxxxxxxxxx warning" {
		t.Errorf("open: %s", got)
	}
	named.Subjects = []string{"rows_agree", long}
	s.mustSay(t, contract.Metric{Name: "quality.check", About: "x", Rules: []contract.Rule{rest, named}})
	if got := one[string](t, db, open); got != "rows_agree warning, xxxxxxxxxx warning" {
		t.Errorf("open after a deploy that changed nothing: %s", got)
	}
	// The next build no longer has the rule by name, so what it opened is closed
	s.mustSay(t, contract.Metric{Name: "quality.check", About: "x", Rules: []contract.Rule{rest}})
	if got := one[string](t, db, `SELECT string_agg(DISTINCT closed_by, ',') FROM ops.alerts`); got != "rule gone" {
		t.Errorf("closed by %q", got)
	}
}

func subjects(alerts []Alert) string {
	var out []string
	for _, a := range alerts {
		out = append(out, a.Subject)
	}
	return strings.Join(out, " ")
}

func TestTheMorning(t *testing.T) {
	s, db := open(t)
	row := func(subject, level, opened, closed, by string, quiet, told bool) {
		t.Helper()
		if _, err := db.Exec(t.Context(), `
			INSERT INTO ops.alerts (key, service, metric, subject, level, title, what_to_do, opened_at, last_at, failures, closed_at,
			                        closed_by, quiet, told_open_at)
			VALUES ($1, 'data-platform', 'm', $1, $2, 't', 'd', now() - $3::interval, now(), 1, now() - nullif($4, '')::interval,
			        nullif($5, ''), $6, CASE WHEN $7 THEN now() END)`, subject, level, opened, closed, by, quiet, told); err != nil {
			t.Fatal(err)
		}
	}
	row("open", "warning", "3 hours", "", "", false, false)
	row("over", "warning", "3 hours", "2 hours", "well", false, false)
	row("old-news", "warning", "5 days", "4 days", "well", false, false)
	row("rule-gone", "warning", "3 hours", "2 hours", "rule gone", false, false)
	row("told", "warning", "3 days", "", "", false, true)
	row("flicker", "warning", "3 hours", "2 hours", "well", true, false)
	row("back", "warning", "3 hours", "", "", true, false)
	row("back-to-stay", "warning", "25 hours", "", "", true, false)
	// It came back three hours ago, for a rule about the last ones that counts from a failure of the day before
	row("back-with-old-failures", "warning", "30 hours", "3 hours", "well", false, true)
	row("back-with-old-failures", "warning", "30 hours", "", "", true, false)
	row("critical", "critical", "3 days", "", "", false, true)
	row("critical-untold", "critical", "1 minute", "", "", false, false)
	row("critical-over", "critical", "3 days", "1 day", "well", false, true)

	m, err := s.Morning(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := subjects(m.New); got != "back-to-stay open over" {
		t.Errorf("new: %s", got)
	}
	if got := subjects(m.Back); got != "back back-with-old-failures flicker" {
		t.Errorf("back: %s", got)
	}
	if got := subjects(m.Critical); got != "critical critical-untold" {
		t.Errorf("critical: %s", got)
	}
	if err := s.ToldMorning(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if m, err = s.Morning(t.Context()); err != nil || len(m.New)+len(m.Back) != 0 || len(m.Critical) != 2 {
		t.Errorf("the next one: %+v, %v", m, err)
	}
}

func TestOldDaysGo(t *testing.T) {
	s, db := open(t)
	s.mustTake(t, point("job.run", "news", contract.OK, now()))
	today := now().Truncate(24 * time.Hour)
	for _, ago := range []int{29, 30, 31, 40} {
		if _, err := db.Exec(t.Context(), `SELECT ops.metric_points_day($1::text::date)`, dayOf(today.AddDate(0, 0, -ago))); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []int{2, 0} {
		if days, err := s.DropOldDays(t.Context()); err != nil || days != want {
			t.Errorf("dropped %d days and not %d, %v", days, want, err)
		}
	}
	if n := one[int](t, db, `SELECT count(*) FROM pg_inherits WHERE inhparent = 'ops.metric_points'::regclass
		AND inhrelid IN (to_regclass('ops.metric_points_' || to_char($1::text::date, 'YYYYMMDD')))`, dayOf(today.AddDate(0, 0, -30))); n != 1 {
		t.Error("the thirtieth day is gone too")
	}
	if n := one[int](t, db, `SELECT count(*) FROM ops.metric_points`); n != 1 {
		t.Errorf("%d points are left", n)
	}
	// Nobody can ask for more than that
	if _, err := s.pool.Exec(t.Context(), `SELECT ops.metric_points_drop(current_date - 29)`); err == nil {
		t.Error("a day of the last 30 can be dropped")
	}
}
