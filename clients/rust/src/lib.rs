//! For little checks in the code, and what a service measures.
//!
//! ```
//! use metrics_client::{Check, InARow, Level, Metric, on};
//!
//! static MOVES: Metric = Metric::new("espn.move", "A move we sent to ESPN").subject("source").unit("ms").alerts(&[
//!     InARow::new(3, Level::Critical, "ESPN isn't taking our moves", "ESPN may have changed its write API. Check one by hand.")
//!         .across("team"),
//! ]);
//!
//! # let took = std::time::Duration::from_millis(80);
//! MOVES.ok(on("pickup").label("team", 25).took(took));
//! MOVES.refused("roster is full", on("pickup").label("team", 25));       // a normal no, which no rule counts
//! MOVES.failed("ESPN gave no reason", on("pickup").label("team", 25));
//!
//! # fn send() -> Result<(), std::fmt::Error> { Ok(()) }
//! let run = MOVES.begin(on("pickup").label("team", 25));                 // or this, which times it and sees how it ended
//! run.end(&send());
//!
//! static PRICES: Check = Check::new("board.prices", "A board has enough prices", Level::Warning,
//!     "The morning build stored a short board. See the Model page.").subject("board");
//!
//! # let rows = [0; 400];
//! PRICES.is(rows.len() > 300, on("points").value(rows.len() as f64));
//! ```
//!
//! A metric is a problem when so many fail in a row ([`InARow`]), when they fail too often ([`Often`]), when they take too long
//! ([`Over`] a limit) or when nothing comes any more ([`Silent`]). It may have a rule of each kind.
//!
//! Declare one in a `static`, beside the code that it is about: a declaration that the proxy wouldn't take then doesn't
//! compile. A label or a subject is an id or one of a small set, never a name, an address or what somebody wrote.
//!
//! A service calls [`start`] once it runs and [`stop`] before it ends. Until `start`, and without an address to send to,
//! nothing is kept, so a test or a local run needs neither. Nothing here panics but a declaration that is wrong, and nothing
//! waits: a point goes in a queue in memory, and a thread that lives only while there is something to send sends it. [`flush`]
//! alone waits, for a caller that is about to have its points read back, and `stop`.

mod container;
mod messages;
mod metric;
mod queue;
#[cfg(feature = "axum")]
mod requests;
mod rules;
mod run;

use std::sync::{Mutex, MutexGuard, PoisonError};
use std::time::Duration;

pub use container::hardware;
pub use messages::{Level, Outcome, Point};
pub use metric::{Check, Measured, Metric, More, more, on};
#[cfg(feature = "axum")]
pub use requests::{requests, serve_hardware};
pub use rules::{InARow, Often, Over, Silent};
pub use run::Run;

/// Where a service sends what it measures, and what that is.
pub struct Settings<'a> {
    pub service: &'a str,
    /// Of the metrics proxy. Without both, nothing is kept.
    pub url: Option<String>,
    pub token: Option<String>,
    /// Every metric and check of the service. The proxy hears of them now, and not only once each has something to say, so a
    /// page can show that nothing came. One that is left out is told of with its first point.
    pub measures: &'a [&'a dyn Measured],
}

/// Called once the service runs. Panics when two of what it measures have one name and aren't the same.
pub fn start(settings: Settings) {
    settings.measures.iter().for_each(|one| declare(*one));
    let given = |text: Option<String>| text.filter(|text| !text.is_empty());
    match (given(settings.url), given(settings.token)) {
        (Some(url), Some(token)) => queue::PROCESS.start(settings.service, queue::Post::to(&url, &token)),
        (None, None) => tracing::info!(event = "metrics_off", why = "no address to send them to"),
        _ => tracing::warn!(event = "metrics_off", why = "there is only one of an address and a token"),
    }
}

fn declare(one: &dyn Measured) {
    if let Err(wrong) = queue::PROCESS.know(one.says()) {
        panic!("metrics: {wrong}");
    }
}

/// Called before the service ends. What is queued is sent once more, and this waits for that, but no longer than the timeout.
pub fn stop(timeout: Duration) {
    queue::PROCESS.stop(timeout);
}

/// Only for where somebody is about to read what was just measured: waits until that is sent, and says whether all of it was
/// taken in that time.
pub fn flush(timeout: Duration) -> bool {
    queue::PROCESS.flush(timeout)
}

/// For a service's own tests: until what this returns is dropped, what is measured is kept there, and goes nowhere else.
///
/// It is the whole process's. Two of them take turns, but a test beside them that keeps none itself is heard too, so look for
/// what a test's own code measures, and don't count the rest.
pub fn recording() -> Recording {
    static ONE: Mutex<()> = Mutex::new(());
    let turn = ONE.lock().unwrap_or_else(PoisonError::into_inner);
    queue::PROCESS.record(true);
    Recording { _turn: turn }
}

pub struct Recording {
    _turn: MutexGuard<'static, ()>,
}

impl Recording {
    /// What was measured so far.
    pub fn points(&self) -> Vec<Point> {
        queue::PROCESS.recorded()
    }
}

impl Drop for Recording {
    fn drop(&mut self) {
        queue::PROCESS.record(false);
    }
}

/// For `examples/player.rs`, which plays the cases that every client goes through.
#[doc(hidden)]
pub mod inside {
    use std::time::Duration;

    pub use crate::container::pretend;
    pub use crate::queue::{FIRST_PACE, TIMEOUT, WAITS};

    pub fn wait_between_tries(waits: Vec<Duration>) {
        crate::queue::PROCESS.waits(waits.leak());
    }

    pub fn declare(one: &dyn crate::Measured) {
        crate::declare(one);
    }
}
