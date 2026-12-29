package notify

import (
	"strings"
	"testing"
	"time"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/store"
)

func quality(id int64, check, why string, open time.Duration) store.Alert {
	a := store.Alert{ID: id, Service: "data-platform", Metric: "quality.check", Subject: check, Title: "A data check failed",
		Do: "Open the Quality page.", Why: why, OpenedAt: opened, LastAt: opened, Failures: 1}
	if open > 0 {
		at := opened.Add(open)
		a.ClosedAt = &at
	}
	return a
}

func TestTheMorningsEmail(t *testing.T) {
	critical := alert(1)
	often := quality(6, "POST /v1/internal/lineups/generate", "12 of the last 50 failed", 0)
	often.Kind, often.Title, often.Do, often.Failures = contract.Often, "A route often fails", "Open the Latency page.", 12
	m, any := Morning(store.Morning{
		New: []store.Alert{quality(3, "rows_agree", "a row is missing", 0), quality(4, "ran_within_24h", "it hasn't run", 0),
			quality(5, "no_orphans", "", 40*time.Minute), often},
		Back:     []store.Alert{quality(9, "flickers", "", time.Minute)},
		Critical: []store.Alert{critical},
	}, "https://example.com/metrics")
	const want = `CRITICAL, AND STILL SO

Moves fail
  - backend espn.move: no reason (failed 3 times, since Dec 25 7:00 AM ET)
  What to do: Look at ESPN


NEW, AND STILL SO

A data check failed
  - rows_agree: a row is missing (failed once, since Dec 25 7:00 AM ET)
  - ran_within_24h: it hasn't run (failed once, since Dec 25 7:00 AM ET)
  What to do: Open the Quality page.

A route often fails
  - POST /v1/internal/lineups/generate: 12 of the last 50 failed (since Dec 25 7:00 AM ET)
  What to do: Open the Latency page.


CAME AND WENT

A data check failed
  - no_orphans (failed once, Dec 25 7:00 AM ET, over after 40 minutes)
  What to do: Open the Quality page.


BACK AGAIN WITHIN A DAY

A data check failed
  - flickers (failed once, Dec 25 7:00 AM ET, over after a minute)
  What to do: Open the Quality page.


https://example.com/metrics`
	if !any || m.Body != want {
		t.Errorf("%v\n%s", any, m.Body)
	}
	if m.By != "email" || m.Title != "5 things to look at" {
		t.Errorf("%s: %s, by %s", m.Key, m.Title, m.By)
	}
	if m, _ := Morning(store.Morning{New: []store.Alert{quality(3, "rows_agree", "", 0)}}, ""); m.Title != "A data check failed: rows_agree" {
		t.Errorf("one thing is titled %q", m.Title)
	}
	for name, quiet := range map[string]store.Morning{"nothing": {}, "a flicker": {Back: []store.Alert{quality(9, "flickers", "", 0)}},
		"a critical one alone": {Critical: []store.Alert{critical}}} {
		if _, any := Morning(quiet, ""); any {
			t.Errorf("an email goes for %s", name)
		}
	}
}

func TestTheMorningsKey(t *testing.T) {
	key := func(critical []store.Alert, back []store.Alert, ids ...int64) string {
		m := store.Morning{Critical: critical, Back: back}
		for _, id := range ids {
			m.New = append(m.New, quality(id, "rows_agree", "", 0))
		}
		sent, _ := Morning(m, "")
		return sent.Key
	}
	first := key(nil, nil, 3, 5)
	if !strings.HasPrefix(first, "moxie/morning-") || first != key(nil, nil, 5, 3) || first != key([]store.Alert{alert(9)}, nil, 3, 5) {
		t.Errorf("the same warnings go twice: %s", first)
	}
	// Each of these would be noted as told with the first ones, and has to be sent for that
	if first == key(nil, nil, 2, 3, 5) || first == key(nil, []store.Alert{quality(2, "flickers", "", 0)}, 3, 5) {
		t.Error("one more warning goes under the key of an email that didn't have it")
	}
}
