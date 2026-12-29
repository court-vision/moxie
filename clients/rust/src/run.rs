//! Something that is being timed.

use std::time::Instant;

use crate::metric::{Metric, More, more};

/// Something that is being timed, from [`Metric::begin`] until it says how it ended:
///
/// ```
/// # use metrics_client::{Metric, on};
/// # static BUILDS: Metric = Metric::new("engine.build", "The prices built again").subject("basis").unit("ms");
/// # fn build() -> Result<(), std::fmt::Error> { Ok(()) }
/// let run = BUILDS.begin(on("rerun"));
/// let built = build();
/// run.end(&built);
/// ```
///
/// Its value is how long it took, if the metric's unit is ms or s. One that is dropped before it says how it ended has failed, as
/// a panic or an early return drops it, so end it before anything that may go wrong is handed on. That goes for a future too that is
/// dropped because its caller left: it can't be told from an early return.
#[must_use = "it is timed until it ends, and one that is dropped has failed"]
pub struct Run<'a> {
    pub(crate) metric: &'a Metric,
    pub(crate) began: Instant,
    /// None once it has ended.
    pub(crate) more: Option<More>,
    pub(crate) said: Option<Said>,
}

/// What the code said of it, before it ended.
pub(crate) enum Said {
    Refused(String),
    Failed(String),
}

impl Run<'_> {
    /// What else there is to say of it, once that is known. A value stands in for how long it took.
    pub fn say(&mut self, other: More) {
        self.more = self.more.take().map(|more| more.and(other));
    }

    /// It will have been a normal no, whatever it ends with.
    pub fn refused(&mut self, why: impl Into<String>) {
        self.said = Some(Said::Refused(why.into()));
    }

    /// It will have gone wrong, whatever it ends with.
    pub fn failed(&mut self, why: impl Into<String>) {
        self.said = Some(Said::Failed(why.into()));
    }

    /// It ended: well, or with an error, whose reason is its type and not what it says, which may be a person's or a provider's
    /// words.
    pub fn end<T, E>(mut self, how: &Result<T, E>) {
        self.tell(how.as_ref().err().map(|_| without_paths(std::any::type_name::<E>())));
    }

    /// It wasn't one of these after all, such as when there was nothing to do.
    pub fn leave_out(mut self) {
        self.more = None;
    }

    fn tell(&mut self, failed: Option<String>) {
        let Some(said) = self.more.take() else { return };
        let took = self.began.elapsed();
        let timed = match self.metric.unit {
            Some("ms") => more().took(took),
            Some("s") => more().value(took.as_secs_f64()),
            _ => more(),
        };
        let more = timed.and(said);
        match (self.said.take(), failed) {
            (Some(Said::Refused(why)), _) => self.metric.refused(why, more),
            (Some(Said::Failed(why)), _) | (None, Some(why)) => self.metric.failed(why, more),
            (None, None) => self.metric.ok(more),
        }
    }
}

/// A type's name without the module of anything in it: `(Lost, [Error; 2])`.
fn without_paths(name: &str) -> String {
    let mut parts = name.split("::");
    let mut out = parts.next().unwrap_or_default().to_string();
    for part in parts {
        // The word that ends right before a `::` is a module
        out.truncate(out.trim_end_matches(|c: char| c.is_alphanumeric() || c == '_').len());
        out.push_str(part);
    }
    out
}

impl Drop for Run<'_> {
    fn drop(&mut self) {
        let why = if std::thread::panicking() { "it panicked" } else { "it ended without a word" };
        self.tell(Some(why.to_string()));
    }
}
