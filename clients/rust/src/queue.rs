//! Holds what a service measured until the metrics proxy has it.
//!
//! The proxy sets the pace: every answer says how long to gather points, how many make a batch that doesn't wait, how many to
//! hold while nothing takes them, and what share of a metric's successes to send. [`FIRST_PACE`] is for before the first
//! answer. How long to wait between tries stays here, since it matters when nothing answers.

use std::collections::{BTreeMap, BTreeSet};
use std::io::Write;
use std::sync::{Condvar, Mutex, MutexGuard, PoisonError};
use std::time::Duration;

use flate2::Compression;
use flate2::write::GzEncoder;
use serde::Serialize;
use serde::de::DeserializeOwned;
use uuid::Uuid;

use crate::messages::{self, Level, Metric, MetricsKnown, Outcome, Pace, Point, PointsTaken};
use crate::metric::{self, Measured, more};
use crate::rules::InARow;

/// How to send until the proxy says.
pub const FIRST_PACE: Pace = Pace { full: 500, gather_ms: 5000, hold: 5000, shares: None };

/// How long to wait between tries. The last one is for every try after.
pub const WAITS: &[Duration] = &[
    Duration::from_secs(5),
    Duration::from_secs(10),
    Duration::from_secs(20),
    Duration::from_secs(40),
    Duration::from_secs(60),
];

/// How long one try may take.
pub const TIMEOUT: Duration = Duration::from_secs(20);

static LOST: metric::Metric =
    metric::Metric::new("metrics.lost", "Points that were let go of because nothing took them for too long")
        .unit("points")
        .alerts(&[InARow::new(
            1,
            Level::Warning,
            "Some metrics were lost",
            "The totals of that time are too low. See what kept the metrics proxy from answering.",
        )]);

/// The queue of this process.
pub static PROCESS: Queue = Queue::new();

pub struct Queue {
    state: Mutex<State>,
    /// Something changed that somebody may wait for.
    changed: Condvar,
}

struct State {
    waits: &'static [Duration],
    known: BTreeMap<String, Metric>,
    post: Option<Post>,
    service: String,
    pace: Pace,
    points: Vec<Held>,
    /// How many points there were ever, which is the next one's number.
    came: u64,
    /// How many at the front of `points` are on their way.
    sending: usize,
    /// Let go of, and not told yet.
    lost: usize,
    ever_lost: usize,
    /// How many wait for it all to be sent.
    flushes: usize,
    to_say: BTreeSet<String>,
    /// Whether the whole list was said since the start.
    said_all: bool,
    urgent: bool,
    stopping: bool,
    /// Whether there is a thread that sends.
    running: bool,
    /// What was measured, while a test listens. It is then not sent.
    recorded: Option<Vec<Point>>,
}

struct Held {
    number: u64,
    point: Point,
}

type Guard<'a> = MutexGuard<'a, State>;

impl Queue {
    const fn new() -> Queue {
        Queue {
            state: Mutex::new(State {
                waits: WAITS,
                known: BTreeMap::new(),
                post: None,
                service: String::new(),
                pace: FIRST_PACE,
                points: Vec::new(),
                came: 0,
                sending: 0,
                lost: 0,
                ever_lost: 0,
                flushes: 0,
                to_say: BTreeSet::new(),
                said_all: false,
                urgent: false,
                stopping: false,
                running: false,
                recorded: None,
            }),
            changed: Condvar::new(),
        }
    }

    // What a service does

    /// Keeps and sends what is measured from now on.
    pub fn start(&'static self, service: &str, post: Post) {
        let mut q = self.lock();
        let lost = LOST.says();
        q.known.insert(lost.name.clone(), lost);
        q.service = service.to_string();
        q.post = Some(post);
        q.stopping = false;
        q.said_all = false;
        q.to_say = q.known.keys().cloned().collect();
        self.wake(&mut q);
    }

    /// Sends what there is, once, and keeps nothing more.
    pub fn stop(&self, timeout: Duration) {
        let mut q = self.lock();
        q.stopping = true;
        self.changed.notify_all();
        q = self.wait_for(q, timeout, |q| !q.running);
        let left = q.points.len();
        if left > 0 {
            tracing::warn!(event = "metrics_left_at_the_end", points = left);
            q.ever_lost += left;
        }
        q.post = None;
        q.points.clear();
        q.sending = 0; // an answer may still come, and then there is nothing of it left to let go of
        self.changed.notify_all();
    }

    /// Sends what there is without waiting for more, and says whether it was all taken in that time.
    pub fn flush(&self, timeout: Duration) -> bool {
        let mut q = self.lock();
        let Some(last) = q.points.last().map(|held| held.number) else {
            return true;
        };
        let left = move |q: &State| q.points.iter().all(|held| held.number > last);
        let before = q.ever_lost;
        q.flushes += 1;
        self.changed.notify_all();
        q = self.wait_for(q, timeout, left);
        q.flushes -= 1;
        left(&q) && q.ever_lost == before
    }

    /// Adds to what the service measures.
    pub fn know(&'static self, metric: Metric) -> Result<(), String> {
        let mut q = self.lock();
        self.learn(&mut q, metric)
    }

    fn learn(&'static self, q: &mut Guard, metric: Metric) -> Result<(), String> {
        if let Some(was) = q.known.get(&metric.name) {
            let same = *was == metric;
            return if same { Ok(()) } else { Err(format!("{} is declared twice, and not the same", metric.name)) };
        }
        let name = metric.name.clone();
        q.known.insert(name.clone(), metric);
        if q.post.is_some() {
            q.to_say.insert(name);
            self.changed.notify_all();
            self.wake(q);
        }
        Ok(())
    }

    /// Whether these are the words that go with each call to the proxy, `Bearer` and the token. Until the start none are.
    #[cfg(feature = "axum")]
    pub fn same_token(&self, said: &[u8]) -> bool {
        let q = self.lock();
        let Some(ours) = q.post.as_ref().map(|post| post.token.as_bytes()) else { return false };
        // Every byte is looked at, so how long it takes says nothing of where they differ
        ours.len() == said.len() && ours.iter().zip(said).fold(0, |odd, (a, b)| odd | (a ^ b)) == 0
    }

    /// Keeps a point until it is sent.
    pub fn add(&'static self, what: &dyn Measured, mut point: Point) {
        let mut q = self.lock();
        if let Some(recorded) = &mut q.recorded {
            recorded.push(point);
            return;
        }
        if q.post.is_none() {
            return;
        }
        if !q.known.contains_key(what.name()) {
            let _ = self.learn(&mut q, what.says()); // it isn't there, so it can't be another
        }
        let share = q.pace.shares.as_ref().and_then(|shares| shares.get(&point.metric)).copied().unwrap_or(1.0);
        if share < 1.0 && point.outcome == Outcome::Ok {
            // by the id, so that what is said again is sent again or left out again, and stands for as many
            let (sent, more) = chances(&point.id);
            if share <= 0.0 || sent >= share {
                return;
            }
            let each = 1.0 / share;
            point.stands_for = Some(each as i64 + i64::from(more < each.fract()));
        }
        let failed = point.outcome == Outcome::Failed;
        self.keep(&mut q, point);
        if q.points.len() > size(q.pace.hold) {
            q.let_go();
        }
        if failed {
            q.urgent = true;
        }
        if q.urgent || q.points.len() >= size(q.pace.full) {
            self.changed.notify_all();
        }
        self.wake(&mut q);
    }

    fn keep(&self, q: &mut State, point: Point) {
        q.points.push(Held { number: q.came, point });
        q.came += 1;
    }

    // What a test does

    pub fn record(&self, on: bool) {
        self.lock().recorded = on.then(Vec::new);
    }

    pub fn recorded(&self) -> Vec<Point> {
        self.lock().recorded.clone().unwrap_or_default()
    }

    pub fn waits(&self, waits: &'static [Duration]) {
        self.lock().waits = waits;
    }

    // The thread. It starts with the first thing to send and ends with the last.

    /// What a thread that panicked left behind is still whole: each step here leaves the state as another may find it.
    fn lock(&self) -> Guard<'_> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Waits until it is so or the time is up. The lock is let go of meanwhile.
    fn wait_for<'a>(&self, q: Guard<'a>, most: Duration, so: impl Fn(&State) -> bool) -> Guard<'a> {
        self.changed.wait_timeout_while(q, most, |q| !so(q)).unwrap_or_else(PoisonError::into_inner).0
    }

    fn wake(&'static self, q: &mut Guard) {
        if q.running || q.stopping {
            return;
        }
        // Refused where there are too many threads. The next point tries again.
        q.running = std::thread::Builder::new().name("metrics".into()).spawn(|| self.run()).is_ok();
    }

    fn run(&self) {
        let _fell = Fell(self);
        let mut q = self.lock();
        let mut tries = 0;
        while !(q.points.is_empty() && q.to_say.is_empty()) {
            if tries > 0 {
                let wait = q.waits[tries.min(q.waits.len()) - 1];
                q = self.wait_for(q, wait, |q| q.stopping);
            } else if q.to_say.is_empty() {
                let gather = Duration::from_millis(q.pace.gather_ms.max(0) as u64);
                q = self.wait_for(q, gather, |q| {
                    q.stopping
                        || q.urgent
                        || q.flushes > 0
                        || !q.to_say.is_empty()
                        || q.points.len() >= size(q.pace.full)
                });
            }
            let last = q.stopping;
            let Some(post) = q.post.clone() else { break };
            let went;
            (q, went) = self.say(q, &post);
            if went {
                let sent;
                (q, sent) = self.send(q, &post);
                if sent {
                    tries = 0;
                    continue;
                }
            }
            if last {
                break;
            }
            tries += 1;
        }
        q.running = false;
        self.changed.notify_all();
    }

    /// Tells the proxy what this service measures, if there is something that it hasn't been told.
    fn say<'a>(&'a self, q: Guard<'a>, post: &Post) -> (Guard<'a>, bool) {
        if q.to_say.is_empty() {
            return (q, true);
        }
        let names = q.to_say.clone();
        let message = messages::Metrics {
            adds: q.said_all.then_some(true),
            metrics: names.iter().filter_map(|name| q.known.get(name)).cloned().collect(),
            service: q.service.clone(),
        };
        drop(q);
        let answer = post.ask::<MetricsKnown>(messages::KNOW_METRICS.1, &message, |answer| &answer.pace);
        let mut q = self.lock();
        match answer {
            Ok(answer) => q.pace = answer.pace,
            Err(No::Refused(why)) => tracing::error!(event = "metrics_refused", error = why),
            Err(No::Unreachable(why)) => {
                tracing::info!(event = "metrics_proxy_unreachable", error = why);
                return (q, false);
            }
        }
        q.to_say.retain(|name| !names.contains(name));
        q.said_all = true;
        (q, true)
    }

    fn send<'a>(&'a self, mut q: Guard<'a>, post: &Post) -> (Guard<'a>, bool) {
        let points: Vec<_> = q.points.iter().take(size(q.pace.full)).map(|held| held.point.clone()).collect();
        q.urgent = q.points[points.len()..].iter().any(|held| held.point.outcome == Outcome::Failed);
        if points.is_empty() {
            return (q, true);
        }
        q.sending = points.len();
        let message = messages::Points { points, service: q.service.clone() };
        drop(q);
        let answer = post.ask::<PointsTaken>(messages::TAKE_POINTS.1, &message, |answer| &answer.pace);
        let mut q = self.lock();
        match answer {
            Ok(answer) => {
                self.drop_sent(&mut q);
                q.pace = answer.pace;
                for name in answer.unsaid.unwrap_or_default() {
                    if q.known.contains_key(&name) {
                        q.to_say.insert(name);
                    }
                }
            }
            Err(No::Refused(why)) => {
                tracing::error!(event = "metrics_refused", points = message.points.len(), error = why);
                q.lost += q.sending;
                q.ever_lost += q.sending;
                self.drop_sent(&mut q);
                return (q, true);
            }
            Err(No::Unreachable(why)) => {
                tracing::info!(event = "metrics_proxy_unreachable", error = why);
                q.sending = 0; // they may be let go of while this waits
                return (q, false);
            }
        }
        if q.lost > 0 && q.post.is_some() {
            // it answers again, so now this can be told
            let lost = std::mem::take(&mut q.lost);
            let told = metric::point(
                LOST.name(),
                Outcome::Failed,
                Some(format!("{lost} points were let go of")),
                more().value(lost as f64),
            );
            if let Some(told) = told {
                self.keep(&mut q, told);
                q.urgent = true;
            }
        }
        (q, true)
    }

    /// Lets go of what was on its way.
    fn drop_sent(&self, q: &mut State) {
        q.points.drain(..q.sending);
        q.sending = 0;
        self.changed.notify_all();
    }
}

impl State {
    /// Makes room: the oldest that isn't a failure goes, and is counted.
    fn let_go(&mut self) {
        let waiting = &self.points[self.sending..]; // those before it are on their way
        if waiting.is_empty() {
            return;
        }
        let oldest = waiting.iter().position(|held| held.point.outcome != Outcome::Failed).unwrap_or(0);
        self.points.remove(self.sending + oldest);
        self.lost += 1;
        self.ever_lost += 1;
    }
}

/// Two numbers from 0 to 1 that an id comes to: its first six bytes and its last six, which are by chance in any id.
fn chances(id: &str) -> (f64, f64) {
    let id = Uuid::parse_str(id).unwrap_or_default().as_u128();
    let of = (1u64 << 48) as f64;
    ((id >> 80) as f64 / of, (id & 0xffff_ffff_ffff) as f64 / of)
}

/// Lets another thread start where this one fell over.
struct Fell<'a>(&'a Queue);

impl Drop for Fell<'_> {
    fn drop(&mut self) {
        if std::thread::panicking() {
            let mut q = self.0.lock();
            q.running = false;
            q.sending = 0;
            self.0.changed.notify_all();
        }
    }
}

fn size(count: i64) -> usize {
    count.max(0) as usize
}

enum No {
    /// Trying again won't change it.
    Refused(String),
    Unreachable(String),
}

/// Posts to the metrics proxy at an address.
#[derive(Clone)]
pub struct Post {
    agent: ureq::Agent,
    base: String,
    token: String,
}

impl Post {
    pub fn to(url: &str, token: &str) -> Post {
        let config = ureq::Agent::config_builder()
            .timeout_global(Some(TIMEOUT))
            .http_status_as_error(false)
            // Follows nothing: the token would go along to wherever it is sent
            .max_redirects(0)
            .proxy(None)
            .build();
        Post {
            agent: config.new_agent(),
            base: url.trim_end_matches('/').to_string(),
            token: format!("Bearer {token}"),
        }
    }

    /// Makes one call. An answer with no pace to go by isn't the proxy's.
    fn ask<A: DeserializeOwned>(
        &self,
        path: &str,
        message: &impl Serialize,
        pace: impl Fn(&A) -> &Pace,
    ) -> Result<A, No> {
        let mut zip = GzEncoder::new(Vec::new(), Compression::default());
        let written = serde_json::to_writer(&mut zip, message).map_err(std::io::Error::from).and_then(|()| zip.flush());
        let body = written.and_then(|()| zip.finish()).map_err(|e| No::Refused(format!("it can't be sent: {e}")))?;
        let said = self.post(path, &body)?;
        let answer: A =
            serde_json::from_slice(&said).map_err(|e| No::Refused(format!("an answer that can't be read: {e}")))?;
        let given = pace(&answer);
        if given.full < 1 || given.hold < 1 || given.gather_ms < 0 {
            return Err(No::Refused("an answer that can't be read: it has no pace".into()));
        }
        Ok(answer)
    }

    fn post(&self, path: &str, body: &[u8]) -> Result<Vec<u8>, No> {
        let unreachable = |e: ureq::Error| No::Unreachable(e.to_string());
        let mut response = self
            .agent
            .post(format!("{}{path}", self.base))
            .header("Authorization", &self.token)
            .header("Content-Type", "application/json")
            .header("Content-Encoding", "gzip")
            .send(body)
            .map_err(unreachable)?;
        let status = response.status().as_u16();
        let said = response.body_mut().read_to_vec();
        match status {
            200..=299 => said.map_err(unreachable),
            400 | 404 | 413 | 422 => {
                let said = String::from_utf8_lossy(&said.unwrap_or_default()).chars().take(300).collect::<String>();
                Err(No::Refused(format!("{status} {said}")))
            }
            // a deploy, a database that is down, a token that is being changed
            _ => Err(No::Unreachable(format!("answered {status}"))),
        }
    }
}
