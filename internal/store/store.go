// Package store keeps the points, their daily totals and the open alerts in Postgres. Nothing else writes those tables
// (their schema is the backend's migration `metrics`).
package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/rules"
)

const (
	// Oldest is how late a point may come. A sender holds what it couldn't send for hours at most.
	Oldest = 7 * 24 * time.Hour
	// Ahead allows for clocks that differ.
	Ahead = 10 * time.Minute
	// Quiet is how long after a warning closed the same one says nothing when it comes back.
	Quiet = 24 * time.Hour

	maxWhy    = 500
	maxDetail = 8 << 10
	maxLabels = 12
	maxLabel  = 200
)

type Store struct {
	pool *pgxpool.Pool
	now  func() time.Time

	mu   sync.Mutex
	days map[string]bool // the days that have a table of their own
}

func Open(ctx context.Context, url string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, errors.New("DATABASE_URL can't be read") // the error itself may quote the password
	}
	cfg.MaxConns = 4
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	pool, err := pgxpool.NewWithConfig(ctx, cfg) // connects when it is first asked
	if err != nil {
		return nil, err
	}
	return &Store{pool: pool, now: time.Now, days: map[string]bool{}}, nil
}

func (s *Store) Close()                         { s.pool.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Files are those that say how much memory and processor the database's container takes, by their path. One that isn't there
// is left out. The role may read no file of the server, so the backend's migration has a function that reads these.
func (s *Store) Files(ctx context.Context) (map[string]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT path, contents FROM ops.hardware_files() WHERE contents IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	var path, contents string
	_, err = pgx.ForEachRow(rows, []any{&path, &contents}, func() error {
		files[path] = contents
		return nil
	})
	return files, err
}

// Took is what became of a batch.
type Took struct {
	Saved, Known, LeftOut int
	Shares                map[string]float64
	Unsaid                []string // metrics that the service hasn't declared
	// Changed says that an alert opened or closed, so there may be something to tell.
	Changed bool
}

// Take saves a batch, adds it to the daily totals and checks the rules of what it touched, all or nothing.
func (s *Store) Take(ctx context.Context, batch contract.Points) (Took, error) {
	var took Took
	points := make([]contract.Point, 0, len(batch.Points))
	now := s.now()
	for _, p := range batch.Points {
		if p.At.Before(now.Add(-Oldest)) || p.At.After(now.Add(Ahead)) {
			took.LeftOut++
			continue
		}
		points = append(points, trimmed(p))
	}
	if err := s.makeDays(ctx, points); err != nil {
		return Took{}, err
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// One batch of a service at a time, also while a deploy has two of us running: two that check a rule at
		// once could both open the alert, or both miss it.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('metrics ' || $1, 0))`, batch.Service); err != nil {
			return err
		}
		known, err := s.metrics(ctx, tx, batch.Service)
		if err != nil {
			return err
		}
		took.Shares, took.Unsaid = shares(known), unsaid(known, points)
		fresh, err := insert(ctx, tx, batch.Service, points)
		if err != nil {
			return err
		}
		took.Saved, took.Known = len(fresh), len(points)-len(fresh)
		if err := addToDays(ctx, tx, batch.Service, fresh); err != nil {
			return err
		}
		took.Changed, err = s.check(ctx, tx, batch.Service, known, fresh)
		return err
	})
	if err != nil {
		return Took{}, err
	}
	return took, nil
}

// makeDays makes sure that each day has its table. It is a statement of its own: it holds a lock on the whole table,
// which a batch shouldn't.
func (s *Store) makeDays(ctx context.Context, points []contract.Point) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range points {
		day := dayOf(p.At)
		if s.days[day] {
			continue
		}
		if _, err := s.pool.Exec(ctx, `SELECT ops.metric_points_day($1::text::date)`, day); err != nil {
			return fmt.Errorf("a table for %s: %w", day, err)
		}
		s.days[day] = true
	}
	return nil
}

type metric struct {
	subject string // what its subjects are: a job, a route
	rules   []contract.Rule
	share   float64
	gone    bool // no longer on the service's list
}

func (s *Store) metrics(ctx context.Context, tx pgx.Tx, service string) (map[string]metric, error) {
	rows, err := tx.Query(ctx, `SELECT name, subject, rules, share, gone_at IS NOT NULL FROM ops.metrics WHERE service = $1`, service)
	if err != nil {
		return nil, err
	}
	known := map[string]metric{}
	var name, subject string
	var raw []byte
	var share float64
	var gone bool
	_, err = pgx.ForEachRow(rows, []any{&name, &subject, &raw, &share, &gone}, func() error {
		m := metric{subject: subject, share: share, gone: gone}
		if err := json.Unmarshal(raw, &m.rules); err != nil {
			return fmt.Errorf("the rules of %s: %w", name, err)
		}
		known[name] = m
		return nil
	})
	return known, err
}

// shares are for the metrics that send only some of their successes. One with a rule sends them all: a success ends a run of
// failures and closes an alert, so a missing one would do neither.
func shares(known map[string]metric) map[string]float64 {
	out := map[string]float64{}
	for name, m := range known {
		if m.share < 1 && len(m.rules) == 0 && !m.gone {
			out[name] = m.share
		}
	}
	return out
}

// unsaid are the metrics that aren't on the service's list. One that was on it is still judged by the rules it had: during a
// deploy an older build can come back for a moment and take a new metric off the list.
func unsaid(known map[string]metric, points []contract.Point) []string {
	var out []string
	for _, p := range points {
		if m, said := known[p.Metric]; (!said || m.gone) && !slices.Contains(out, p.Metric) {
			out = append(out, p.Metric)
		}
	}
	return out
}

// insert saves the points that aren't here yet, and returns those.
func insert(ctx context.Context, tx pgx.Tx, service string, points []contract.Point) ([]contract.Point, error) {
	if len(points) == 0 {
		return nil, nil
	}
	n := len(points)
	var (
		days, ids, metrics, subjects, outcomes = make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]string, n)
		ats                                    = make([]time.Time, n)
		values                                 = make([]*float64, n)
		stands                                 = make([]int32, n)
		labels, whys, details                  = make([]*string, n), make([]*string, n), make([]*string, n)
	)
	for i, p := range points {
		days[i], ids[i], ats[i], metrics[i], subjects[i] = dayOf(p.At), p.ID.String(), p.At, p.Metric, p.Subject
		outcomes[i], values[i], stands[i] = string(p.Outcome), p.Value, int32(p.StandsFor)
		if len(p.Labels) > 0 {
			raw, err := json.Marshal(p.Labels)
			if err != nil {
				return nil, err
			}
			labels[i] = ptr(string(raw))
		}
		if p.Why != "" {
			whys[i] = &p.Why
		}
		if len(p.Detail) > 0 {
			details[i] = ptr(string(p.Detail))
		}
	}
	rows, err := tx.Query(ctx, `
		INSERT INTO ops.metric_points (day, id, at, service, metric, subject, outcome, value, stands_for, labels, why, detail)
		SELECT day::date, id::uuid, at, $1, metric, subject, outcome, value, stands_for, labels::jsonb, why, detail::jsonb
		FROM unnest($2::text[], $3::text[], $4::timestamptz[], $5::text[], $6::text[], $7::text[], $8::float8[], $9::int[],
		            $10::text[], $11::text[], $12::text[])
		     AS p (day, id, at, metric, subject, outcome, value, stands_for, labels, why, detail)
		ON CONFLICT DO NOTHING
		RETURNING to_char(day, 'YYYY-MM-DD') || ' ' || id`,
		service, days, ids, ats, metrics, subjects, outcomes, values, stands, labels, whys, details)
	if err != nil {
		return nil, err
	}
	saved, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	// A batch may hold a point twice, and then one of the two is saved. Of what counts once a day, two days have the same id
	left := make(map[string]bool, len(saved))
	for _, one := range saved {
		left[one] = true
	}
	fresh := make([]contract.Point, 0, len(saved))
	for i, p := range points {
		if one := days[i] + " " + ids[i]; left[one] {
			delete(left, one)
			fresh = append(fresh, p)
		}
	}
	return fresh, nil
}

// check looks at the rules of every metric that something was saved for.
func (s *Store) check(ctx context.Context, tx pgx.Tx, service string, known map[string]metric, fresh []contract.Point) (bool, error) {
	type group struct{ metric, subject string }
	touched := map[group][]contract.Point{}
	var order []group
	for _, p := range fresh {
		if p.Outcome == contract.Refused || len(known[p.Metric].rules) == 0 {
			continue
		}
		g := group{p.Metric, p.Subject}
		if touched[g] == nil {
			order = append(order, g)
		}
		touched[g] = append(touched[g], p)
	}
	// By problem: a rule that goes across subjects is looked at once, however many of them were touched
	type problem struct {
		rule            contract.Rule
		metric, subject string
		failed          []time.Time
	}
	problems := map[string]*problem{}
	var keys []string
	for _, g := range order {
		for _, rule := range rules.For(known[g.metric].rules, g.subject) {
			key := rules.Key(service, g.metric, rule, g.subject)
			if problems[key] == nil {
				problems[key] = &problem{rule: rule, metric: g.metric, subject: rules.Subject(rule, g.subject)}
				keys = append(keys, key)
			}
			for _, p := range touched[g] {
				if p.Outcome == contract.Failed {
					problems[key].failed = append(problems[key].failed, p.At)
				}
			}
		}
	}
	changed := false
	for _, key := range keys {
		p := problems[key]
		var open bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ops.alerts WHERE key = $1 AND closed_at IS NULL)`, key).Scan(&open)
		if err != nil {
			return false, err
		}
		if len(p.failed) == 0 && !open {
			continue // it went well and nothing was wrong
		}
		last, err := s.last(ctx, tx, service, p.metric, p.subject, p.rule)
		if err != nil {
			return false, err
		}
		switch {
		case open && !last.failed:
			_, err = tx.Exec(ctx, `UPDATE ops.alerts SET closed_at = $2, closed_by = 'well' WHERE key = $1 AND closed_at IS NULL`,
				key, last.at)
			changed = true
		case open && len(p.failed) > 0:
			// One that comes late, from before the alert opened, isn't part of it
			_, err = tx.Exec(ctx, `
				UPDATE ops.alerts
				SET failures = failures + (SELECT count(*) FROM unnest($2::timestamptz[]) AS late(at) WHERE late.at >= opened_at),
				    last_at = greatest(last_at, $3), why = coalesce(nullif($4, ''), why)
				WHERE key = $1 AND closed_at IS NULL`, key, p.failed, last.at, last.why)
		case !open && last.failed:
			run, runErr := s.run(ctx, tx, service, p.metric, p.subject, p.rule, known[p.metric].subject)
			if runErr != nil {
				return false, runErr
			}
			if !rules.Holds(p.rule, run) {
				continue
			}
			_, err = tx.Exec(ctx, `
				INSERT INTO ops.alerts (key, service, metric, subject, level, title, what_to_do, why, opened_at, last_at, failures, quiet)
				SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11,
				       $5 = 'warning' AND EXISTS (SELECT 1 FROM ops.alerts WHERE key = $1 AND closed_at > $12)`,
				key, service, p.metric, p.subject, string(p.rule.Level), p.rule.Title, p.rule.Do, last.why, run.Since, last.at,
				run.Failures, last.at.Add(-Quiet))
			changed = true
		}
		if err != nil {
			return false, err
		}
	}
	return changed, nil
}

type happened struct {
	at     time.Time
	failed bool
	why    string
}

// last is the latest thing that happened, by a rule. Of two at the same moment, the one that went well.
func (s *Store) last(ctx context.Context, tx pgx.Tx, service, metric, subject string, rule contract.Rule) (happened, error) {
	var l happened
	err := tx.QueryRow(ctx, `
		SELECT at, outcome = 'failed', coalesce(why, '')
		FROM ops.metric_points
		WHERE service = $1 AND metric = $2 AND ($4 OR subject = $3) AND outcome <> 'refused'
		ORDER BY at DESC, outcome = 'ok' DESC
		LIMIT 1`, service, metric, subject, rule.Across != "").Scan(&l.at, &l.failed, &l.why)
	return l, err
}

// longestRun is where counting a run stops. It matters only to a rule that goes across a label and that one of them fails
// again and again: nothing opens then, so each new failure counts them all.
const longestRun = 20_000

// run is what has failed since it last went well, by a rule. A rule may go across the metric's subjects as across a label, by
// the word that the metric has for them (`named`).
func (s *Store) run(ctx context.Context, tx pgx.Tx, service, metric, subject string, rule contract.Rule, named string) (rules.Run, error) {
	var r rules.Run
	err := tx.QueryRow(ctx, `
		SELECT count(*), count(DISTINCT label), coalesce(min(at), now())
		FROM (
			SELECT at, CASE WHEN $5 = $7 THEN subject ELSE coalesce(labels->>$5, '') END AS label
			FROM ops.metric_points
			WHERE service = $1 AND metric = $2 AND ($4 OR subject = $3) AND outcome = 'failed'
			  AND at > coalesce((
				SELECT max(at) FROM ops.metric_points
				WHERE service = $1 AND metric = $2 AND ($4 OR subject = $3) AND outcome = 'ok'), '-infinity')
			ORDER BY at DESC
			LIMIT $6
		) AS failed`, service, metric, subject, rule.Across != "", rule.Across, longestRun, named).Scan(&r.Failures, &r.Labels, &r.Since)
	return r, err
}

// Declare makes a service's list of metrics what it says it is, or adds to it.
func (s *Store) Declare(ctx context.Context, said contract.Metrics) (map[string]float64, error) {
	var out map[string]float64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('metrics ' || $1, 0))`, said.Service); err != nil {
			return err
		}
		names := make([]string, 0, len(said.Metrics))
		for _, m := range said.Metrics {
			names = append(names, m.Name)
			if m.Rules == nil {
				m.Rules = []contract.Rule{}
			}
			for _, rule := range m.Rules {
				for i, subject := range rule.Subjects {
					rule.Subjects[i] = cut(subject, maxLabel) // as its points are kept, or the rule finds none of them
				}
			}
			raw, err := json.Marshal(m.Rules)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO ops.metrics (service, name, about, subject, unit, rules) VALUES ($1, $2, $3, $4, $5, $6::text::jsonb)
				ON CONFLICT (service, name) DO UPDATE
				SET about = excluded.about, subject = excluded.subject, unit = excluded.unit, rules = excluded.rules,
				    said_at = now(), gone_at = NULL`,
				said.Service, m.Name, m.About, m.Subject, m.Unit, string(raw)); err != nil {
				return err
			}
		}
		if !said.Adds {
			if _, err := tx.Exec(ctx, `UPDATE ops.metrics SET gone_at = now() WHERE service = $1 AND gone_at IS NULL AND name <> ALL ($2)`,
				said.Service, names); err != nil {
				return err
			}
		}
		if err := closeRuleless(ctx, tx, said); err != nil {
			return err
		}
		known, err := s.metrics(ctx, tx, said.Service)
		out = shares(known)
		return err
	})
	return out, err
}

// closeRuleless closes the alerts of rules that the service no longer has: nothing would ever close them.
func closeRuleless(ctx context.Context, tx pgx.Tx, said contract.Metrics) error {
	rows, err := tx.Query(ctx, `SELECT key, metric, subject FROM ops.alerts WHERE service = $1 AND closed_at IS NULL`, said.Service)
	if err != nil {
		return err
	}
	type open struct{ Key, Metric, Subject string }
	alerts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[open])
	if err != nil {
		return err
	}
	for _, a := range alerts {
		if said.Adds && !slices.ContainsFunc(said.Metrics, func(m contract.Metric) bool { return m.Name == a.Metric }) {
			continue // it says nothing about this one
		}
		has := slices.ContainsFunc(said.Metrics, func(m contract.Metric) bool {
			return m.Name == a.Metric && slices.ContainsFunc(rules.For(m.Rules, a.Subject), func(r contract.Rule) bool {
				return rules.Key(said.Service, m.Name, r, a.Subject) == a.Key
			})
		})
		if has {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE ops.alerts SET closed_at = now(), closed_by = 'rule gone' WHERE key = $1 AND closed_at IS NULL`,
			a.Key); err != nil {
			return err
		}
	}
	return nil
}

// Alert is one that somebody is to hear about.
type Alert struct {
	ID       int64
	Service  string
	Metric   string
	Subject  string
	Title    string
	Do       string
	Why      string
	OpenedAt time.Time
	LastAt   time.Time
	ClosedAt *time.Time
	Failures int
}

// columns are an alert as the struct has it.
const columns = `id, service, metric, subject, title, what_to_do, coalesce(why, ''), opened_at, last_at, closed_at, failures`

// Untold are the critical alerts that nobody has heard of yet, and the ones that are over and nobody has heard that. One
// that was over before it could be told is told as over: what became of the first message may only be unknown here. After a
// day it is no news any more, and stays on the page.
func (s *Store) Untold(ctx context.Context) ([]Alert, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+columns+`
		FROM ops.alerts
		WHERE level = 'critical'
		  AND ((closed_at IS NULL AND told_open_at IS NULL)
		       OR (closed_by = 'well' AND told_closed_at IS NULL
		           AND (told_open_at IS NOT NULL OR closed_at > now() - interval '1 day')))
		ORDER BY opened_at`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Alert])
}

// Told notes that somebody heard: that it opened, or that it closed.
func (s *Store) Told(ctx context.Context, id int64, closed bool) error {
	column := "told_open_at"
	if closed {
		column = "told_closed_at"
	}
	_, err := s.pool.Exec(ctx, `UPDATE ops.alerts SET `+column+` = now() WHERE id = $1`, id)
	return err
}

// Morning is what the owners are to read of in the morning.
type Morning struct {
	// New are the warnings that nobody has heard of. One that is over is among them: it may still be something to do.
	New []Alert
	// Back came back within a day of closing. They are worth no email of their own.
	Back []Alert
	// Critical are the critical ones that are open, also one whose own message hasn't gone out yet.
	Critical []Alert
}

const (
	// news is how long a warning that is over is still told. It is longer than a day, for a morning that was missed.
	news = 2 * 24 * time.Hour
	// lasts is when one that came back is no longer a flicker.
	lasts = 24 * time.Hour
)

// Morning reads what is open, and what came and went. It is one look at the table: with one for each part, a warning that
// closes in between would be in two of them.
func (s *Store) Morning(ctx context.Context) (Morning, error) {
	now := s.now()
	rows, err := s.pool.Query(ctx, `
		SELECT CASE WHEN level = 'critical' THEN 'critical'
		            WHEN NOT quiet OR (closed_at IS NULL AND opened_at <= $2) THEN 'new'
		            ELSE 'back' END,
		       `+columns+`
		FROM ops.alerts
		WHERE (level = 'critical' AND closed_at IS NULL)
		   OR (level = 'warning' AND told_open_at IS NULL AND (closed_at IS NULL OR (closed_by = 'well' AND closed_at > $1)))
		ORDER BY service, metric, subject, opened_at`, now.Add(-news), now.Add(-lasts))
	if err != nil {
		return Morning{}, err
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
		Part string
		Alert
	}])
	if err != nil {
		return Morning{}, err
	}
	var m Morning
	part := map[string]*[]Alert{"new": &m.New, "back": &m.Back, "critical": &m.Critical}
	for _, f := range found {
		*part[f.Part] = append(*part[f.Part], f.Alert)
	}
	return m, nil
}

// ToldMorning notes that somebody read of these.
func (s *Store) ToldMorning(ctx context.Context, m Morning) error {
	var ids []int64
	for _, a := range slices.Concat(m.New, m.Back) {
		ids = append(ids, a.ID)
	}
	_, err := s.pool.Exec(ctx, `UPDATE ops.alerts SET told_open_at = now() WHERE id = ANY ($1)`, ids)
	return err
}

// Kept is how long a point is.
const Kept = 30 * 24 * time.Hour

// DropOldDays lets go of the points of every day that is longer ago than they are kept, and says how many days that were.
func (s *Store) DropOldDays(ctx context.Context) (int, error) {
	var days int
	err := s.pool.QueryRow(ctx, `SELECT ops.metric_points_drop($1::text::date)`, dayOf(s.now().Add(-Kept))).Scan(&days)
	return days, err
}

func dayOf(at time.Time) string { return at.UTC().Format(time.DateOnly) }

func ptr[T any](v T) *T { return &v }

// trimmed is the point as it is kept: a long text is cut, never refused. A sender that gets a no for one point would
// lose the whole batch with it.
func trimmed(p contract.Point) contract.Point {
	p.At = p.At.UTC()
	p.StandsFor = max(1, p.StandsFor)
	p.Subject, p.Why = cut(p.Subject, maxLabel), cut(p.Why, maxWhy)
	if len(p.Labels) > 0 {
		names := make([]string, 0, len(p.Labels))
		for name := range p.Labels {
			names = append(names, name)
		}
		slices.Sort(names)
		kept := map[string]string{}
		for _, name := range names[:min(len(names), maxLabels)] {
			kept[cut(name, maxLabel)] = cut(p.Labels[name], maxLabel)
		}
		p.Labels = kept
	}
	p.Detail = keepable(p.Detail)
	return p
}

// keepable is the detail as Postgres takes it: not too long, and without the two escapes that are JSON and that jsonb
// refuses, a zero character and half of a pair.
func keepable(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if len(raw) > maxDetail {
		return json.RawMessage(fmt.Sprintf(`{"left_out": "%d bytes"}`, len(raw)))
	}
	if text := strings.ToLower(string(raw)); !strings.Contains(text, `\u0000`) && !strings.Contains(text, `\ud`) {
		return raw
	}
	var value any
	read := json.NewDecoder(bytes.NewReader(raw))
	read.UseNumber()                            // a long id stays the id it is
	if err := read.Decode(&value); err != nil { // reads half a pair as U+FFFD
		return nil
	}
	again, err := json.Marshal(withoutZeros(value))
	if err != nil {
		return nil
	}
	return again
}

func withoutZeros(value any) any {
	switch v := value.(type) {
	case string:
		return strings.ReplaceAll(v, "\x00", "\uFFFD")
	case []any:
		for i := range v {
			v[i] = withoutZeros(v[i])
		}
	case map[string]any:
		clean := make(map[string]any, len(v))
		for name, inside := range v {
			clean[strings.ReplaceAll(name, "\x00", "\uFFFD")] = withoutZeros(inside)
		}
		return clean
	}
	return value
}

// cut also takes out what Postgres can't keep in a text.
func cut(s string, most int) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
	if r := []rune(s); len(r) > most {
		return string(r[:most-1]) + "…"
	}
	return s
}
