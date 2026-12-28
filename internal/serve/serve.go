// Package serve is what the other services call.
package serve

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/rules"
	"github.com/court-vision/moxie/internal/store"
)

const (
	maxBody  = 8 << 20 // unpacked: 5,000 points are about 2 MB
	saveTime = 15 * time.Second
	jobTime  = 75 * time.Second // the morning's email may wait for the notification service
	pingTime = 3 * time.Second
	lookTime = 5 * time.Second // less than a stop waits for
)

// What a sender is told to do. A sender starts out with the same, for when it can't ask.
const (
	gatherMS = 5000
	full     = 500
	hold     = 5000
)

type Store interface {
	Take(ctx context.Context, batch contract.Points) (store.Took, error)
	Declare(ctx context.Context, said contract.Metrics) (map[string]float64, error)
	Ping(ctx context.Context) error
}

// Jobs is the work that comes round by the calendar.
type Jobs interface {
	Timers() []contract.Timer
	Run(ctx context.Context, job contract.Job) (contract.JobDone, error)
}

type Server struct {
	Store  Store
	Jobs   Jobs
	Outage *Outage
	// Changed is called when an alert opened or closed.
	Changed func()
	// Look is called after every health check that went well: they come round by themselves, and nothing here does.
	Look  func(context.Context)
	Token string
	Log   zerolog.Logger
}

type (
	takeIn  struct{ Body contract.Points }
	takeOut struct{ Body contract.PointsTaken }
	sayIn   struct{ Body contract.Metrics }
	sayOut  struct{ Body contract.MetricsKnown }
	dueOut  struct{ Body contract.Timers }
	jobIn   struct {
		Job contract.Job `path:"job"`
	}
	jobOut struct{ Body contract.JobDone }
)

// API is every call another service makes, on mux.
func (s *Server) API(mux *http.ServeMux) huma.API {
	huma.DefaultArrayNullable = false
	cfg := huma.DefaultConfig("metrics proxy", "1")
	cfg.Info.Description = "Takes what every service measures, keeps it, and says when something is wrong."
	cfg.CreateHooks = nil // no $schema in the answers
	cfg.DocsPath, cfg.OpenAPIPath, cfg.SchemasPath = "", "", ""
	// A newer sender may say more than this build knows of
	cfg.AllowAdditionalPropertiesByDefault = true
	cfg.Components.SecuritySchemes = map[string]*huma.SecurityScheme{"token": {Type: "http", Scheme: "bearer"}}
	cfg.Security = []map[string][]string{{"token": {}}}
	api := humago.New(mux, cfg)

	huma.Register(api, huma.Operation{
		OperationID: "take_points", Method: http.MethodPost, Path: "/v1/points", MaxBodyBytes: maxBody,
		Summary: "Here are some points. They are saved once this answers.",
	}, s.take)
	huma.Register(api, huma.Operation{
		OperationID: "know_metrics", Method: http.MethodPost, Path: "/v1/metrics", MaxBodyBytes: maxBody,
		Summary: "Here is what I measure, and when it is a problem.",
	}, s.know)
	huma.Register(api, huma.Operation{
		OperationID: "read_timers", Method: http.MethodPost, Path: "/v1/timers",
		Summary: "When is each of your jobs due? For whoever keeps the calendar.",
	}, s.timers)
	huma.Register(api, huma.Operation{
		OperationID: "run_job", Method: http.MethodPost, Path: "/v1/jobs/{job}",
		Summary: "This job is due. It has run once this answers.",
	}, s.job)
	return api
}

// Handler is the whole server: the calls behind the token, and the health check in front of it.
func (s *Server) Handler() http.Handler {
	calls := http.NewServeMux()
	s.API(calls)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.health)
	mux.Handle("/v1/", s.guard(unpacked(calls)))
	return mux
}

func (s *Server) take(ctx context.Context, in *takeIn) (*takeOut, error) {
	ctx, cancel := context.WithTimeout(ctx, saveTime)
	defer cancel()
	took, err := s.Store.Take(ctx, in.Body)
	if err != nil {
		return nil, s.failed(err, in.Body.Service, "points_not_saved")
	}
	s.Outage.Over()
	if took.Changed {
		s.Changed()
	}
	if took.LeftOut > 0 {
		s.Log.Warn().Str("from", in.Body.Service).Int("points", took.LeftOut).Msg("points_left_out")
	}
	return &takeOut{contract.PointsTaken{Saved: took.Saved, Known: took.Known, LeftOut: took.LeftOut, Unsaid: took.Unsaid, Pace: pace(took.Shares)}}, nil
}

func (s *Server) know(ctx context.Context, in *sayIn) (*sayOut, error) {
	seen := map[string]bool{}
	for _, m := range in.Body.Metrics {
		if seen[m.Name] {
			return nil, huma.Error422UnprocessableEntity(m.Name + " is there twice")
		}
		seen[m.Name] = true
		if clash := rules.Clash(m.Rules); clash != "" {
			return nil, huma.Error422UnprocessableEntity(m.Name + ": " + clash)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, saveTime)
	defer cancel()
	shares, err := s.Store.Declare(ctx, in.Body)
	if err != nil {
		return nil, s.failed(err, in.Body.Service, "metrics_not_saved")
	}
	s.Outage.Over()
	s.Log.Info().Str("from", in.Body.Service).Int("metrics", len(in.Body.Metrics)).Msg("metrics_known")
	return &sayOut{contract.MetricsKnown{Pace: pace(shares)}}, nil
}

func (s *Server) timers(context.Context, *struct{}) (*dueOut, error) {
	return &dueOut{contract.Timers{Timers: s.Jobs.Timers()}}, nil
}

func (s *Server) job(ctx context.Context, in *jobIn) (*jobOut, error) {
	ctx, cancel := context.WithTimeout(ctx, jobTime)
	defer cancel()
	done, err := s.Jobs.Run(ctx, in.Job)
	if err != nil {
		s.Log.Error().Err(err).Str("job", string(in.Job)).Msg("job_failed")
		return nil, huma.Error503ServiceUnavailable("not done, ask again")
	}
	return &jobOut{done}, nil
}

func pace(shares map[string]float64) contract.Pace {
	return contract.Pace{GatherMS: gatherMS, Full: full, Hold: hold, Shares: shares}
}

// failed says whether the sender should hold on to what it sent. It should, unless the database refuses the data
// itself: then every try would end the same, and nothing after it would ever be sent.
func (s *Server) failed(err error, from, event string) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && (strings.HasPrefix(pg.Code, "22") || strings.HasPrefix(pg.Code, "23")) {
		s.Log.Error().Err(err).Str("from", from).Msg("data_refused")
		return huma.Error422UnprocessableEntity("the database can't keep this")
	}
	s.Log.Error().Err(err).Str("from", from).Msg(event)
	s.Outage.On(err)
	return huma.Error503ServiceUnavailable("not saved, send it again")
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), pingTime)
	defer cancel()
	w.Header().Set("Content-Type", "application/json")
	if err := s.Store.Ping(ctx); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"status":"error","database":"unreachable"}`)
		return
	}
	const well = `{"status":"ok","database":"ok"}`
	w.Header().Set("Content-Length", strconv.Itoa(len(well))) // so that whoever asked knows that it is all there
	_, _ = io.WriteString(w, well)
	_ = http.NewResponseController(w).Flush()

	// They have their answer, and neither wait for this nor end it by going away
	ctx, done := context.WithTimeout(context.WithoutCancel(r.Context()), lookTime)
	defer done()
	s.Look(ctx)
}

func (s *Server) guard(next http.Handler) http.Handler {
	want := sha256.Sum256([]byte("Bearer " + s.Token))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		if s.Token == "" || subtle.ConstantTimeCompare(want[:], got[:]) != 1 {
			http.Error(w, `{"title":"Unauthorized","status":401}`, http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// unpacked opens a compressed body. How much comes out of it is bounded by each call's own limit.
func unpacked(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Encoding") == "gzip" {
			zr, err := gzip.NewReader(r.Body)
			if err != nil {
				http.Error(w, `{"title":"Bad Request","status":400,"detail":"not gzip"}`, http.StatusBadRequest)
				return
			}
			defer zr.Close()
			r.Body = zr
			r.ContentLength = -1
			r.Header.Del("Content-Encoding")
		}
		next.ServeHTTP(w, r)
	})
}
