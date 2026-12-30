package reads

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/store"
)

const (
	hours      = 24
	mostClosed = 100
)

// Now answers with the last 24 hours of everything that somebody still measures, and what is wrong at this moment.
func (r *Reader) Now(ctx context.Context) (contract.Now, error) {
	until := r.now().UTC()
	since := until.Add(-hours * time.Hour)
	found := contract.Now{Since: since, Until: until, Services: []string{}, Metrics: []contract.Lately{}}
	err := r.snapshot(ctx, func(tx pgx.Tx) error {
		units, err := declared(ctx, tx, &found)
		if err != nil {
			return err
		}
		if err := lately(ctx, tx, units, &found); err != nil {
			return err
		}
		found.Alerts, err = open(ctx, tx, nil, nil)
		return err
	})
	return found, err
}

type name struct{ service, metric string }

// declared are the units of what is measured, and the services that do.
func declared(ctx context.Context, tx pgx.Tx, found *contract.Now) (map[name]string, error) {
	rows, err := tx.Query(ctx, `SELECT service, name, unit FROM ops.metrics WHERE gone_at IS NULL ORDER BY service, name`)
	if err != nil {
		return nil, err
	}
	units := map[name]string{}
	var of name
	var unit string
	_, err = pgx.ForEachRow(rows, []any{&of.service, &of.metric, &unit}, func() error {
		units[of] = unit
		if !slices.Contains(found.Services, of.service) {
			found.Services = append(found.Services, of.service)
		}
		return nil
	})
	return units, err
}

const theLastHours = `
		FROM ops.metric_points WHERE day >= ($1::timestamptz AT TIME ZONE 'UTC')::date AND at > $1 AND at <= $2`

func lately(ctx context.Context, tx pgx.Tx, units map[name]string, found *contract.Now) error {
	rows, err := tx.Query(ctx, `SELECT service, metric, `+percentile("0.5")+`, `+percentile("0.95")+`, max(size), max(at)`+
		counted(`SELECT service, metric, at, stands_for, value AS size`+theLastHours, "service", "metric")+` GROUP BY 1, 2 ORDER BY 1, 2`,
		found.Since, found.Until)
	if err != nil {
		return err
	}
	at := map[name]int{}
	var of contract.Lately
	if _, err := pgx.ForEachRow(rows, []any{&of.Service, &of.Name, &of.P50, &of.P95, &of.Longest, &of.LastAt}, func() error {
		key := name{of.Service, of.Name}
		unit, known := units[key]
		if !known {
			return nil
		}
		of.Unit, of.Hours, of.FailedHours = unit, make([]int64, hours), make([]int64, hours)
		at[key] = len(found.Metrics)
		found.Metrics = append(found.Metrics, of)
		of = contract.Lately{}
		return nil
	}); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, `
		SELECT service, metric, ceil(extract(epoch FROM at - $1) / 3600)::int - 1, outcome, sum(stands_for)::bigint`+theLastHours+`
		GROUP BY 1, 2, 3, 4`, found.Since, found.Until)
	if err != nil {
		return err
	}
	var key name
	var hour int
	var outcome contract.Outcome
	var n int64
	_, err = pgx.ForEachRow(rows, []any{&key.service, &key.metric, &hour, &outcome, &n}, func() error {
		i, known := at[key]
		if !known {
			return nil
		}
		m := &found.Metrics[i]
		m.Hours[hour] += n
		switch outcome {
		case contract.OK:
			m.OK += n
		case contract.Refused:
			m.Refused += n
		case contract.Failed:
			m.Failed += n
			m.FailedHours[hour] += n
		}
		return nil
	})
	return err
}

// Metrics answers with what the services measure, or with some of it, over so many UTC days up to today.
func (r *Reader) Metrics(ctx context.Context, ask contract.AskMetrics) (contract.MetricsMeasured, error) {
	today := midnight(r.now())
	since := today.AddDate(0, 0, 1-ask.Days)
	services, metrics := ask.Services, ask.Metrics
	found := contract.MetricsMeasured{Since: dayOf(since), Until: dayOf(today), Metrics: []contract.Measured{}}
	err := r.snapshot(ctx, func(tx pgx.Tx) error {
		if err := measured(ctx, tx, services, metrics, &found); err != nil {
			return err
		}
		if err := byDay(ctx, tx, services, metrics, since, ask.Days, &found); err != nil {
			return err
		}
		var err error
		if found.Alerts, err = open(ctx, tx, services, metrics); err != nil {
			return err
		}
		closed, err := alerts(ctx, tx, services, metrics, `closed_at >= $3 ORDER BY closed_at DESC`, since)
		found.Closed = len(closed)
		found.Alerts = append(found.Alerts, closed[:min(len(closed), mostClosed)]...)
		return err
	})
	return found, err
}

const ofThese = ` (cardinality($1::text[]) = 0 OR service = ANY ($1)) AND (cardinality($2::text[]) = 0 OR %s = ANY ($2))`

func measured(ctx context.Context, tx pgx.Tx, services, metrics []string, found *contract.MetricsMeasured) error {
	// The last day of each, however long ago: a metric that went quiet says since when
	rows, err := tx.Query(ctx, `
		SELECT service, name, about, subject, unit, rules, gone_at,
		       coalesce((SELECT max(d.day)::text FROM ops.metric_days AS d WHERE d.service = m.service AND d.metric = m.name), '')
		FROM ops.metrics AS m
		WHERE`+fmt.Sprintf(ofThese, "name")+`
		ORDER BY gone_at IS NOT NULL, service, name`, some(services), some(metrics))
	if err != nil {
		return err
	}
	var m contract.Measured
	var raw []byte
	_, err = pgx.ForEachRow(rows, []any{&m.Service, &m.Name, &m.About, &m.Subject, &m.Unit, &raw, &m.GoneAt, &m.LastDay}, func() error {
		m.Rules = nil
		if err := json.Unmarshal(raw, &m.Rules); err != nil {
			return fmt.Errorf("the rules of %s: %w", m.Name, err)
		}
		found.Metrics = append(found.Metrics, m)
		return nil
	})
	return err
}

func byDay(ctx context.Context, tx pgx.Tx, services, metrics []string, since time.Time, days int, found *contract.MetricsMeasured) error {
	at, sizes := map[name]int{}, make([]histogram, len(found.Metrics))
	for i := range found.Metrics {
		m := &found.Metrics[i]
		at[name{m.Service, m.Name}] = i
		for d := range days {
			m.Days = append(m.Days, contract.Day{Day: dayOf(since.AddDate(0, 0, d))})
		}
	}
	rows, err := tx.Query(ctx, `
		SELECT day, service, metric, ok, refused, failed, "values", total, longest, buckets
		FROM ops.metric_days WHERE day >= $3::text::date AND`+fmt.Sprintf(ofThese, "metric"), some(services), some(metrics), dayOf(since))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var day time.Time
		var key name
		var ok, refused, failed, values int64
		var sum float64
		var longest *float64
		var raw []byte
		if err := rows.Scan(&day, &key.service, &key.metric, &ok, &refused, &failed, &values, &sum, &longest, &raw); err != nil {
			return err
		}
		i, known := at[key]
		d := int(day.Sub(since) / (24 * time.Hour))
		if !known || d >= days { // one that no service has declared, or a point of a clock that runs ahead
			continue
		}
		m := &found.Metrics[i]
		m.Days[d].OK, m.Days[d].Refused, m.Days[d].Failed = m.Days[d].OK+ok, m.Days[d].Refused+refused, m.Days[d].Failed+failed
		m.OK, m.Refused, m.Failed = m.OK+ok, m.Refused+refused, m.Failed+failed
		if err := sizes[i].add(values, sum, longest, raw); err != nil {
			return err
		}
	}
	for i := range sizes {
		found.Metrics[i].P50, found.Metrics[i].P95, found.Metrics[i].Longest = sizes[i].at(0.5), sizes[i].at(0.95), sizes[i].longest
	}
	return rows.Err()
}

func open(ctx context.Context, tx pgx.Tx, services, metrics []string) ([]contract.Alert, error) {
	return alerts(ctx, tx, services, metrics, `closed_at IS NULL ORDER BY opened_at DESC`)
}

func alerts(ctx context.Context, tx pgx.Tx, services, metrics []string, which string, args ...any) ([]contract.Alert, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, `+store.KindOfAlert+`, service, metric, subject, level, title, what_to_do, coalesce(why, ''), opened_at, last_at,
		       failures, closed_at, coalesce(closed_by, ''), quiet, told_open_at
		FROM ops.alerts WHERE`+fmt.Sprintf(ofThese, "metric")+` AND `+strings.TrimSpace(which),
		append([]any{some(services), some(metrics)}, args...)...)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]contract.Alert{}, rows, pgx.RowToStructByPos[contract.Alert])
}
