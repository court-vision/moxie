package store

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/court-vision/moxie/internal/contract"
)

// Steps is how fine the daily histogram is: so many buckets each time a value doubles, so a median or a p95 read from it
// is within 5%.
const Steps = 8

// Bucket is the one that a value falls in. Zero and less have one of their own.
func Bucket(value float64) string {
	if value <= 0 {
		return "0"
	}
	return "b" + strconv.Itoa(int(math.Floor(math.Log2(value)*Steps)))
}

type dayKey struct{ day, metric, subject string }

type dayTotal struct {
	points, ok, refused, failed, values int64
	sum, longest                        float64
	buckets                             map[string]int64
}

// addToDays adds new points to their daily totals, which are kept for good. They hold no label, so no team and no user.
func addToDays(ctx context.Context, tx pgx.Tx, service string, fresh []contract.Point) error {
	totals := map[dayKey]*dayTotal{}
	for _, p := range fresh {
		key := dayKey{dayOf(p.At), p.Metric, p.Subject}
		t := totals[key]
		if t == nil {
			t = &dayTotal{longest: math.Inf(-1), buckets: map[string]int64{}}
			totals[key] = t
		}
		n := int64(p.StandsFor)
		t.points += n
		switch p.Outcome {
		case contract.OK:
			t.ok += n
		case contract.Refused:
			t.refused += n
		case contract.Failed:
			t.failed += n
		}
		if p.Value != nil {
			t.values += n
			t.sum += *p.Value * float64(n)
			t.longest = max(t.longest, *p.Value)
			t.buckets[Bucket(*p.Value)] += n
		}
	}
	keys := slices.SortedFunc(maps.Keys(totals), func(a, b dayKey) int {
		return cmp.Or(cmp.Compare(a.day, b.day), cmp.Compare(a.metric, b.metric), cmp.Compare(a.subject, b.subject))
	})
	for _, k := range keys {
		if err := addDay(ctx, tx, service, k, totals[k]); err != nil {
			return err
		}
	}
	return nil
}

func addDay(ctx context.Context, tx pgx.Tx, service string, k dayKey, t *dayTotal) error {
	var raw []byte
	// The caller holds the service's lock, so nobody else is adding to this row
	err := tx.QueryRow(ctx, `SELECT buckets FROM ops.metric_days WHERE day = $1::text::date AND service = $2 AND metric = $3 AND subject = $4`,
		k.day, service, k.metric, k.subject).Scan(&raw)
	if err != nil && err != pgx.ErrNoRows {
		return err
	}
	if len(raw) > 0 {
		var before map[string]int64
		if err := json.Unmarshal(raw, &before); err != nil {
			return err
		}
		for b, n := range before {
			t.buckets[b] += n
		}
	}
	if raw, err = json.Marshal(t.buckets); err != nil {
		return err
	}
	var longest *float64
	if t.values > 0 {
		longest = &t.longest
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO ops.metric_days AS d (day, service, metric, subject, points, ok, refused, failed, "values", total, longest, buckets)
		VALUES ($1::text::date, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::text::jsonb)
		ON CONFLICT (day, service, metric, subject) DO UPDATE
		SET points = d.points + excluded.points, ok = d.ok + excluded.ok, refused = d.refused + excluded.refused,
		    failed = d.failed + excluded.failed, "values" = d."values" + excluded."values", total = d.total + excluded.total,
		    longest = greatest(d.longest, excluded.longest), buckets = excluded.buckets`,
		k.day, service, k.metric, k.subject, t.points, t.ok, t.refused, t.failed, t.values, t.sum, longest, string(raw))
	return err
}
