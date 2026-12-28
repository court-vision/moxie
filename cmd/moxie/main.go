// Command moxie is the metrics proxy: every service pushes what it measures here, and this saves it, checks its rules and
// says when something is wrong. `moxie contract` writes what the others may send it, for the type registry.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rs/zerolog"

	"github.com/court-vision/moxie/clients/go/metrics"
	"github.com/court-vision/moxie/internal/jobs"
	"github.com/court-vision/moxie/internal/notify"
	"github.com/court-vision/moxie/internal/reads"
	"github.com/court-vision/moxie/internal/serve"
	"github.com/court-vision/moxie/internal/store"
)

func main() {
	if len(os.Args) > 1 {
		if os.Args[1] != "contract" {
			fail("moxie takes no argument but `contract`")
		}
		if err := writeContract(); err != nil {
			fail(err.Error())
		}
		return
	}
	cfg, err := read(os.Getenv)
	if err != nil {
		fail("Configuration error: " + err.Error())
	}
	if err := run(cfg); err != nil {
		fail(err.Error())
	}
}

func fail(why string) {
	fmt.Fprintln(os.Stderr, why)
	os.Exit(1)
}

func writeContract() error {
	api := (&serve.Server{}).API(http.NewServeMux())
	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	out.SetEscapeHTML(false)
	return out.Encode(api.OpenAPI())
}

type config struct {
	port, databaseURL, token  string
	notifierURL, notifierAuth string
	owners                    []int
	page                      string
	level                     zerolog.Level
}

func read(env func(string) string) (config, error) {
	cfg := config{
		port: env("PORT"), databaseURL: env("DATABASE_URL"), token: env("METRICS_TOKEN"),
		notifierURL: env("NOTIFIER_URL"), notifierAuth: env("NOTIFIER_TOKEN"), page: env("ALERT_PAGE_URL"),
	}
	if cfg.port == "" {
		cfg.port = "8085"
	}
	for name, value := range map[string]string{"DATABASE_URL": cfg.databaseURL, "METRICS_TOKEN": cfg.token} {
		if value == "" {
			return cfg, errors.New(name + " is not set")
		}
	}
	if (cfg.notifierURL == "") != (cfg.notifierAuth == "") {
		return cfg, errors.New("NOTIFIER_URL and NOTIFIER_TOKEN go together")
	}
	for _, id := range strings.FieldsFunc(env("ALERT_USER_IDS"), func(r rune) bool { return r == ',' || r == ' ' }) {
		n, err := strconv.Atoi(id)
		if err != nil {
			return cfg, errors.New("ALERT_USER_IDS is not a list of numbers")
		}
		cfg.owners = append(cfg.owners, n)
	}
	cfg.level = zerolog.InfoLevel
	if said := env("LOG_LEVEL"); said != "" {
		level, err := zerolog.ParseLevel(strings.ToLower(said))
		if err != nil {
			return cfg, errors.New("LOG_LEVEL is not a level")
		}
		cfg.level = level
	}
	return cfg, nil
}

func run(cfg config) error {
	log := zerolog.New(os.Stdout).Level(cfg.level).With().Timestamp().Str("service", "moxie").Logger()
	stopped, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	db, err := store.Open(context.Background(), cfg.databaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	answers, err := reads.Open(cfg.databaseURL)
	if err != nil {
		return err
	}
	defer answers.Close()

	var sender notify.Sender
	if cfg.notifierURL != "" {
		sender = notify.Service{URL: cfg.notifierURL, Token: cfg.notifierAuth, Client: &http.Client{}}
	}
	if sender == nil || len(cfg.owners) == 0 {
		log.Warn().Msg("alerts are kept and sent to nobody: NOTIFIER_URL or ALERT_USER_IDS is not set")
	}
	teller := &notify.Teller{Alerts: db, Sender: sender, Owners: cfg.owners, Page: cfg.page, Log: log, Waits: notify.DefaultWaits}
	changed := func() { teller.Wake(stopped) }
	server := &serve.Server{
		Store: db, Token: cfg.token, Log: log, Changed: changed, Reads: answers,
		Jobs:   jobs.Jobs{Store: db, Sender: sender, Owners: cfg.owners, Page: cfg.page, Log: log, Now: time.Now, Changed: changed},
		Outage: &serve.Outage{Sender: sender, Owners: cfg.owners, Page: cfg.page, Log: log, After: 45 * time.Second, Now: time.Now},
	}
	srv := &http.Server{
		Addr: ":" + cfg.port, Handler: server.Handler(),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 90 * time.Second, IdleTimeout: 2 * time.Minute,
	}
	teller.Wake(stopped) // what the last build didn't get to

	ended := make(chan error, 1)
	go func() { ended <- srv.ListenAndServe() }()
	log.Info().Str("port", cfg.port).Int("owners", len(cfg.owners)).Msg("moxie starting")
	// What it measures of itself comes in like anybody's
	metrics.Start(metrics.Settings{
		Service: "moxie", URL: "http://127.0.0.1:" + cfg.port, Token: cfg.token, Log: slog.New(zerolog.NewSlogHandler(log))})
	select {
	case err := <-ended:
		stop() // the teller lets go of its connection, which closing the database waits for
		return err
	case <-stopped.Done():
	}
	metrics.Stop(2 * time.Second) // while there is still somebody to take it
	// The batches that are being saved get to finish. What isn't told yet is told by the next build.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = srv.Shutdown(ctx)
	teller.Wait()
	log.Info().Msg("moxie stopped")
	return err
}
