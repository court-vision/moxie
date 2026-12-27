package notify

import (
	"testing"
	"time"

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
	now := time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC) // still the 25th in New York
	critical := alert(1)
	m, any := Morning(store.Morning{
		New: []store.Alert{quality(3, "rows_agree", "a row is missing", 0), quality(4, "ran_within_24h", "it hasn't run", 0),
			quality(5, "no_orphans", "", 40*time.Minute)},
		Back:     []store.Alert{quality(9, "flickers", "", time.Minute)},
		Critical: []store.Alert{critical},
	}, "https://example.com/metrics", now)
	const want = `CRITICAL, AND STILL SO

Moves fail
  - backend espn.move: no reason (failed 3 times, since Dec 25 7:00 AM ET)
  What to do: Look at ESPN


NEW, AND STILL SO

A data check failed
  - rows_agree: a row is missing (failed once, since Dec 25 7:00 AM ET)
  - ran_within_24h: it hasn't run (failed once, since Dec 25 7:00 AM ET)
  What to do: Open the Quality page.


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
	if m.By != "email" || m.Title != "4 things to look at" || m.Key != "moxie/morning-2026-12-25-9" {
		t.Errorf("%s: %s, by %s", m.Key, m.Title, m.By)
	}
	if m, _ := Morning(store.Morning{New: []store.Alert{quality(3, "rows_agree", "", 0)}}, "", now); m.Title != "A data check failed: rows_agree" {
		t.Errorf("one thing is titled %q", m.Title)
	}
	for name, loud := range map[string]store.Morning{
		"a critical one alone": {Critical: []store.Alert{critical}},
		"a new one, later":     {New: []store.Alert{quality(3, "rows_agree", "", 0)}, Critical: []store.Alert{critical}, Went: true},
	} {
		if _, any := Morning(loud, "", now); !any {
			t.Errorf("no email goes for %s", name)
		}
	}
	for name, quiet := range map[string]store.Morning{
		"nothing": {}, "a flicker": {Back: []store.Alert{quality(9, "flickers", "", 0)}},
		"a critical one that this morning's had": {Critical: []store.Alert{critical}, Went: true},
	} {
		if _, any := Morning(quiet, "", now); any {
			t.Errorf("an email goes for %s", name)
		}
	}
}
