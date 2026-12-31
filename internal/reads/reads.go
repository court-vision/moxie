// Package reads answers what the four metrics tables say: the last day of everything, what is measured, points added up, and the
// points themselves. It changes nothing, and it asks about no other table.
//
// A month of points is hundreds of megabytes, on the database that the app answers from. On 2026-12-28 one page that read them all
// left the app without a database for half a minute. So these reads have one connection, one after the other. A window of days is
// read from the daily totals, unless there are few enough points in it. And whatever still takes too long is cut off.
package reads

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/store"
)

const (
	// atMost is how many points are read for a window that is longer than a day. Its last day is read whole all the same, as a window
	// of that one day would be. From a disk that nobody read these days from lately, so many take some four seconds.
	atMost = 5_000
	// aDay has an hour to spare, for one that isn't quite now.
	aDay = 25 * time.Hour
	// few is atMost for a question that the daily totals answer as well: more points than that only cost time.
	few        = 500
	mostTotals = 5_000
	cutOff     = 5 * time.Second // for each query
	// atOnce is how many pieces of the disk are asked for at the same time. One after the other, days that nobody read lately come in
	// at some 150 points a second. Many more than this would take the disk from everybody else.
	atOnce = 16
)

// ErrTooSlow says that a read was stopped.
var ErrTooSlow = errors.New("that was too much to read at once, so it was stopped: ask for a shorter time")

// ErrTooMany says that an answer would be too long.
var ErrTooMany = fmt.Errorf("that is more than %d different ones: ask for fewer", mostTotals)

// ErrNoTime says that the window is none.
var ErrNoTime = errors.New("until has to be later than since")

type Reader struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

func Open(url string) (*Reader, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, errors.New("DATABASE_URL can't be read") // the error itself may quote the password
	}
	cfg.MaxConns = 1
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	for name, value := range map[string]string{
		"default_transaction_read_only": "on",
		"statement_timeout":             strconv.FormatInt(cutOff.Milliseconds(), 10),
		"jit":                           "off", // compiling them takes longer than it saves
		"effective_io_concurrency":      strconv.Itoa(atOnce),
	} {
		cfg.ConnConfig.RuntimeParams[name] = value
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg) // connects when it is first asked
	if err != nil {
		return nil, err
	}
	return &Reader{pool: pool, now: time.Now}, nil
}

func (r *Reader) Close() { r.pool.Close() }

// snapshot is one moment for all the queries of an answer.
func (r *Reader) snapshot(ctx context.Context, read func(pgx.Tx) error) error {
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, read)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "57014" {
		return ErrTooSlow
	}
	return err
}

// place is a day of a subject. The daily totals say how many points it has, so that nobody has to look for them.
type place struct {
	Day                      time.Time
	Service, Metric, Subject string
	Points, Wanted           int64 // all of them, and those that ended as asked
}

// places are where the points are, the newest day first.
func places(ctx context.Context, tx pgx.Tx, w contract.Which) ([]place, error) {
	rows, err := tx.Query(ctx, `
		SELECT day, service, metric, subject, points, wanted
		FROM ops.metric_days
		CROSS JOIN LATERAL (SELECT CASE WHEN cardinality($6::text[]) = 0 THEN points ELSE
			CASE WHEN 'ok' = ANY ($6) THEN ok ELSE 0 END + CASE WHEN 'refused' = ANY ($6) THEN refused ELSE 0 END
			+ CASE WHEN 'failed' = ANY ($6) THEN failed ELSE 0 END END AS wanted) AS of
		WHERE day BETWEEN $1::text::date AND $2::text::date AND wanted > 0
		  AND (cardinality($3::text[]) = 0 OR service = ANY ($3)) AND (cardinality($4::text[]) = 0 OR metric = ANY ($4))
		  AND ($5 = '' OR subject = $5)
		ORDER BY day DESC, service, metric, subject`, append(days(w), words(w.Outcomes))...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[place])
}

// days are the first five arguments of a query of the daily totals.
func days(w contract.Which) []any {
	return []any{dayOf(w.Since), dayOf(w.Until.Add(-1)), some(w.Services), some(w.Metrics), w.Subject}
}

// query puts one together with its arguments.
type query struct{ args []any }

func (q *query) arg(v any) string {
	q.args = append(q.args, v)
	return "$" + strconv.Itoa(len(q.args))
}

// readInBlocks has the queries after it, in this snapshot, read the disk in the order it lies in and ahead of themselves. It is for the ones
// that need every point at their places. The way of an index, which Postgres likes better as it knows nothing of the disk, fetches one
// point, waits for it, and then fetches the next.
func readInBlocks(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SET LOCAL enable_indexscan = off`)
	return err
}

// from is the points at those places, as `point`. A lookup is for a day of a metric, and only for the subjects that the day has a place
// for: asked for all the days and all the subjects at once, Postgres would read a busy subject on every day because it failed on one.
// OFFSET 0 is what keeps the lookups apart.
func (q *query) from(w contract.Which, at []place) string {
	return `
		FROM (SELECT day, service, metric, array_agg(subject) AS subjects` + q.there(at) + ` GROUP BY day, service, metric) AS there` +
		q.lookup(w, "p.subject = ANY (there.subjects)", "OFFSET 0")
}

// first is as many points as that of each place by itself, as `point`: with the newest first they come right out of the index.
func (q *query) first(w contract.Which, at []place, order string, limit int) string {
	return q.there(at) + q.lookup(w, "p.subject = there.subject", fmt.Sprintf("ORDER BY %s LIMIT %d", order, limit))
}

func (q *query) there(at []place) string {
	var on []time.Time
	var services, metrics, subjects []string
	for _, p := range at {
		on, services = append(on, p.Day), append(services, p.Service)
		metrics, subjects = append(metrics, p.Metric), append(subjects, p.Subject)
	}
	return fmt.Sprintf(`
		FROM unnest(%s::date[], %s::text[], %s::text[], %s::text[]) AS there (day, service, metric, subject)`,
		q.arg(on), q.arg(services), q.arg(metrics), q.arg(subjects))
}

func (q *query) lookup(w contract.Which, subject, end string) string {
	also := ""
	if len(w.Outcomes) > 0 {
		also += " AND outcome = ANY (" + q.arg(words(w.Outcomes)) + "::text[])"
	}
	if len(w.Labels) > 0 {
		also += " AND labels @> " + q.arg(w.Labels) + "::jsonb"
	}
	return fmt.Sprintf(`
		CROSS JOIN LATERAL (
			SELECT id, at, p.subject, outcome, value, stands_for, labels, why, detail FROM ops.metric_points AS p
			WHERE p.day = there.day AND p.service = there.service AND p.metric = there.metric AND %s
			  AND at >= %s AND at < %s%s
			%s
		) AS point`, subject, q.arg(w.Since), q.arg(*w.Until), also, end)
}

// Points answers with the points themselves. The newest are looked for from the last day back, and no further than is needed.
func (r *Reader) Points(ctx context.Context, ask contract.AskPoints) (contract.PointsKept, error) {
	which, err := r.ends(ask.Which)
	if err != nil {
		return contract.PointsKept{}, err
	}
	ask.Which = r.kept(which)
	found := contract.PointsKept{Since: ask.Since, Until: *ask.Until}
	err = r.snapshot(ctx, func(tx pgx.Tx) error {
		all, err := places(ctx, tx, ask.Which)
		if err != nil {
			return err
		}
		if ask.Each {
			found.Points, err = newestOfEach(ctx, tx, ask, all)
			return err
		}
		enough := int64(ask.Limit)
		if ask.Order == contract.Slowest {
			enough = 0
		}
		there := newest(ask.Which, all, enough)
		// Said once: a second look is for more days of what the first one found too little of
		inBlocks := ask.Order == contract.Slowest || rare(ask.Which, there)
		if inBlocks {
			if err := readInBlocks(ctx, tx); err != nil {
				return err
			}
		}
		if found.Points, err = r.points(ctx, tx, ask, there, inBlocks); err != nil {
			return err
		}
		if more := newest(ask.Which, all, 0); len(found.Points) < ask.Limit && len(more) > len(there) {
			// The totals count what the points stand for, and know no label: days that seem to hold enough may not
			there = more
			if found.Points, err = r.points(ctx, tx, ask, there, inBlocks); err != nil {
				return err
			}
		}
		if len(there) < len(all) && (enough == 0 || len(found.Points) < ask.Limit) {
			found.Since = there[len(there)-1].Day
		}
		return nil
	})
	return found, err
}

// newest are the places of the newest days: as many as it takes to have `enough` (0: all of them), and for a longer window than a day
// no more than hold what may be read. The last day of them all always counts.
func newest(w contract.Which, all []place, enough int64) []place {
	most := int64(atMost)
	if w.Until.Sub(w.Since) <= aDay {
		most = math.MaxInt64
	}
	var read, found int64
	for first := 0; first < len(all); {
		next := first
		var points int64
		for next < len(all) && all[next].Day.Equal(all[first].Day) {
			points += all[next].Points
			next++
		}
		if first > 0 && (read+points > most || (enough > 0 && found >= enough)) {
			return all[:first]
		}
		read += points
		for _, p := range all[first:next] {
			found += p.Wanted
		}
		first = next
	}
	return all
}

const (
	newestFirst = "at DESC, id"
	keptColumns = "id, at, there.service, there.metric, point.subject, outcome, value, stands_for, labels, coalesce(why, '') AS why, detail"
)

func (r *Reader) points(ctx context.Context, tx pgx.Tx, ask contract.AskPoints, there []place, all bool) ([]contract.Kept, error) {
	order := newestFirst
	if ask.Order == contract.Slowest {
		order = "value DESC NULLS LAST, at DESC"
	}
	var q query
	sql := "SELECT " + keptColumns
	if all {
		sql += q.from(ask.Which, there)
	} else {
		sql += q.first(ask.Which, there, order, ask.Limit)
	}
	rows, err := tx.Query(ctx, sql+fmt.Sprintf(" ORDER BY %s LIMIT %d", order, ask.Limit), q.args...)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]contract.Kept{}, rows, pgx.RowToStructByPos[contract.Kept])
}

// newestOfEach is one point of each subject, however busy it is: the newest of its last day. Only where that day has none that was
// asked for, because of a label or of where the window begins or ends, is the day before it looked at.
func newestOfEach(ctx context.Context, tx pgx.Tx, ask contract.AskPoints, all []place) ([]contract.Kept, error) {
	type subject struct{ service, metric, name string }
	found, has := []contract.Kept{}, map[subject]bool{}
	for left := all; len(left) > 0; {
		var now, before []place
		asked := map[subject]bool{}
		for _, p := range left {
			of := subject{p.Service, p.Metric, p.Subject}
			switch {
			case has[of]:
			case asked[of]:
				before = append(before, p)
			default:
				now, asked[of] = append(now, p), true
			}
		}
		if len(now) == 0 {
			break
		}
		var q query
		rows, err := tx.Query(ctx, "SELECT "+keptColumns+q.first(ask.Which, now, newestFirst, 1), q.args...)
		if err != nil {
			return nil, err
		}
		from := len(found)
		if found, err = pgx.AppendRows(found, rows, pgx.RowToStructByPos[contract.Kept]); err != nil {
			return nil, err
		}
		for _, p := range found[from:] {
			has[subject{p.Service, p.Metric, p.Subject}] = true
		}
		left = before
	}
	slices.SortFunc(found, func(a, b contract.Kept) int {
		if ask.Order == contract.Slowest {
			return cmp.Or(cmp.Compare(size(b), size(a)), b.At.Compare(a.At))
		}
		return cmp.Or(b.At.Compare(a.At), bytes.Compare(a.ID[:], b.ID[:]))
	})
	return found[:min(len(found), ask.Limit)], nil
}

// size is a point's value, and less than any for one that has none.
func size(p contract.Kept) float64 {
	if p.Value == nil {
		return math.Inf(-1)
	}
	return *p.Value
}

// rare says that most of the points at those places aren't asked for, so that even the newest few take a look at a lot of them.
func rare(w contract.Which, at []place) bool {
	var points, wanted int64
	for _, p := range at {
		points, wanted = points+p.Points, wanted+p.Wanted
	}
	return len(w.Labels) > 0 || wanted*10 < points
}

// ends says up to when, if the question doesn't.
func (r *Reader) ends(w contract.Which) (contract.Which, error) {
	if w.Until == nil {
		now := r.now()
		w.Until = &now
	}
	if !w.Since.Before(*w.Until) {
		return w, ErrNoTime
	}
	return w, nil
}

// kept leaves out the days whose points are gone, which can be all of them.
func (r *Reader) kept(w contract.Which) contract.Which {
	if first := midnight(r.now().Add(-store.Kept)); w.Since.Before(first) {
		w.Since = first
		if first.After(*w.Until) {
			w.Since = *w.Until
		}
	}
	return w
}

func midnight(at time.Time) time.Time { return at.UTC().Truncate(24 * time.Hour) }
func dayOf(at time.Time) string       { return at.UTC().Format(time.DateOnly) }

// some is a list that Postgres sees as empty, never as NULL.
func some(list []string) []string { return append([]string{}, list...) }

func words(outcomes []contract.Outcome) []string {
	out := []string{}
	for _, o := range outcomes {
		out = append(out, string(o))
	}
	return out
}
