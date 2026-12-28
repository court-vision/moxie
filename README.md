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
| `internal/rules` | Whether a metric is a problem, from its latest points |
| `internal/notify` | Telling people, through the notification service |
| `internal/jobs` | What comes round by the calendar: the morning's email, and the clean-up |
| `internal/serve` | The calls, and the notice when nothing can be saved |
| `clients/python` | The Python client |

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
  morning's email at 7:10 AM in New York, and `metrics-clean-up` lets go of old points at 5 AM. A job that runs twice does no
  harm.

A 503 means hold on to it and send it again. A 4xx means that the same thing would only be refused again, but for a 401:
that may be a token that is being changed.

`GET /health` is 200 while the database answers.

The types come from [typestry](https://github.com/court-vision/typestry), as its `metrics` document. Change a message in
`internal/contract`, and typestry's README says how it travels.

## Alerts

- A rule is looked at right after a point is saved, in the same transaction. Nothing wakes up to look.
- Only a failure can open an alert, and there is one open alert for each problem, in the database, so a deploy tells nothing
  twice. More failures add to its count. The next thing that goes well closes it.
- A critical one is sent at once, and so is the word that it recovered. If the notification service doesn't answer, this
  tries again, up to a minute apart, and the next build takes over what this one didn't get to.
  One that was over before it could be told is told as over, for a day.
- A warning waits for the morning: one email has every warning that is new since the last one, what to do about each, and the
  critical ones that are still open. There is no email without a new warning. One that is over is in it for two days, and one
  that came back within a day of closing sends none by itself. Once told, a warning is on the page until it closes.
- When nothing can be saved for 45 seconds, the owners hear that too. It is the one alert that is kept in memory.

There is one kind of rule so far, so many failures in a row, for one subject or across different values of a label. It may go
across the subjects themselves, by the word that the metric has for them: three different questions that got no answer say more
than one that got none three times. A rule may name the subjects it is for, and one that names none is for the rest: a job that
runs every five seconds takes more failures than one that runs at night. Another kind of rule comes with the first metric that
needs it.

A rule counts the points that are kept, so it looks back 30 days at most. For something that comes round once a week, ask for
no more than four in a row.

## The tables

They are in the `ops` schema, and the backend's migration `metrics` makes them, like every table of the shared database.
Only this writes them, as a role that may do nothing else (`metrics_writer`, the backend's `ops/roles.sql`). The points are in
a table for each day, which this makes as the first point of a day comes in. A point is kept for 30 days, and its daily total
for good. The role can't delete a point: the clean-up asks the database to drop the tables of the days before that, and the
database takes no other day.

## A client

It keeps a queue in memory and returns at once. The first point starts a thread, which sends a batch when it is full or its
time is up, holds what isn't taken, and ends when there is nothing left. A failure takes the queue along with it right away.
It never raises, and never slows what it measures.

```
metrics-client @ https://github.com/court-vision/moxie/archive/<commit>.tar.gz#subdirectory=clients/python
```

```python
import metrics_client

metrics_client.start("backend", url=settings.metrics_url, token=settings.metrics_token)     # once it runs, in each process
metrics_client.stop()                                                                       # before it ends

if not metrics_client.flush(5):                         # where somebody is about to read it back: waits until it is sent
    ...                                                 # it isn't, after 5 seconds. It is still tried, unless it was refused

with metrics_client.recording() as points:              # in a test
    ...
```

**What counts once.** `SEEN.ok(who="user", once=f"{user} {day}")` makes the point's id from that text, and the proxy keeps one
point of an id a day (UTC, by its `at`). So a person who comes back twenty times is one, the daily total says how many people
there were, and nothing says who.

**How long a service takes to answer** is the metric `api.request`, which means the same in every service, so one page can show
them all. Its subject is the method and the route's pattern, its value the time in ms, its label `status`. Under 400 is ok, 400
to 499 refused, the rest failed, and five failures of a route in a row are a warning. A service sends it with one line:

```python
from metrics_client.asgi import Timed

app.add_middleware(Timed)       # last, so that it is the outermost
```

Without an address it keeps nothing, so a test or a local run needs no setting. It needs `typestry` too, at a commit that has
the contract `metrics`: the service pins that one itself, since it may read other contracts from it.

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

gofmt -l cmd internal && go vet ./... && go test ./...
cd clients/python && pip install -r requirements-dev.txt && pyright && python -m pytest
```

A merge to `main` deploys it. This repo is public: no secret in it, and nothing about a real user.
