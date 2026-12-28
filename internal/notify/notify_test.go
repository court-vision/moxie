package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/store"
)

var opened = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

func alert(id int64) store.Alert {
	return store.Alert{ID: id, Service: "backend", Metric: "espn.move", Title: "Moves fail", Do: "Look at ESPN", Why: "no reason",
		OpenedAt: opened, LastAt: opened, Failures: 3}
}

// table is the alerts as the database has them.
type table struct {
	mu     sync.Mutex
	alerts map[int64]store.Alert
	told   []string
	broken int // how many reads fail first
}

func (f *table) Untold(context.Context) ([]store.Alert, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.broken > 0 {
		f.broken--
		return nil, errors.New("no database")
	}
	var out []store.Alert
	for _, a := range f.alerts {
		out = append(out, a)
	}
	return out, nil
}

func (f *table) Told(_ context.Context, id int64, closed bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.alerts, id)
	return nil
}

type phone struct {
	mu   sync.Mutex
	got  []Message
	at   []time.Time
	says func(try int) error
	by   func(Message) error
	tr   int
}

func (p *phone) Send(_ context.Context, m Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tr++
	p.at = append(p.at, time.Now())
	if p.says != nil {
		if err := p.says(p.tr); err != nil {
			return err
		}
	}
	if p.by != nil {
		if err := p.by(m); err != nil {
			return err
		}
	}
	p.got = append(p.got, m)
	return nil
}

func teller(f *table, p *phone, owners ...int) *Teller {
	return &Teller{Alerts: f, Sender: p, Owners: owners, Page: "https://example.com/metrics", Log: zerolog.Nop(), Waits: DefaultWaits}
}

func TestItTriesUntilItWentOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &table{alerts: map[int64]store.Alert{1: alert(1)}, broken: 1}
		p := &phone{says: func(try int) error {
			if try < 8 {
				return errors.New("502")
			}
			return nil
		}}
		start := time.Now()
		tl := teller(f, p, 11)
		tl.Wake(t.Context())
		tl.Wait()
		if len(p.got) != 1 || len(p.at) != 8 {
			t.Fatalf("sent %d in %d tries", len(p.got), len(p.at))
		}
		// one read that failed (2 s), then 5, 15, 30 s and a minute for every one after
		if took := time.Since(start); took != 2*time.Second+50*time.Second+4*time.Minute {
			t.Errorf("it took %s", took)
		}
		if m := p.got[0]; m.Key != "moxie/alert-1-open" || m.UserID != 11 || m.Tag != "moxie/alert-1" || !strings.Contains(m.Body, "What to do: Look at ESPN") {
			t.Errorf("%+v", m)
		}
	})
}

func TestARefusalIsNotAskedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &table{alerts: map[int64]store.Alert{1: alert(1)}}
		p := &phone{says: func(int) error { return errors.Join(ErrRefused, errors.New("422")) }}
		tl := teller(f, p, 11)
		tl.Wake(t.Context())
		tl.Wait()
		if len(p.at) != 1 || len(f.alerts) != 1 {
			t.Errorf("asked %d times, %d left", len(p.at), len(f.alerts))
		}
	})
}

func TestARefusalWaitsForNews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &table{alerts: map[int64]store.Alert{1: alert(1), 2: alert(2)}}
		p := &phone{}
		asked := 0
		p.by = func(m Message) error {
			if m.Key == "moxie/alert-1-open" {
				asked++
				return ErrRefused
			}
			if p.tr < 8 {
				return errors.New("502")
			}
			return nil
		}
		tl := teller(f, p, 11)
		tl.Wake(t.Context())
		tl.Wait()
		if asked != 1 || len(p.got) != 1 {
			t.Errorf("asked %d times about the one that is refused, and sent %d", asked, len(p.got))
		}
		tl.Wake(t.Context())
		tl.Wait()
		if asked != 2 {
			t.Errorf("woken again, it was asked %d times", asked)
		}
	})
}

func TestWhatComesWhileItSendsIsToldToo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &table{alerts: map[int64]store.Alert{1: alert(1)}}
		p := &phone{}
		tl := teller(f, p, 11, 12)
		p.says = func(try int) error {
			if try == 1 {
				f.mu.Lock()
				closed := alert(2)
				at := opened.Add(90 * time.Minute)
				closed.ClosedAt = &at
				f.alerts[2] = closed
				f.mu.Unlock()
				tl.Wake(context.Background())
			}
			return nil
		}
		tl.Wake(t.Context())
		tl.Wait()
		if len(p.got) != 4 { // each of the two, to both owners
			t.Fatalf("%d messages", len(p.got))
		}
		last := p.got[3]
		if last.Key != "moxie/alert-2-closed" || last.Tag != "moxie/alert-2" || last.Line != "It went well again after 90 minutes. It had failed 3 times." {
			t.Errorf("%+v", last)
		}
	})
}

func TestADeployStopsIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		f := &table{alerts: map[int64]store.Alert{1: alert(1)}}
		tl := teller(f, &phone{says: func(int) error { return errors.New("502") }}, 11)
		tl.Wake(ctx)
		time.Sleep(10 * time.Minute)
		stop()
		tl.Wait()
		if len(f.alerts) != 1 {
			t.Error("the next build has nothing to tell")
		}
	})
}

func TestNobodyToSendWith(t *testing.T) {
	tl := &Teller{Alerts: &table{broken: 1}, Owners: []int{11}, Log: zerolog.Nop(), Waits: DefaultWaits}
	tl.Wake(t.Context())
	tl.Wait() // reads nothing, waits for nothing
}

func TestWhatEachKindOfRuleSays(t *testing.T) {
	closed := opened.Add(30 * time.Hour)
	for kind, c := range map[contract.RuleKind]struct{ why, line, how, over string }{
		contract.InARow: {"no reason", "no reason. Look at ESPN", "The last one said: no reason\n\nWhat to do: Look at ESPN\n\nbackend espn.move failed 14 times since Dec 25 7:00 AM ET.",
			"It went well again after 30 hours. It had failed 14 times."},
		contract.Often: {"14 of the last 50 failed", "14 of the last 50 failed. Look at ESPN",
			"What to do: Look at ESPN\n\nbackend espn.move, since Dec 25 7:00 AM ET: 14 of the last 50 failed.",
			"It fails less often again, after 30 hours. It had failed 14 times."},
		contract.Over: {"14 of the last 50 were over 5000 ms", "14 of the last 50 were over 5000 ms. Look at ESPN",
			"What to do: Look at ESPN\n\nbackend espn.move, since Dec 25 7:00 AM ET: 14 of the last 50 were over 5000 ms.",
			"It is back under its limit after 30 hours. It had been over it 14 times."},
		contract.Silent: {"nothing for 26 hours", "nothing for 26 hours. Look at ESPN",
			"What to do: Look at ESPN\n\nbackend espn.move, since Dec 25 7:00 AM ET: nothing for 26 hours.",
			"It ran again, after 30 hours of nothing."},
	} {
		a := alert(1)
		a.Kind, a.Why, a.Failures = kind, c.why, 14
		if m := Opened(a, ""); m.Line != c.line || m.Body != "Moves fail.\n\n"+c.how {
			t.Errorf("%s opens with %q\n%s", kind, m.Line, m.Body)
		}
		a.ClosedAt = &closed
		if m := Closed(a, ""); m.Line != c.over {
			t.Errorf("%s closes with %q", kind, m.Line)
		}
	}
}

func TestTheService(t *testing.T) {
	answer := http.StatusOK
	var got Message
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(answer)
	}))
	defer srv.Close()
	s := Service{URL: srv.URL + "/", Token: "t", Client: srv.Client()}
	if err := s.Send(t.Context(), Opened(alert(1), "")); err != nil || auth != "Bearer t" || path != "/v1/send" || got.By != "push" {
		t.Errorf("%v %q %q %+v", err, auth, path, got)
	}
	for code, refused := range map[int]bool{502: false, 503: false, 401: false, 404: true, 422: true} {
		answer = code
		if err := s.Send(t.Context(), got); err == nil || errors.Is(err, ErrRefused) != refused {
			t.Errorf("%d: %v", code, err)
		}
	}
}
