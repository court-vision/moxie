// Package reads answers what the four metrics tables say: the last day of everything, what is measured, points added up, and the
// points themselves. It changes nothing, and it asks about no other table.
//
// A month of points is hundreds of megabytes, on the database that the app answers from. On 2026-12-28 one page that read them all
// left the app without a database for half a minute. So these reads have one connection, one after the other. A window of days is
// read from the daily totals, unless there are few enough points in it. And whatever still takes too long is cut off.
package reads

import (
	"context"
	"errors"
	"fmt"
	"math"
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
	// of that one day would be.
	atMost = 10_000
	// aDay has an hour to spare, for one that isn't quite now.
	aDay       = 25 * time.Hour
	mostTotals = 5_000
	cutOff     = 5 * time.Second // for each query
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

// from is the points at those places, as `point`. They are looked up one place after the other, which is what OFFSET 0 is for:
// asked for all the days and all the subjects at once, Postgres would read a busy subject on every day because it failed on one.
func (q *query) from(w contract.Which, at []place, order string) string {
	var on []time.Time
	var services, metrics, subjects []string
	for _, p := range at {
		on, services = append(on, p.Day), append(services, p.Service)
		metrics, subjects = append(metrics, p.Metric), append(subjects, p.Subject)
	}
	also := ""
	if len(w.Outcomes) > 0 {
		also += " AND outcome = ANY (" + q.arg(words(w.Outcomes)) + "::text[])"
	}
	if len(w.Labels) > 0 {
		also += " AND labels @> " + q.arg(w.Labels) + "::jsonb"
	}
	if order == "" {
		order = "OFFSET 0"
	}
	return fmt.Sprintf(`
		FROM unnest(%s::date[], %s::text[], %s::text[], %s::text[]) AS there (day, service, metric, subject)
		CROSS JOIN LATERAL (
			SELECT id, at, outcome, value, stands_for, labels, why, detail FROM ops.metric_points AS p
			WHERE p.day = there.day AND p.service = there.service AND p.metric = there.metric AND p.subject = there.subject
			  AND at >= %s AND at < %s%s
			%s
		) AS point`, q.arg(on), q.arg(services), q.arg(metrics), q.arg(subjects), q.arg(w.Since), q.arg(*w.Until), also, order)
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
		enough := int64(ask.Limit)
		if ask.Order == contract.Slowest || ask.Each {
			enough = 0
		}
		there := newest(ask.Which, all, enough)
		if found.Points, err = r.points(ctx, tx, ask, there); err != nil {
			return err
		}
		if more := newest(ask.Which, all, 0); len(found.Points) < ask.Limit && len(more) > len(there) {
			// The totals count what the points stand for, and know no label: days that seem to hold enough may not
			there = more
			if found.Points, err = r.points(ctx, tx, ask, there); err != nil {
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

func (r *Reader) points(ctx context.Context, tx pgx.Tx, ask contract.AskPoints, there []place) ([]contract.Kept, error) {
	order, one := "at DESC, id", ""
	if ask.Order == contract.Slowest {
		order = "value DESC NULLS LAST, at DESC"
	}
	first, limit := order, ask.Limit // of a day of a subject
	if ask.Each {
		first, limit, one = "at DESC, id", 1, "DISTINCT ON (there.service, there.metric, there.subject) "
	}
	var q query
	from := q.from(ask.Which, there, fmt.Sprintf("ORDER BY %s LIMIT %d", first, limit))
	sql := `SELECT ` + one + `id, at, there.service, there.metric, there.subject, outcome, value, stands_for, labels, coalesce(why, '') AS why, detail` + from
	if ask.Each {
		sql = `SELECT * FROM (` + sql + ` ORDER BY there.service, there.metric, there.subject, at DESC) AS each`
	}
	rows, err := tx.Query(ctx, sql+fmt.Sprintf(` ORDER BY %s LIMIT %d`, order, ask.Limit), q.args...)
	if err != nil {
		return nil, err
	}
	return pgx.AppendRows([]contract.Kept{}, rows, pgx.RowToStructByPos[contract.Kept])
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
