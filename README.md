# moxie

A metrics proxy: every service pushes what it measures here, and this keeps it, checks its rules and says when something is
wrong. One small Go service, and a client for each language that has something to say.

It knows nothing of what it is told about. What a metric means, when it is a problem and what to do then are written in the
code that sends it, beside the code they are about:

```python
from metrics_client import check, in_a_row, metric

MOVES = metric("espn.move", "A move we sent to ESPN", subject="source", unit="ms", alert=in_a_row(
    3, across="team", level="critical", title="ESPN isn't taking our moves",
    do="ESPN may have changed its write API. Check one move by hand."))

MOVES.ok(source="pickup", team=25)
MOVES.refused("roster is full", source="pickup", team=25)      # a normal no, which no rule counts
MOVES.failed("ESPN gave no reason", source="pickup", team=25)

with MOVES.timed(source="pickup", team=25, refused=RosterFull):    # or this: it times the move and sees how it ended
    espn.send(move)

PRICES = check("board.prices", "A board has enough prices", subject="board", level="warning",
               do="The morning build stored a short board. See the Model page.")

PRICES(len(prices) > 300, board="points", saw=len(prices))
```

**A metric describes, it never decides.** The only thing that may act on one is an alert. So a point may be dropped, come late
or be cleaned up, and nothing else in the app does anything differently. Code that needs to read something back to decide
needs a table of its own.

| Where | What |
| --- | --- |
| `cmd/moxie` | The service. `moxie contract` writes what others may send it |
| `internal/contract` | Those messages, and the only place they are written |
| `internal/store` | The four tables: points, daily totals, alerts, and what each service measures |
| `internal/reads` | What it answers about them. It can only read |
| `internal/rules` | Whether a metric is a problem, from its latest points. The clients decide nothing |
| `internal/notify` | Telling people, through the notification service |
| `internal/jobs` | What comes round by the calendar: the morning's email, the clean-up, and the look for what has gone silent |
| `internal/serve` | The calls, and the notice when nothing can be saved |
| `clients/python`, `clients/go`, `clients/rust` | The client, in each language |
| `clients/cases` | What every client does: one list of cases for all of them |

## What it is asked

Every call has `Authorization: Bearer $METRICS_TOKEN`, plain or gzipped. Two are for whatever measures something:

- `POST /v1/metrics`: here is what I measure, and when it is a problem. A service says so when it starts, so a rule stays
  beside its code, and a metric that has never fired is known all the same.
- `POST /v1/points`: here is what happened. They are saved once it answers. Each point has an id of the sender's, so a batch
  that is sent twice is kept once.

Their answers say how to send from then on: how long to gather, how many make a batch that doesn't wait, how many to hold
while nothing takes them, and what share of a busy metric's successes to send (one with a rule sends them all, since a success
is what ends a run of failures). So pacing every service is a change here.

Two are for the calendar. Nothing here waits for a time of day, so something that does has to call them (for us that is
[gofer](https://github.com/court-vision/gofer)):

- `POST /v1/timers`: when is each job due?
- `POST /v1/jobs/{job}`: it is time. The answer says what came of it, and when it comes round again. `metrics-morning` sends the
  morning's email at 7:10 AM in New York, and `metrics-clean-up` lets go of old points at 5 AM. `metrics-silence` has no hour of
  its own: it is due when the first thing that may not be silent can have been so for too long, and it isn't among the timers
  while nothing has a rule for that. A job that runs twice does no harm.

Four are for a page that shows what is going on (for us that is the ops dashboard, whose own service passes them on). With them
nobody else has to know the tables:

- `POST /v1/read/now`: the last 24 hours of everything, hour by hour, and what is wrong at this moment.
- `POST /v1/read/metrics`: what is measured, with its rules, its days and its alerts, over so many days.
- `POST /v1/read/totals`: points added up: how many, how many failed, how big. Told apart by service, metric, subject, outcome, why, a label
  or a slice of time. A map of numbers in a point's `detail` can be added up too, by its name: the backend says there where a
  request's time went.
- `POST /v1/read/points`: the points themselves, the newest or the slowest.

They take no query of anybody's own and know no other table: a question about people, games or money goes to whoever keeps those.

A month of points is hundreds of megabytes, on a database that others need. So these reads share one connection, a query stops after
five seconds, and more than a day is read point by point only if that is 5,000 points at most. Else the answer comes from the daily
totals, and says so (`read`), or, for what the totals don't know, from as many of the last days as may be read (`since`), the last
of which is always read whole. If five seconds weren't enough for so few, the daily totals answer too, for more than a day; what they
don't know is a 504 then. Over whole days they answer at once where they know all that is asked, unless there are 500 points or less.

The newest point of each subject is read in one step for each, whatever the window: the daily totals say on which day that is.

What counts is the disk: the points of a metric lie all over their day, and a day that nobody looked at lately isn't in memory. So a
read that needs every point asks for 16 pieces of the disk at a time, in the order they lie in. One by one, 700 points took the
five seconds on production (2026-12-30).

A point counts for as many as it stands for, in the sizes too.

A 503 means hold on to it and send it again. A 4xx means that the same thing would only be refused again, but for a 401:
that may be a token that is being changed.

`GET /health` is 200 while the database answers. `POST /hardware` is under [What a container takes](#what-a-container-takes).

The types come from [typestry](https://github.com/court-vision/typestry), as its `metrics` document. Change a message in
`internal/contract`, and typestry's README says how it travels.

## Alerts

- A rule is looked at right after a point is saved, in the same transaction. Nothing wakes up to look, but for silence.
- Only a push makes a point. What a rule finds is an alert and nothing else: a silence is never a point or a metric that this
  service made up, and gofer's calendar says when to look for one.
- There is one open alert for each problem, in the database, so a deploy tells nothing twice. More of the same adds to its
  count.
- A critical one is sent at once, and so is the word that it recovered. If the notification service doesn't answer, this
  tries again, up to a minute apart, and the next build takes over what this one didn't get to.
  One that was over before it could be told is told as over, for a day.
- A warning waits for the morning: one email has every warning that is new since the last one, what to do about each, and the
  critical ones that are still open. There is no email without a new warning. One that is over is in it for two days, and one
  that came back within a day of closing sends none by itself. Once told, a warning is on the page until it closes.
- When nothing can be saved for 45 seconds, the owners hear that too. It is the one alert that is kept in memory.

There are four kinds of rule, and a metric may have several of each:

| Rule | It is a problem when | It is over when |
| --- | --- | --- |
| `in_a_row` | so many failed one after another | one goes well |
| `often` | so many of the last ones failed, whatever went well in between | there are half as many |
| `over` | so many of the last ones that went well had a value over a limit: it works, and it is slow | there are half as many |
| `silent` | nothing came for so many hours, not even a failure: it no longer runs | something comes |

- `in_a_row` may go across different values of a label, or across the subjects themselves, by the word that the metric has for
  them: three different questions that got no answer say more than one that got none three times.
- A rule may name the subjects it is for, and one that names none is for the ones that no other rule of its kind names: a job
  that runs every five seconds takes more failures than one that runs at night. A `silent` rule that names none is about all of
  them together.
- `often` and `over` look a week back at most, and count from the first points on: 10 of the last 50 is a problem at the tenth
  failure, also when there are only 12 points. A refusal isn't among the last ones.
- Halving is what keeps an alert from coming and going with every point.
- `silent` counts from the last point, or from when the rule was declared. It is for what runs all year: once a day needs more than
  24 hours, and a game night's work rests over the All-Star break. A new rule is first looked at within a day, when the
  calendar next asks for the timers. For two minutes after a start, and after a save that failed, nothing is called silent:
  what the senders held may still be on its way.

A new kind of rule goes live here before a service declares one: a server that doesn't know a kind refuses that service's whole
list, and the service then has no alerts.

A rule counts the points that are kept. For something that comes round once a week, ask for no more than four in a row.

**Which one for what matters most?** Start with `in_a_row`, critical, for what can't go wrong three times. Add `often` where one in
five would go unnoticed, since a success in between starts a row over. Add `over` where slow is as bad as broken. Take the
numbers from a week of its points: a limit that an ordinary evening reaches is noise.

## The tables

They are in the `ops` schema, and the backend's migration `metrics` makes them, like every table of the shared database.
Only this writes them, as a role that may do nothing else (`metrics_writer`, the backend's `ops/roles.sql`). The points are in
a table for each day, which this makes as the first point of a day comes in. A point is kept for 30 days, and its daily total
for good. The role can't delete a point: the clean-up asks the database to drop the tables of the days before that, and the
database takes no other day.

## A client

It keeps a queue in memory and returns at once. The first point starts a thread, which sends a batch when it is full or its
time is up, holds what isn't taken, and ends when there is nothing left. A failure takes the queue along with it right away.
It never raises, and never slows what it measures. Without an address it keeps nothing, so a test or a local run needs no
setting.

**Every client does the same.** `clients/cases` is one list of cases, played against each of them and against this service
itself, so a change to what a client does is a case first. Each client has a small program that does what a case tells it to,
its `player`.

**A run** is something that the client times by itself, and whose end it sees: `timed` in Python, `Begin` in Go and `begin` in
Rust. Put it around the one call that matters, and it says one point, once:

- How long it took is the value, if the metric's unit is ms or s. What the code gives as a value goes first.
- It went well unless an error leaves it (or a panic, which goes on as if nothing were there). The reason is the error's type and
  never its words, which may be a person's or a provider's.
- What the code says goes first: `refused` for a normal no, `failed` for an answer that came and is no good. Python also takes
  the types of error that are a normal no. `leave_out` is for when there was nothing to do after all.
- What was cancelled is refused, as "called off". So a time limit goes inside a run, where giving up is a failure. Rust can't tell
  a future that is dropped from an early return, so there it has failed.

### Python

```
metrics-client @ https://github.com/court-vision/moxie/archive/<commit>.tar.gz#subdirectory=clients/python
```

```python
import metrics_client

metrics_client.start("backend", url=settings.metrics_url, token=settings.metrics_token)     # once it runs, in each process
metrics_client.stop()                                                                       # before it ends

with MOVES.timed(source="pickup", team=25, refused=RosterFull) as run:       # what is raised goes on
    answer = send(move)
    run.say(kind=answer.kind)

if not metrics_client.flush(5):                         # where somebody is about to read it back: waits until it is sent
    ...                                                 # it isn't, after 5 seconds. It is still tried, unless it was refused

with metrics_client.recording() as points:              # in a test
    ...
```

It needs `typestry` too, at a commit that has the contract `metrics`: the service pins that one itself, since it may read
other contracts from it.

### Go

```bash
go get github.com/court-vision/moxie/clients/go@<commit>
```

```go
import "github.com/court-vision/moxie/clients/go/metrics"

var pushes = metrics.New(metrics.Spec{Name: "wire.push", About: "A change sent to the open tabs", Subject: "topic", Unit: "ms"})

metrics.Start(metrics.Settings{Service: "live-wire", URL: cfg.MetricsURL, Token: cfg.MetricsToken, Log: log})
defer metrics.Stop(5 * time.Second)

pushes.OK(metrics.On("sheet"), metrics.Took(age))

func (w *Wire) Push(ctx context.Context) (err error) {
	run := pushes.Begin(metrics.On("sheet"))
	defer run.End(&err)
	...
}

points, stop := metrics.Recording()                     // in a test
```

A declaration that this service wouldn't take panics as the program starts. Nothing else does.

### Rust

```toml
metrics_client = { git = "https://github.com/court-vision/moxie", rev = "<commit>", features = ["axum"] }
```

```rust
use metrics_client::{InARow, Level, Metric, Settings, on};

static BUILDS: Metric = Metric::new("engine.build", "The prices built again").subject("basis").unit("ms").alerts(&[
    InARow::new(3, Level::Warning, "The prices aren't rebuilt", "Look at the features server's logs."),
]);

metrics_client::start(Settings { service: "features", url, token, measures: &[&BUILDS] });
metrics_client::stop(Duration::from_secs(5));

BUILDS.ok(on("rerun").took(began.elapsed()));

let run = BUILDS.begin(on("rerun"));
let built = build();
run.end(&built);                                        // one that is dropped before that has failed

let heard = metrics_client::recording();                // in a test
```

A declaration that this service wouldn't take doesn't compile. `start` is told of each one, since nothing else in Rust knows
of a `static` before it is used. The feature `axum` is what times an axum server's requests. It leaves out every answer 405:
axum's own to a wrong method can't be told from a handler's. `src/messages.rs` is written by `generate-messages.sh` from this
service's own contract, so a change to the contract needs it run again, which CI says.

It speaks plain HTTP: this service is on a private network.

### What every request takes

`api.request` is the same metric in every service, so that they can be put side by side. A client times a server's requests
by itself: `metrics.Requests(mux)` around a Go server's `http.ServeMux`, `metrics_client::requests(router)` around an axum
`Router`, and in a FastAPI or Starlette app `app.add_middleware(Timed)` from `metrics_client.asgi`, added last so that it is
the outermost.

- Its subject is the method and the route's pattern (`GET /v1/players/{player_id}`), its value the time in ms until the last byte
  of the answer, and its label `status`. `at` is when the request came in.
- It has two rules, both warnings: a route that failed five times in a row, and one that failed 10 of its last 50 times.
- Under 400 is `ok`, 400 to 499 is `refused`, and 500 and over is `failed`, as is something that breaks before or halfway through
  the answer. A caller who left before there was an answer is a 499. One break goes unseen in Python: a `BaseHTTPMiddleware`
  inside `Timed` ends an answer that broke halfway as if it were whole, so that one keeps the status it began with.
- An event stream is timed until its first byte: how long it stays open says nothing of how fast it was.
- A route for any method has `OTHER` where the request's isn't one of HTTP's own, so no caller writes a subject.
- Left out: `/health`, `/ping`, `/` and `/hardware`, `OPTIONS` and `HEAD`, and a path that no route is for.

### What a container takes

`service.memory` and `service.cpu` are the same metrics in every service too. A client reads them itself, from the files that
Linux keeps about the container it runs in, so nobody needs a key to the host for them.

It does so when it is asked, and keeps no time: whoever has a clock calls `POST /hardware` on each service, as often as it likes
(for us that is gofer's clock). The call carries `Authorization: Bearer $METRICS_TOKEN`, the token that the service itself sends
with. It is answered with a 204 once the reading is in the queue, and with a 401 for any other token. A service gives the route
in one line:

```python
app.add_route("/hardware", when_asked(hardware.look), methods=["POST"])     # FastAPI or Starlette, from metrics_client.asgi and metrics_client
```
```go
mux.HandleFunc("POST /hardware", metrics.ServeHardware())
```
```rust
router.route("/hardware", metrics_client::serve_hardware())                 // the feature `axum`
```

- `service.memory` is in MB, a million bytes each, with the files that are kept in memory, as Railway bills it. Where the
  container is a small machine of its own, it is what that whole machine has in use.
- `service.cpu` is in percent of one core, since the look before: 200 is two cores that were busy all the time. The first look
  after a start has none. Where a service runs as several processes, each goes by its own last look, and all of them read the
  same container.
- Where Linux keeps no such files, as on a Mac, nothing is measured.
- A service that sleeps when idle is woken by the call, so leave it out.

This service has the route as well: its own two come from the Go client in it, which sends them to its own address. The database
has no client, so the data platform reads the same files through it and pushes `database.memory` and `database.cpu`, by a route
of its own (`metrics_client.hardware.Container` does the reading).

### Counting something once

`once` (`metrics.Once` in Go, `.once` in Rust) makes a point's id of its metric, its outcome and a text, so however often it
is sent, it is kept once: a person who opens the app nine times is one person that day, and nobody can read back who. The day
is part of what is kept once, by the point's time in UTC, so the same text on two days is two points. The id is the version 5
UUID of `<metric> <outcome> <text>` in the namespace `6f0c3b0e-3d0b-5c0a-9a52-6d0d1b7b5a11`, whichever client sends it. An
empty text is as good as none: each point then counts.

## Running it

| Setting | |
| --- | --- |
| `DATABASE_URL`, `METRICS_TOKEN` | Needed |
| `NOTIFIER_URL`, `NOTIFIER_TOKEN` | The notification service. Without them alerts are kept and sent to nobody |
| `ALERT_USER_IDS` | Who hears, by user id |
| `ALERT_PAGE_URL` | The page an alert opens |
| `PORT` (8085), `LOG_LEVEL` (info) | |

It runs as one process. During a deploy there are two for a moment, which a lock in the database keeps apart.

```bash
createdb metrics_test
scripts/test-database.sh ../backend postgresql://localhost/metrics_test      # the tables, from the backend's migration
export TEST_ADMIN_URL=postgresql://localhost/metrics_test TEST_DATABASE_URL=postgresql://metrics_writer:x@localhost/metrics_test

gofmt -l . && go vet ./... && go test ./...
(cd clients/python && pip install -r requirements-dev.txt && pyright && python -m pytest)
(cd clients/go && go vet ./... && go test -race ./...)
(cd clients/rust && cargo clippy --all-targets --all-features && cargo test --all-features)
(cd clients/cases && pyright && python -m pytest)                           # every client, needs Go, Rust and the database
```

A merge to `main` deploys it. This repo is public: no secret in it, and nothing about a real user.
