//! Does with the Rust client what the list of cases tells it to: a line of JSON says what, and a line of JSON says what came of
//! it. Every client has one, and clients/cases has the list.

use std::collections::{BTreeMap, HashMap};
use std::convert::Infallible;
use std::io::{BufRead, Write};
use std::panic::{AssertUnwindSafe, catch_unwind};
use std::time::{Duration, SystemTime};

use axum::Router;
use axum::body::Body;
use axum::http::{StatusCode, header};
use axum::response::Response;
use axum::routing::get;
use metrics_client::{Check, InARow, Level, Metric, More, Often, Over, Settings, Silent, inside, more, on};
use serde::Deserialize;
use serde_json::{Value, json};
use tokio_stream::StreamExt;

#[derive(Default, Deserialize)]
#[serde(default)]
struct Order {
    r#do: String,

    // start
    service: String,
    url: String,
    token: String,
    waits: Vec<f64>,

    // metric, check
    name: String,
    about: String,
    subject: String,
    unit: String,
    title: String,
    alerts: Vec<Alert>,
    level: String,
    advice: String,
    in_a_row_of: u32,

    // ok, refused, failed, is
    times: usize,
    so: bool,
    why: String,
    value: Option<f64>,
    labels: BTreeMap<String, Value>,
    detail: Value,
    at: Option<chrono::DateTime<chrono::FixedOffset>>,
    once: String,

    // timed
    wait: f64,
    later: BTreeMap<String, Value>,
    refused: String,
    failed: String,
    left_out: bool,
    ends: String,

    // flush, stop
    timeout: f64,

    // container
    root: String,
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct Alert {
    kind: String,
    count: u32,
    of: u32,
    limit: f64,
    hours: u32,
    across: String,
    level: String,
    title: String,
    r#do: String,
    subjects: Vec<String>,
}

#[derive(Default)]
struct Player {
    metrics: HashMap<String, &'static Metric>,
    checks: HashMap<String, &'static Check>,
}

fn main() {
    tracing_subscriber::fmt().with_writer(std::io::stderr).init();
    std::panic::set_hook(Box::new(|_| {})); // a case's own slips aren't news
    let mut player = Player::default();
    for line in std::io::stdin().lock().lines() {
        let order = serde_json::from_str(&line.expect("a line")).expect("an order");
        let said = catch_unwind(AssertUnwindSafe(|| player.play(order))).unwrap_or_else(|slip| {
            let words = slip.downcast_ref::<String>().cloned();
            json!({"error": words.or(slip.downcast_ref::<&str>().map(|s| s.to_string())).unwrap_or_default()})
        });
        println!("{said}");
        std::io::stdout().flush().expect("somebody listens");
    }
}

impl Player {
    fn play(&mut self, o: Order) -> Value {
        match o.r#do.as_str() {
            "defaults" => {
                let pace = inside::FIRST_PACE;
                return json!({
                    "waits": inside::WAITS.iter().map(Duration::as_secs_f64).collect::<Vec<_>>(),
                    "pace": {"gather_ms": pace.gather_ms, "full": pace.full, "hold": pace.hold},
                    "timeout": inside::TIMEOUT.as_secs_f64(),
                });
            }
            "start" => {
                if !o.waits.is_empty() {
                    inside::wait_between_tries(o.waits.iter().copied().map(Duration::from_secs_f64).collect());
                }
                metrics_client::start(Settings {
                    service: &o.service,
                    url: Some(o.url),
                    token: Some(o.token),
                    measures: &[],
                });
            }
            "stop" => metrics_client::stop(Duration::from_secs_f64(o.timeout)),
            "flush" => return json!({"taken": metrics_client::flush(Duration::from_secs_f64(o.timeout))}),
            "metric" => {
                let mut metric = Metric::new(kept(&o.name), kept(&o.about));
                if !o.subject.is_empty() {
                    metric = metric.subject(kept(&o.subject));
                }
                if !o.unit.is_empty() {
                    metric = metric.unit(kept(&o.unit));
                }
                let (mut rows, mut often, mut over, mut silent) = (vec![], vec![], vec![], vec![]);
                for a in &o.alerts {
                    let (level, title, advice) = (level(&a.level), kept(&a.title), kept(&a.r#do));
                    let only: &[&str] = a.subjects.iter().map(|one| kept(one)).collect::<Vec<_>>().leak();
                    match a.kind.as_str() {
                        "often" => often.push(Often::new(a.count, a.of, level, title, advice).only_for(only)),
                        "over" => over.push(Over::new(a.limit, a.count, a.of, level, title, advice).only_for(only)),
                        "silent" => silent.push(Silent::new(a.hours, level, title, advice).only_for(only)),
                        _ => {
                            rows.push(InARow::new(a.count, level, title, advice).across(kept(&a.across)).only_for(only))
                        }
                    }
                }
                let metric = metric.alerts(rows.leak()).often(often.leak()).over(over.leak()).silent(silent.leak());
                let metric: &Metric = Box::leak(Box::new(metric));
                inside::declare(metric);
                self.metrics.insert(o.name, metric);
            }
            "check" => {
                let mut check = Check::new(kept(&o.name), kept(&o.about), level(&o.level), kept(&o.advice));
                if !o.subject.is_empty() {
                    check = check.subject(kept(&o.subject));
                }
                if !o.unit.is_empty() {
                    check = check.unit(kept(&o.unit));
                }
                if !o.title.is_empty() {
                    check = check.title(kept(&o.title));
                }
                if o.in_a_row_of > 0 {
                    check = check.in_a_row(o.in_a_row_of);
                }
                let check: &Check = Box::leak(Box::new(check));
                inside::declare(check);
                self.checks.insert(o.name, check);
            }
            "ok" | "refused" | "failed" => {
                let metric = self.metrics[&o.name];
                for _ in 0..o.times.max(1) {
                    match o.r#do.as_str() {
                        "ok" => metric.ok(said(&o)),
                        "refused" => metric.refused(&o.why, said(&o)),
                        _ => metric.failed(&o.why, said(&o)),
                    }
                }
            }
            "timed" => {
                let metric = self.metrics[&o.name];
                if !matches!(catch_unwind(AssertUnwindSafe(|| timed(metric, &o))), Ok(Ok(()))) {
                    return json!({"raised": o.ends});
                }
            }
            "is" => return json!({"so": self.checks[&o.name].is(o.so, said(&o).why(&o.why))}),
            "container" => inside::pretend(o.root.into(), o.at.expect("a time").into()),
            "hardware" => metrics_client::hardware(),
            "serve" => return json!({"port": serve()}),
            other => return json!({"error": format!("no such thing: {other}")}),
        }
        json!({})
    }
}

/// A declaration is made of words that are in the program. These come from a case.
fn kept(text: &str) -> &'static str {
    text.to_string().leak()
}

fn level(name: &str) -> Level {
    if name == "critical" { Level::Critical } else { Level::Warning }
}

/// Something that takes `wait` seconds and ends as `ends` says.
fn timed(metric: &Metric, o: &Order) -> Result<(), std::fmt::Error> {
    let first = if o.subject.is_empty() { more() } else { on(&o.subject) };
    let mut run = metric.begin(labeled(first, &o.labels));
    std::thread::sleep(Duration::from_secs_f64(o.wait));
    let later = labeled(more(), &o.later).detail(&o.detail).once(&o.once);
    run.say(match o.value {
        Some(value) => later.value(value),
        None => later,
    });
    let how = if o.ends.is_empty() { Ok(()) } else { Err(std::fmt::Error) };
    if o.left_out {
        run.leave_out();
        assert!(o.ends != "a crash", "words that nobody may keep");
        return how;
    }
    if !o.refused.is_empty() {
        run.refused(&o.refused);
    }
    if !o.failed.is_empty() {
        run.failed(&o.failed);
    }
    match o.ends.as_str() {
        "a normal no" if o.failed.is_empty() => run.refused("a normal no"),
        "a crash" => panic!("words that nobody may keep"),
        _ => {}
    }
    run.end(&how);
    how
}

fn said(o: &Order) -> More {
    let mut said = if o.subject.is_empty() { more() } else { on(&o.subject) };
    if let Some(value) = o.value {
        said = said.value(value);
    }
    if let Some(at) = o.at {
        said = said.at(SystemTime::from(at));
    }
    labeled(said, &o.labels).detail(&o.detail).once(&o.once)
}

fn labeled(said: More, labels: &BTreeMap<String, Value>) -> More {
    labels.iter().fold(said, |said, (name, value)| match value {
        Value::Null => said, // there is no such thing here
        Value::String(text) => said.label(name, text),
        Value::Number(n) if n.is_f64() => said.label(name, n.as_f64().unwrap()),
        other => said.label(name, other),
    })
}

/// Answers a few routes, each request timed.
fn serve() -> u16 {
    let routes = Router::new()
        .route("/health", get(|| async {}))
        .route("/hardware", metrics_client::serve_hardware())
        .route("/things/{id}", get(|| async { "a thing" }).post(|| async { StatusCode::CONFLICT }))
        .route("/down", get(|| async { StatusCode::SERVICE_UNAVAILABLE }))
        .route("/crash", get(crash))
        .route("/slow", get(|| tokio::time::sleep(Duration::from_millis(300))))
        .route("/stream", get(stream));
    let routes = metrics_client::requests(routes);
    let listener = std::net::TcpListener::bind("127.0.0.1:0").expect("a port");
    let port = listener.local_addr().expect("a port").port();
    listener.set_nonblocking(true).expect("a listener");
    std::thread::spawn(move || {
        tokio::runtime::Runtime::new().expect("a runtime").block_on(async {
            let listener = tokio::net::TcpListener::from_std(listener).expect("a listener");
            axum::serve(listener, routes).await.expect("served");
        });
    });
    port
}

async fn crash() {
    panic!("a slip");
}

async fn stream() -> Response {
    let first = tokio_stream::once("data: 1\n\n");
    let then = tokio_stream::once("data: 2\n\n").then(|event| async move {
        tokio::time::sleep(Duration::from_millis(300)).await;
        event
    });
    let events = first.chain(then).map(Ok::<_, Infallible>);
    let mut response = Response::new(Body::from_stream(events));
    response.headers_mut().insert(header::CONTENT_TYPE, "text/event-stream".parse().expect("a type"));
    response
}
