package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/rules"
)

const (
	// catchUp is how long a sender may take to bring what it held, once we are back or can save again.
	catchUp = 2 * time.Minute
	// together is how close two looks for silence may be. What is due in between waits for the later one.
	together = 5 * time.Minute
)

// keptRule is a rule as its metric keeps it.
type keptRule struct {
	contract.Rule
	// Since is when a rule for silence began to count. Without it a new one would be late at once.
	Since *time.Time `json:"since,omitempty"`
}

// watch is a rule for silence and its metric.
type watch struct {
	metric string
	rule   keptRule
	gone   *time.Time // when the metric left the service's list
}

// watched are a service's rules for silence.
func watched(ctx context.Context, tx pgx.Tx, service string, alsoGone bool) ([]watch, error) {
	rows, err := tx.Query(ctx, `
		SELECT name, rule, gone_at
		FROM ops.metrics, jsonb_array_elements(rules) AS rule
		WHERE service = $1 AND ($2 OR gone_at IS NULL) AND rule->>'kind' = 'silent'
		ORDER BY name`, service, alsoGone)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (watch, error) {
		var w watch
		var raw []byte
		if err := row.Scan(&w.metric, &raw, &w.gone); err != nil {
			return w, err
		}
		return w, json.Unmarshal(raw, &w.rule)
	})
}

// since is when a rule that a service says now began to count. It goes on from before for one that was there: a deploy, also one
// that takes the metric off the list for a moment, would otherwise start it over.
func (s *Store) since(before []watch, metric string, rule contract.Rule) *time.Time {
	if rule.Kind != contract.Silent {
		return nil
	}
	now := s.now()
	for _, w := range before {
		if w.metric == metric && w.rule.Hours == rule.Hours && sameSubjects(w.rule.Subjects, rule.Subjects) &&
			w.rule.Since != nil && (w.gone == nil || w.gone.After(now.Add(-time.Hour))) {
			return w.rule.Since
		}
	}
	return &now
}

// sameSubjects says whether two rules are for the same ones, in whatever order.
func sameSubjects(a, b []string) bool {
	return slices.Equal(slices.Compact(slices.Sorted(slices.Values(a))), slices.Compact(slices.Sorted(slices.Values(b))))
}

func hoursOf(rule contract.Rule) time.Duration { return time.Duration(rule.Hours) * time.Hour }

// heard is when the last one came that a rule for silence is about, however it ended, or no time at all. The daily totals say
// which day that was, so this reads the points of one day.
func heard(ctx context.Context, tx pgx.Tx, service, metric, subject string, rule contract.Rule) (time.Time, error) {
	var at *time.Time
	err := tx.QueryRow(ctx, `
		SELECT max(at) FROM ops.metric_points
		WHERE service = $1 AND metric = $2 AND ($4 OR subject = $3)
		  AND day = (SELECT max(day) FROM ops.metric_days WHERE service = $1 AND metric = $2 AND ($4 OR subject = $3))`,
		service, metric, subject, len(rule.Subjects) == 0).Scan(&at)
	if err != nil || at == nil {
		return time.Time{}, err
	}
	return *at, nil
}

// quietFor is a problem that a rule for silence can find.
type quietFor struct {
	problem
	from time.Time // nothing came since
}

// quiet is what each rule for silence is about, and since when nothing came of it.
func quiet(ctx context.Context, tx pgx.Tx, service string, watches []watch) ([]quietFor, error) {
	var out []quietFor
	for _, w := range watches {
		subjects := w.rule.Subjects
		if len(subjects) == 0 {
			subjects = []string{""}
		}
		for _, subject := range subjects {
			at, err := heard(ctx, tx, service, w.metric, subject, w.rule.Rule)
			if err != nil {
				return nil, err
			}
			if since := w.rule.Since; since != nil && since.After(at) {
				at = *since
			}
			key := rules.Key(service, w.metric, w.rule.Rule, subject)
			out = append(out, quietFor{problem{key: key, rule: w.rule.Rule, service: service, metric: w.metric, subject: subject}, at})
		}
	}
	return out, nil
}

// caughtUp is when what we may not have heard has had the time to come again.
func (s *Store) caughtUp() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deaf.Add(catchUp)
}

// Silence looks for what no longer runs, and opens an alert for each. It says how many it opened, also when it then fails, and when
// the next one can be: no time, while no metric has a rule for it.
func (s *Store) Silence(ctx context.Context) (opens int, next *time.Time, err error) {
	now := s.now()
	if ready := s.caughtUp(); ready.After(now) {
		return 0, &ready, nil
	}
	opens, next, err = s.silence(ctx, true)
	if next != nil && next.Before(now.Add(together)) {
		next = ptr(now.Add(together))
	}
	return opens, next, err
}

// SilenceDue is when the next one can be that no longer runs. That may be over already.
func (s *Store) SilenceDue(ctx context.Context) (*time.Time, error) {
	_, next, err := s.silence(ctx, false)
	return next, err
}

func (s *Store) silence(ctx context.Context, opening bool) (opens int, next *time.Time, err error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT service FROM ops.metrics WHERE gone_at IS NULL AND rules @> '[{"kind": "silent"}]' ORDER BY service`)
	if err != nil {
		return 0, nil, err
	}
	services, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, nil, err
	}
	for _, service := range services {
		var n int
		var due *time.Time
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) (err error) {
			if opening { // and no batch is saved meanwhile, which could bring the very one that is missing
				if err := lock(ctx, tx, service); err != nil {
					return err
				}
				// The one that had the lock before us may not have been saved
				if ready := s.caughtUp(); ready.After(s.now()) {
					due = &ready
					return nil
				}
			}
			n, due, err = s.silentIn(ctx, tx, service, opening)
			return err
		})
		if err != nil { // each service is by itself, so what is open of the others stays
			return opens, nil, err
		}
		if opens += n; due != nil && (next == nil || due.Before(*next)) {
			next = due
		}
	}
	return opens, next, nil
}

// silentIn looks at one service.
func (s *Store) silentIn(ctx context.Context, tx pgx.Tx, service string, opening bool) (opens int, next *time.Time, err error) {
	watches, err := watched(ctx, tx, service, false)
	if err != nil {
		return 0, nil, err
	}
	open, err := opened(ctx, tx, service)
	if err != nil {
		return 0, nil, err
	}
	all, err := quiet(ctx, tx, service, watches)
	if err != nil {
		return 0, nil, err
	}
	now := s.now()
	for _, q := range all {
		due := q.from.Add(hoursOf(q.rule))
		if opening && !due.After(now) && !open[q.key] {
			why := fmt.Sprintf("nothing for %d hours", int(now.Sub(q.from).Hours()))
			if err := q.open(ctx, tx, judged{at: now, since: q.from, why: why}); err != nil {
				return 0, nil, err
			}
			open[q.key] = true
			opens++
		}
		if open[q.key] {
			due = now.Add(hoursOf(q.rule)) // one that is open can't come again sooner than that
		}
		if next == nil || due.Before(*next) {
			next = &due
		}
	}
	return opens, next, nil
}
