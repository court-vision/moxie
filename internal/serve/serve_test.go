package serve

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/notify"
	"github.com/court-vision/moxie/internal/reads"
	"github.com/court-vision/moxie/internal/store"
)

type fake struct {
	took store.Took
	err  error
	got  contract.Points
	said contract.Metrics
}

func (f *fake) Take(_ context.Context, b contract.Points) (store.Took, error) {
	f.got = b
	return f.took, f.err
}
func (f *fake) Declare(_ context.Context, m contract.Metrics) (map[string]float64, error) {
	f.said = m
	return f.took.Shares, f.err
}
func (f *fake) Ping(context.Context) error { return f.err }

type phone struct {
	mu  sync.Mutex
	got []notify.Message
	err error
	not int // the one user it doesn't reach
}

func (p *phone) Send(_ context.Context, m notify.Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.not != 0 && int(m.UserID) == p.not {
		return errors.New("502")
	}
	if p.err == nil {
		p.got = append(p.got, m)
	}
	return p.err
}

func (p *phone) keys() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var keys []string
	for _, m := range p.got {
		keys = append(keys, m.Key)
	}
	return strings.Join(keys, " ")
}

func server(f *fake, p *phone) (*Server, *int) {
	changed := new(int)
	return &Server{Store: f, Token: "secret", Log: zerolog.Nop(), Changed: func() { *changed++ },
		Outage: &Outage{Sender: p, Owners: []int{11}, Log: zerolog.Nop(), After: 45 * time.Second, Now: time.Now}}, changed
}

func ask(s *Server, path, body, token string, packed bool) *httptest.ResponseRecorder {
	b := []byte(body)
	if packed {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, _ = zw.Write(b)
		_ = zw.Close()
		b = buf.Bytes()
	}
	r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if packed {
		r.Header.Set("Content-Encoding", "gzip")
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

const batch = `{"service": "backend", "later": true, "points": [{"id": "7e3f3c1e-6f0a-4a53-9d5d-0d9f2f0b8f11",
  "at": "2026-12-25T12:00:00.5Z", "metric": "espn.move", "outcome": "failed", "detail": {"a": [1]}, "new_field": 1}]}`

func TestABatch(t *testing.T) {
	for _, packed := range []bool{false, true} {
		f := &fake{took: store.Took{Saved: 1, Changed: true, Shares: map[string]float64{"api.request": 0.1}}}
		s, changed := server(f, &phone{})
		w := ask(s, "/v1/points", batch, "secret", packed)
		if w.Code != 200 {
			t.Fatalf("packed %v: %d %s", packed, w.Code, w.Body)
		}
		var got contract.PointsTaken
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		if got.Saved != 1 || got.Pace.GatherMS != 5000 || got.Pace.Shares["api.request"] != 0.1 || *changed != 1 {
			t.Errorf("%s", w.Body)
		}
		if p := f.got.Points[0]; p.Outcome != contract.Failed || string(p.Detail) != `{"a": [1]}` {
			t.Errorf("%+v", p)
		}
	}
}

func TestWhatIsRefused(t *testing.T) {
	s, _ := server(&fake{}, &phone{})
	for name, c := range map[string]struct {
		path, body, token string
		code              int
	}{
		"no token":         {"/v1/points", batch, "", 401},
		"another token":    {"/v1/points", batch, "guess", 401},
		"no points":        {"/v1/points", `{"service": "backend", "points": []}`, "secret", 422},
		"an unknown word":  {"/v1/points", strings.Replace(batch, "failed", "broke", 1), "secret", 422},
		"a metric's name":  {"/v1/points", strings.Replace(batch, "espn.move", "ESPN move", 1), "secret", 422},
		"a metric twice":   {"/v1/metrics", `{"service": "a", "metrics": [{"name": "m", "about": "x"}, {"name": "m", "about": "x"}]}`, "secret", 422},
		"nothing to do":    {"/v1/metrics", `{"service": "a", "metrics": [{"name": "m", "about": "x", "rules": [{"kind": "in_a_row", "count": 1, "level": "critical", "title": "t", "do": ""}]}]}`, "secret", 422},
		"rules that clash": {"/v1/metrics", `{"service": "a", "metrics": [{"name": "m", "about": "x", "rules": [{"kind": "in_a_row", "count": 1, "across": "team", "level": "critical", "title": "t", "do": "d"}, {"kind": "in_a_row", "count": 1, "subjects": ["b"], "level": "critical", "title": "t", "do": "d"}]}]}`, "secret", 422},
		"an unknown job":   {"/v1/jobs/else", `{}`, "secret", 422},
		"what isn't there": {"/v1/else", `{}`, "secret", 404},
	} {
		if w := ask(s, c.path, c.body, c.token, false); w.Code != c.code {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	none, _ := server(&fake{}, &phone{})
	none.Token = ""
	if w := ask(none, "/v1/points", batch, "", false); w.Code != 401 {
		t.Errorf("without a token of its own it answers %d", w.Code)
	}
}

func TestEachKindOfRule(t *testing.T) {
	said := func(rule string) int {
		s, _ := server(&fake{}, &phone{})
		return ask(s, "/v1/metrics", `{"service": "a", "metrics": [{"name": "m", "about": "x", "rules": [{"level": "warning", "title": "t", "do": "d", `+
			rule+`}]}]}`, "secret", false).Code
	}
	for rule, code := range map[string]int{
		`"kind": "in_a_row", "count": 3`:                           200,
		`"kind": "often", "count": 10, "of": 50`:                   200,
		`"kind": "over", "count": 10, "of": 50, "limit": 0.5`:      200,
		`"kind": "silent", "count": 1, "hours": 26`:                200,
		`"kind": "often", "count": 10`:                             422,
		`"kind": "over", "count": 10, "of": 50`:                    422,
		`"kind": "silent", "count": 1`:                             422,
		`"kind": "silent", "count": 1, "hours": 400`:               422,
		`"kind": "often", "count": 10, "of": 50, "across": "team"`: 422,
		`"kind": "loud", "count": 1`:                               422,
	} {
		if got := said(rule); got != code {
			t.Errorf("%s: %d", rule, got)
		}
	}
}

func TestABombStaysPacked(t *testing.T) {
	s, _ := server(&fake{}, &phone{})
	if w := ask(s, "/v1/points", `{"service": "`+strings.Repeat("a", maxBody+1)+`"}`, "secret", true); w.Code != 413 {
		t.Errorf("%d", w.Code)
	}
}

func TestASaveThatFails(t *testing.T) {
	s, _ := server(&fake{err: errors.New("connection refused")}, &phone{})
	if w := ask(s, "/v1/points", batch, "secret", false); w.Code != 503 || strings.Contains(w.Body.String(), "refused") {
		t.Errorf("hold on to it: %d %s", w.Code, w.Body)
	}
	s, _ = server(&fake{err: &pgconn.PgError{Code: "22P05"}}, &phone{})
	if w := ask(s, "/v1/points", batch, "secret", false); w.Code != 422 {
		t.Errorf("let go of it: %d", w.Code)
	}
}

type calendar struct{ err error }

func (c calendar) Timers(context.Context) ([]contract.Timer, error) {
	return []contract.Timer{{Job: contract.Morning, DueAt: due}}, c.err
}
func (c calendar) Run(_ context.Context, job contract.Job) (contract.JobDone, error) {
	return contract.JobDone{Did: string(job) + " ran", DueAt: due}, c.err
}

var due = time.Date(2026, 12, 28, 12, 10, 0, 0, time.UTC)

func TestTheJobs(t *testing.T) {
	s, _ := server(&fake{}, &phone{})
	s.Jobs = calendar{}
	if w := ask(s, "/v1/timers", `{}`, "secret", false); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"timers":[{"job":"metrics-morning","due_at":"2026-12-28T12:10:00Z"}]}` {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := ask(s, "/v1/jobs/metrics-clean-up", `{}`, "secret", false); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"did":"metrics-clean-up ran","due_at":"2026-12-28T12:10:00Z"}` {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	s.Jobs = calendar{errors.New("postgres://secret")}
	for _, path := range []string{"/v1/jobs/metrics-morning", "/v1/timers"} {
		if w := ask(s, path, `{}`, "secret", false); w.Code != 503 || strings.Contains(w.Body.String(), "secret") {
			t.Errorf("one to ask again: %d %s", w.Code, w.Body)
		}
	}
	if w := ask(s, "/v1/jobs/metrics-morning", `{}`, "", false); w.Code != 401 {
		t.Errorf("without a token: %d", w.Code)
	}
}

func TestHealth(t *testing.T) {
	for _, c := range []struct {
		err  error
		code int
	}{{nil, 200}, {errors.New("down"), 503}} {
		s, _ := server(&fake{err: c.err}, &phone{})
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health", nil))
		if w.Code != c.code {
			t.Errorf("%v: %d", c.err, w.Code)
		}
	}
}

func TestAnOutageIsToldOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &phone{}
		o := &Outage{Sender: p, Owners: []int{11}, Log: zerolog.Nop(), After: 45 * time.Second, Now: time.Now}
		down := errors.New("connection refused")
		o.On(down)
		time.Sleep(30 * time.Second)
		o.On(down)
		synctest.Wait()
		if p.keys() != "" {
			t.Fatalf("a short one is told: %s", p.keys())
		}
		o.Over() // that was a deploy
		since := time.Now()
		o.On(down)
		time.Sleep(time.Minute)
		p.err = errors.New("502")
		o.On(down) // could not be sent
		synctest.Wait()
		p.err = nil
		for range 3 {
			time.Sleep(time.Minute)
			o.On(down)
			synctest.Wait()
		}
		open := key(since, "open")
		if p.keys() != open {
			t.Fatalf("told: %s", p.keys())
		}
		p.err = errors.New("502")
		o.Over() // could not be sent
		synctest.Wait()
		p.err = nil
		o.Over()
		synctest.Wait()
		if p.keys() != open {
			t.Fatalf("tried again at once: %s", p.keys())
		}
		time.Sleep(between)
		for range 3 {
			o.Over()
			synctest.Wait()
		}
		if want := open + " " + key(since, "closed"); p.keys() != want {
			t.Errorf("told: %s, not %s", p.keys(), want)
		}
	})
}

func TestWhoeverHeardOfAnOutageHearsThatItIsOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &phone{not: 12}
		o := &Outage{Sender: p, Owners: []int{11, 12}, Log: zerolog.Nop(), After: 0, Now: time.Now}
		since := time.Now()
		o.On(errors.New("connection refused"))
		synctest.Wait()
		p.not = 0
		o.Over()
		synctest.Wait()
		closed := key(since, "closed")
		if want := key(since, "open") + " " + closed + " " + closed; p.keys() != want {
			t.Errorf("told: %s, not %s", p.keys(), want)
		}
	})
}

// desk answers what it is told to, and keeps what it was asked.
type desk struct {
	err     error
	metrics contract.AskMetrics
	totals  contract.AskTotals
	points  contract.AskPoints
}

func (d *desk) Now(context.Context) (contract.Now, error) { return contract.Now{}, d.err }
func (d *desk) Metrics(_ context.Context, ask contract.AskMetrics) (contract.MetricsMeasured, error) {
	d.metrics = ask
	return contract.MetricsMeasured{}, d.err
}
func (d *desk) Totals(_ context.Context, ask contract.AskTotals) (contract.Totals, error) {
	d.totals = ask
	return contract.Totals{Read: contract.FromPoints}, d.err
}
func (d *desk) Points(_ context.Context, ask contract.AskPoints) (contract.PointsKept, error) {
	d.points = ask
	return contract.PointsKept{}, d.err
}

func TestWhatIsAskedOfTheReads(t *testing.T) {
	d := &desk{}
	s, _ := server(&fake{}, &phone{})
	s.Reads = d
	since, until := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)

	w := ask(s, "/v1/read/totals", `{"services": ["backend"], "metrics": ["api.request"], "subject": "GET /v1/teams/{id}", "outcomes": ["failed"],
		"labels": {"run": "a"}, "since": "2026-12-28T00:00:00Z", "until": "2026-12-29T00:00:00Z", "by": ["service", "why"],
		"by_labels": ["vital"], "slice": 3600, "of": "service_ms", "different": "user", "maps": ["parts"]}`, "secret", false)
	want := contract.AskTotals{
		Which: contract.Which{Services: []string{"backend"}, Metrics: []string{"api.request"}, Subject: "GET /v1/teams/{id}",
			Outcomes: []contract.Outcome{contract.Failed}, Labels: map[string]string{"run": "a"}, Since: since, Until: &until},
		By: []contract.Apart{contract.ByService, contract.ByWhy}, ByLabels: []string{"vital"}, Slice: 3600, Of: "service_ms", Different: "user", Maps: []string{"parts"},
	}
	if w.Code != 200 || !reflect.DeepEqual(d.totals, want) {
		t.Errorf("%d %s, asked %+v", w.Code, w.Body, d.totals)
	}
	if w := ask(s, "/v1/read/points", `{"since": "2026-12-28T00:00:00Z", "order": "slowest", "limit": 20}`, "secret", false); w.Code != 200 || d.points.Order != contract.Slowest || d.points.Until != nil {
		t.Errorf("%d %s, asked %+v", w.Code, w.Body, d.points)
	}
	if w := ask(s, "/v1/read/metrics", `{"days": 30}`, "secret", false); w.Code != 200 || d.metrics.Days != 30 {
		t.Errorf("%d %s, asked %+v", w.Code, w.Body, d.metrics)
	}
	for _, wrong := range [][2]string{
		{"totals", `{}`}, {"totals", `{"since": "2026-12-28T00:00:00Z", "by": ["user"]}`}, {"totals", `{"since": "2026-12-28T00:00:00Z", "slice": 1}`},
		{"metrics", `{"days": 4000}`}, {"points", `{"since": "2026-12-28T00:00:00Z", "limit": 100000}`},
		{"points", `{"since": "2026-12-28T00:00:00Z", "limit": 1, "outcomes": ["lost"]}`}, {"points", `{"since": "2026-12-28T00:00:00Z", "limit": 1, "order": "oldest"}`},
	} {
		if w := ask(s, "/v1/read/"+wrong[0], wrong[1], "secret", false); w.Code != 422 {
			t.Errorf("%s: %d", wrong, w.Code)
		}
	}
	for err, code := range map[error]int{nil: 200, reads.ErrTooMany: 422, reads.ErrNoTime: 422, reads.ErrTooSlow: 504, errors.New("no database"): 503} {
		d.err = err
		if w := ask(s, "/v1/read/now", ``, "secret", false); w.Code != code || strings.Contains(w.Body.String(), "no database") {
			t.Errorf("%v: %d %s", err, w.Code, w.Body)
		}
	}
	if w := ask(s, "/v1/read/now", ``, "", false); w.Code != 401 {
		t.Errorf("without the token: %d", w.Code)
	}
}
