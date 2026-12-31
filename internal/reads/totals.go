package reads

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/store"
)

const (
	oneDay    = 24 * 60 * 60                    // seconds
	mostSlice = math.MaxInt32 / oneDay * oneDay // 68 years, the most that Postgres counts in an int
)

// apart says whether the totals are told apart by it.
func apart(ask contract.AskTotals, by contract.Apart) bool { return slices.Contains(ask.By, by) }

// daily says whether the daily totals can answer it, if not in everything.
func daily(ask contract.AskTotals) bool {
	return len(ask.Labels) == 0 && ask.Of == "" && !apart(ask, contract.ByWhy) && len(ask.ByLabels) == 0
}

// byOutcome says whether it is about some of the outcomes, or about each. The daily totals know how many there were of each and when,
// and not how big they were.
func byOutcome(ask contract.AskTotals) bool {
	return len(ask.Outcomes) > 0 || apart(ask, contract.ByOutcome)
}

// asWell says whether the daily totals answer it as well as the points do, with sizes within 5%: it is for some whole days, up to now or
// not, and asks for nothing that they don't know.
func (r *Reader) asWell(ask contract.AskTotals) bool {
	whole := ask.Since.Equal(midnight(ask.Since)) && (ask.Until.Equal(midnight(*ask.Until)) || r.now().Sub(*ask.Until) < time.Minute)
	return whole && ask.Until.Sub(ask.Since) > aDay && ask.Slice%oneDay == 0 &&
		daily(ask) && !byOutcome(ask) && ask.Different == "" && len(ask.Maps) == 0
}

// over says whether there are more points at those places than that.
func over(at []place, than int64) bool {
	for _, p := range at {
		than -= p.Points
	}
	return than < 0
}

// Totals answers from the points where they are all still here and few enough to read. Where they aren't, or where the daily totals say
// it as well with less to read, it answers from those. If those can't tell, it answers from the points of as many of the last days as may
// be read. Points that are few enough and take too long all the same are ErrTooSlow, but for a window of days that the daily totals can
// answer.
func (r *Reader) Totals(ctx context.Context, ask contract.AskTotals) (contract.Totals, error) {
	which, err := r.ends(ask.Which)
	if err != nil {
		return contract.Totals{}, err
	}
	ask.Which, ask.Slice = which, min(ask.Slice, mostSlice)
	ask.Maps = slices.Compact(slices.Sorted(slices.Values(ask.Maps)))
	kept := r.kept(ask.Which)
	found := contract.Totals{Since: kept.Since, Until: *ask.Until, Slice: ask.Slice, Read: contract.FromPoints}
	err = r.snapshot(ctx, func(tx pgx.Tx) error {
		all, err := places(ctx, tx, kept)
		if err != nil {
			return err
		}
		there := newest(kept, all, 0)
		if (len(there) < len(all) || kept.Since != ask.Since || (over(there, few) && r.asWell(ask))) && daily(ask) {
			found, err = r.byDay(ctx, tx, ask)
			return err
		}
		if len(there) < len(all) {
			found.Since = there[len(there)-1].Day
		}
		found.Totals, err = fromPoints(ctx, tx, ask, there)
		return err
	})
	if errors.Is(err, ErrTooSlow) && found.Read == contract.FromPoints && daily(ask) && ask.Until.Sub(ask.Since) > aDay {
		err = r.snapshot(ctx, func(tx pgx.Tx) (err error) {
			found, err = r.byDay(ctx, tx, ask)
			return err
		})
	}
	return found, err
}

// byDay answers from the daily totals: whole days.
func (r *Reader) byDay(ctx context.Context, tx pgx.Tx, ask contract.AskTotals) (contract.Totals, error) {
	ask.Slice = (ask.Slice + oneDay - 1) / oneDay * oneDay
	totals, err := fromDays(ctx, tx, ask)
	return contract.Totals{Since: midnight(ask.Since), Until: r.wholeDays(*ask.Until), Slice: ask.Slice, Read: contract.FromDays, Totals: totals}, err
}

// wholeDays is up to when the daily totals say how it went, for a question that ends at that time: they know of no part of a day.
func (r *Reader) wholeDays(until time.Time) time.Time {
	end := midnight(until.Add(oneDay*time.Second - 1))
	if now := r.now(); end.After(now) { // the rest of today is still to come
		end = now
	}
	if end.Before(until) {
		return until
	}
	return end
}

// row is a total while it is put together.
type row struct {
	contract.Total
	slice  int64
	labels []string
}

// columns are what the totals are told apart by, and where in the row each goes.
func columns(ask contract.AskTotals, q *query) (sql []string, into func(*row) []any) {
	var to []func(*row) any
	add := func(column string, field func(*row) any) { sql, to = append(sql, column), append(to, field) }
	if apart(ask, contract.ByService) {
		add("there.service", func(r *row) any { return &r.Service })
	}
	if apart(ask, contract.ByMetric) {
		add("there.metric", func(r *row) any { return &r.Metric })
	}
	if apart(ask, contract.BySubject) {
		add("point.subject", func(r *row) any { return &r.Subject })
	}
	if apart(ask, contract.ByOutcome) {
		add("outcome", func(r *row) any { return &r.Outcome })
	}
	if apart(ask, contract.ByWhy) {
		add("coalesce(why, '')", func(r *row) any { return &r.Why })
	}
	if ask.Slice > 0 {
		add("floor(extract(epoch FROM at) / "+q.arg(ask.Slice)+"::int)::bigint", func(r *row) any { return &r.slice })
	}
	for i, label := range ask.ByLabels {
		add("coalesce(labels ->> "+q.arg(label)+"::text, '')", func(r *row) any { return &r.labels[i] })
	}
	return sql, func(r *row) []any {
		r.labels = make([]string, len(ask.ByLabels))
		var fields []any
		for _, field := range to {
			fields = append(fields, field(r))
		}
		return fields
	}
}

// key names a total.
func (r *row) key() string {
	return fmt.Sprintf("%q", append([]string{r.Service, r.Metric, r.Subject, string(r.Outcome), r.Why, strconv.FormatInt(r.slice, 10)}, r.labels...))
}

// number is an entry of the detail that is one, and else nothing: a sender may put anything there.
func number(of string) string {
	return "CASE WHEN jsonb_typeof(" + of + ") = 'number' THEN (" + of + ")::double precision END"
}

// counted is those rows, each with a size and how many points it stands for, and beside it how many have a size (many) and how many
// of them one at or under its own (upto). The totals that are told apart by nothing or by those names are counted by themselves.
func counted(rows string, by ...string) string {
	apart := ""
	if len(by) > 0 {
		apart = "PARTITION BY " + strings.Join(by, ", ")
	}
	return ` FROM (
		SELECT *, sum(stands_for) FILTER (WHERE size IS NOT NULL) OVER (` + apart + `) AS many,
		       sum(stands_for) FILTER (WHERE size IS NOT NULL) OVER (` + apart + ` ORDER BY size) AS upto
		FROM (` + rows + `) AS sized) AS counted`
}

// percentile is the size that such a share of the counted are at or under. It is what percentile_cont answers when each stands for one
// and what store.Percentile answers with the daily totals: a service that is told to send a share of its successes still sends every
// failure, so the points themselves would make the failures' sizes weigh too much.
func percentile(share string) string {
	place := share + "::float8 * (many - 1)"
	under, over := "min(size) FILTER (WHERE upto > floor("+place+"))", "min(size) FILTER (WHERE upto > ceil("+place+"))"
	return under + " + (" + over + " - " + under + ") * max(" + place + " - floor(" + place + "))"
}

func fromPoints(ctx context.Context, tx pgx.Tx, ask contract.AskTotals, at []place) ([]contract.Total, error) {
	if err := readInBlocks(ctx, tx); err != nil {
		return nil, err
	}
	var q query
	by, into := columns(ask, &q)
	size := "value"
	if ask.Of != "" {
		size = number("detail -> " + q.arg(ask.Of) + "::text")
	}
	different := "NULL"
	if ask.Different != "" {
		different = "labels ->> " + q.arg(ask.Different) + "::text"
	}
	of := []string{"outcome", "at", "stands_for", size + " AS size", different + " AS different"}
	numbers := []string{
		"coalesce(sum(stands_for) FILTER (WHERE outcome = 'ok'), 0)", "coalesce(sum(stands_for) FILTER (WHERE outcome = 'refused'), 0)",
		"coalesce(sum(stands_for) FILTER (WHERE outcome = 'failed'), 0)", "sum(size * stands_for) / max(many)", percentile("0.5"),
		percentile("0.75"), percentile("0.95"), percentile("0.99"), "max(size)", "min(at)", "max(at)", "count(DISTINCT different)",
	}
	for i, name := range ask.Maps {
		of = append(of, fmt.Sprintf("jsonb_typeof(detail -> %s::text) = 'object' AS had%d", q.arg(name), i))
		numbers = append(numbers, fmt.Sprintf("coalesce(sum(stands_for) FILTER (WHERE had%d), 0)", i))
	}
	var names []string
	for i := range by {
		names = append(names, fmt.Sprintf("by%d", i))
		by[i] += " AS " + names[i]
	}
	sql := "SELECT " + strings.Join(slices.Concat(names, numbers), ", ") +
		counted("SELECT "+strings.Join(slices.Concat(by, of), ", ")+q.from(ask.Which, at), names...)
	sql += grouped(len(by)) + fmt.Sprintf(" LIMIT %d", mostTotals+1)
	rows, err := tx.Query(ctx, sql, q.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := map[string]*row{}
	for rows.Next() {
		of := &row{}
		had := make([]int64, len(ask.Maps))
		to := append(into(of), &of.OK, &of.Refused, &of.Failed, &of.Mean, &of.P50, &of.P75, &of.P95, &of.P99, &of.Longest, &of.First, &of.Last, &of.Different)
		for i := range had {
			to = append(to, &had[i])
		}
		if err := rows.Scan(to...); err != nil {
			return nil, err
		}
		if of.Last == nil {
			continue // no points at all, told apart by nothing
		}
		of.LastDay = dayOf(*of.Last)
		for i, name := range ask.Maps {
			if had[i] > 0 {
				if of.Maps == nil {
					of.Maps = map[string]contract.Added{}
				}
				of.Maps[name] = contract.Added{Points: had[i], Sums: map[string]float64{}}
			}
		}
		all[of.key()] = of
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(all) > mostTotals {
		return nil, ErrTooMany
	}
	if len(ask.Maps) > 0 {
		if err := addMaps(ctx, tx, ask, at, all); err != nil {
			return nil, err
		}
	}
	return sorted(ask, all), nil
}

// addMaps adds the maps' entries up.
func addMaps(ctx context.Context, tx pgx.Tx, ask contract.AskTotals, at []place, all map[string]*row) error {
	var q query
	by, into := columns(ask, &q)
	names := q.arg(ask.Maps)
	from := q.from(ask.Which, at)
	sql := "SELECT " + strings.Join(append(by, "map.name", "entry.key", "sum("+number("entry.value")+" * stands_for)"), ", ") + from + `
		CROSS JOIN LATERAL unnest(` + names + `::text[]) AS map (name)
		CROSS JOIN LATERAL jsonb_each(CASE WHEN jsonb_typeof(detail -> map.name) = 'object' THEN detail -> map.name END) AS entry
		` + grouped(len(by)+2)
	rows, err := tx.Query(ctx, sql, q.args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var of row
		var name, key string
		var sum *float64
		if err := rows.Scan(append(into(&of), &name, &key, &sum)...); err != nil {
			return err
		}
		if total := all[of.key()]; total != nil && sum != nil {
			total.Maps[name].Sums[key] = *sum
		}
	}
	return rows.Err()
}

func grouped(by int) string {
	if by == 0 {
		return ""
	}
	var places []string
	for i := range by {
		places = append(places, strconv.Itoa(i+1))
	}
	return " GROUP BY " + strings.Join(places, ", ")
}

// sorted puts the ones with the most points first, or goes by time.
func sorted(ask contract.AskTotals, all map[string]*row) []contract.Total {
	rows := slices.SortedFunc(maps.Values(all), func(a, b *row) int {
		return cmp.Or(cmp.Compare(a.slice, b.slice), cmp.Compare(b.OK+b.Refused+b.Failed, a.OK+a.Refused+a.Failed), cmp.Compare(a.key(), b.key()))
	})
	out := make([]contract.Total, 0, len(rows))
	for _, of := range rows {
		if ask.Slice > 0 {
			at := time.Unix(of.slice*int64(ask.Slice), 0).UTC()
			of.At = &at
		}
		if len(ask.ByLabels) > 0 {
			of.Total.Labels = map[string]string{}
			for i, label := range ask.ByLabels {
				of.Total.Labels[label] = of.labels[i]
			}
		}
		out = append(out, of.Total)
	}
	return out
}

// histogram is a few daily totals' sizes in one.
type histogram struct {
	values  int64
	sum     float64
	longest *float64
	buckets map[string]int64
}

func (h *histogram) add(values int64, sum float64, longest *float64, raw []byte) error {
	var buckets map[string]int64
	if err := json.Unmarshal(raw, &buckets); err != nil {
		return fmt.Errorf("a day's sizes: %w", err)
	}
	if h.buckets == nil {
		h.buckets = map[string]int64{}
	}
	for b, n := range buckets {
		h.buckets[b] += n
	}
	h.values += values
	h.sum += sum
	if longest != nil && (h.longest == nil || *longest > *h.longest) {
		h.longest = longest
	}
	return nil
}

func (h *histogram) mean() *float64 {
	if h.values == 0 {
		return nil
	}
	mean := h.sum / float64(h.values)
	return &mean
}

// at is the size that such a share of them are at or under. A bucket stands for the middle of it, which can be past the largest in it.
func (h *histogram) at(share float64) *float64 {
	size, any := store.Percentile(h.buckets, share)
	if !any {
		return nil
	}
	if h.longest != nil {
		size = math.Min(size, *h.longest)
	}
	return &size
}

func fromDays(ctx context.Context, tx pgx.Tx, ask contract.AskTotals) ([]contract.Total, error) {
	rows, err := tx.Query(ctx, `
		SELECT day, service, metric, subject, ok, refused, failed, "values", total, longest, buckets FROM ops.metric_days
		WHERE day BETWEEN $1::text::date AND $2::text::date
		  AND (cardinality($3::text[]) = 0 OR service = ANY ($3)) AND (cardinality($4::text[]) = 0 OR metric = ANY ($4))
		  AND ($5 = '' OR subject = $5)`, days(ask.Which)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all, sizes := map[string]*row{}, map[string]*histogram{}
	for rows.Next() {
		var day time.Time
		var service, metric, subject string
		var ok, refused, failed, values int64
		var sum float64
		var longest *float64
		var raw []byte
		if err := rows.Scan(&day, &service, &metric, &subject, &ok, &refused, &failed, &values, &sum, &longest, &raw); err != nil {
			return nil, err
		}
		total := func(went contract.Outcome) (*row, string) {
			of := &row{}
			if apart(ask, contract.ByService) {
				of.Service = service
			}
			if apart(ask, contract.ByMetric) {
				of.Metric = metric
			}
			if apart(ask, contract.BySubject) {
				of.Subject = subject
			}
			if apart(ask, contract.ByOutcome) {
				of.Outcome = went
			}
			if ask.Slice > 0 {
				of.slice = day.Unix() / int64(ask.Slice)
			}
			key := of.key()
			if all[key] == nil {
				all[key], sizes[key] = of, &histogram{}
			}
			all[key].LastDay = max(all[key].LastDay, dayOf(day))
			return all[key], key
		}
		if !byOutcome(ask) {
			of, key := total("")
			of.OK, of.Refused, of.Failed = of.OK+ok, of.Refused+refused, of.Failed+failed
			if err := sizes[key].add(values, sum, longest, raw); err != nil {
				return nil, err
			}
			continue
		}
		for went, times := range map[contract.Outcome]int64{contract.OK: ok, contract.Refused: refused, contract.Failed: failed} {
			if times == 0 || (len(ask.Outcomes) > 0 && !slices.Contains(ask.Outcomes, went)) {
				continue
			}
			of, _ := total(went)
			switch went {
			case contract.OK:
				of.OK += times
			case contract.Refused:
				of.Refused += times
			default:
				of.Failed += times
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(all) > mostTotals {
		return nil, ErrTooMany
	}
	for key, of := range all {
		h := sizes[key]
		of.Mean, of.Longest = h.mean(), h.longest
		of.P50, of.P75, of.P95, of.P99 = h.at(0.5), h.at(0.75), h.at(0.95), h.at(0.99)
	}
	return sorted(ask, all), nil
}
