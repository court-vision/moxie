//! What a metric, a check and a point are.

use std::collections::BTreeMap;
use std::fmt::Display;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use chrono::{DateTime, SecondsFormat};
use serde::Serialize;
use uuid::Uuid;

use crate::messages::{self, Level, Outcome, Point};
use crate::queue::PROCESS;

/// What a service can say that it measures: a [`Metric`] or a [`Check`].
pub trait Measured: Sync {
    #[doc(hidden)]
    fn name(&self) -> &'static str;
    #[doc(hidden)]
    fn says(&self) -> messages::Metric;
}

/// One thing that a service measures.
///
/// What the proxy has no room for is a panic here, which in a `static` is an error of the compiler. The proxy refuses a list
/// with one such metric in it, and then no rule of the service is looked at.
///
/// ```compile_fail
/// static MOVES: metrics_client::Metric = metrics_client::Metric::new("ESPN move", "A move we sent to ESPN");
/// ```
#[derive(Clone, Copy)]
pub struct Metric {
    name: &'static str,
    about: &'static str,
    subject: Option<&'static str>,
    unit: Option<&'static str>,
    alerts: &'static [InARow],
}

impl Metric {
    /// A name of lower-case words with dots between, such as `job.run`, and what one point of it is.
    pub const fn new(name: &'static str, about: &'static str) -> Metric {
        assert!(is_name(name), "a metric's name is lower-case words with dots between, such as job.run");
        assert!(name.len() <= 64, "a metric's name is 64 characters at most");
        assert!(!about.is_empty() && characters(about) <= 300, "what a metric is about is 1 to 300 characters");
        Metric { name, about, subject: None, unit: None, alerts: &[] }
    }

    /// What its subjects are: job, route, check.
    pub const fn subject(mut self, what: &'static str) -> Metric {
        assert!(characters(what) <= 64, "what a metric's subjects are is 64 characters at most");
        self.subject = Some(what);
        self
    }

    /// What its value is in.
    pub const fn unit(mut self, unit: &'static str) -> Metric {
        assert!(characters(unit) <= 16, "a unit is 16 characters at most");
        self.unit = Some(unit);
        self
    }

    /// When it is a problem.
    pub const fn alerts(mut self, alerts: &'static [InARow]) -> Metric {
        let (mut across, mut some, mut i) = (false, false, 0);
        while i < alerts.len() {
            across = across || alerts[i].across.is_some();
            some = some || !alerts[i].subjects.is_empty();
            i += 1;
        }
        assert!(!(across && some), "a rule across a label and a rule for some subjects can't be on one metric");
        self.alerts = alerts;
        self
    }

    /// It went as it should.
    pub fn ok(&self, more: More) {
        add(self, Outcome::Ok, None, more);
    }

    /// A normal no. It is counted, and no rule looks at it.
    pub fn refused(&self, why: impl Into<String>, more: More) {
        add(self, Outcome::Refused, Some(why.into()), more);
    }

    /// It went wrong. This is sent at once, and only this can open an alert.
    pub fn failed(&self, why: impl Into<String>, more: More) {
        add(self, Outcome::Failed, Some(why.into()), more);
    }
}

impl Measured for Metric {
    fn name(&self) -> &'static str {
        self.name
    }

    fn says(&self) -> messages::Metric {
        let rules: Vec<_> = self.alerts.iter().map(InARow::rule).collect();
        messages::Metric {
            about: self.about.to_string(),
            name: self.name.to_string(),
            rules: (!rules.is_empty()).then_some(rules),
            subject: self.subject.map(str::to_string),
            unit: self.unit.map(str::to_string),
        }
    }
}

/// An alert once so many have failed one after another.
#[derive(Clone, Copy)]
pub struct InARow {
    count: u32,
    level: Level,
    title: &'static str,
    what_to_do: &'static str,
    across: Option<&'static str>,
    subjects: &'static [&'static str],
}

impl InARow {
    /// How many, how loud, what is wrong in a few words, and what to do about it: an alert that can't say so is noise.
    pub const fn new(count: u32, level: Level, title: &'static str, what_to_do: &'static str) -> InARow {
        assert!(count >= 1 && count <= 100, "a rule is for 1 to 100 in a row");
        assert!(!title.is_empty() && characters(title) <= 120, "a rule's title is 1 to 120 characters");
        assert!(!what_to_do.is_empty() && characters(what_to_do) <= 500, "what to do about it is 1 to 500 characters");
        InARow { count, level, title, what_to_do, across: None, subjects: &[] }
    }

    /// The failures have to come from so many different ones of this label, whatever their subject.
    pub const fn across(mut self, label: &'static str) -> InARow {
        assert!(characters(label) <= 64, "a label's name is 64 characters at most");
        self.across = if label.is_empty() { None } else { Some(label) };
        self
    }

    /// The subjects the rule is for. A rule without any is for those that no other rule of the metric names.
    pub const fn only_for(mut self, subjects: &'static [&'static str]) -> InARow {
        assert!(subjects.len() <= 200, "a rule is for 200 subjects at most. One without any is for all the others");
        self.subjects = subjects;
        self
    }

    fn rule(&self) -> messages::Rule {
        let mut subjects: Vec<_> = self.subjects.iter().map(|one| one.to_string()).collect();
        subjects.sort();
        messages::Rule {
            across: self.across.map(str::to_string),
            count: self.count.into(),
            r#do: self.what_to_do.to_string(),
            kind: messages::RuleKind::InARow,
            level: self.level,
            subjects: (!subjects.is_empty()).then_some(subjects),
            title: self.title.to_string(),
        }
    }
}

/// Something that should be true: a metric whose first failure is an alert, or a few in a row.
#[derive(Clone, Copy)]
pub struct Check {
    metric: Metric,
    alert: InARow,
    titled: bool,
}

impl Check {
    /// Its name, what should be so, how loud it is when it isn't, and what to do about it then.
    pub const fn new(name: &'static str, about: &'static str, level: Level, what_to_do: &'static str) -> Check {
        Check { metric: Metric::new(name, about), alert: InARow::new(1, level, "Not so", what_to_do), titled: false }
    }

    /// What its subjects are.
    pub const fn subject(mut self, what: &'static str) -> Check {
        self.metric = self.metric.subject(what);
        self
    }

    /// What its value is in.
    pub const fn unit(mut self, unit: &'static str) -> Check {
        self.metric = self.metric.unit(unit);
        self
    }

    /// What is wrong, in a few words. Left out, it is made of what should be so.
    pub const fn title(mut self, title: &'static str) -> Check {
        self.alert = InARow::new(self.alert.count, self.alert.level, title, self.alert.what_to_do);
        self.titled = true;
        self
    }

    /// How many failures in a row are an alert. Left out, it is the first.
    pub const fn in_a_row(mut self, count: u32) -> Check {
        self.alert = InARow::new(count, self.alert.level, self.alert.title, self.alert.what_to_do);
        self
    }

    /// Records whether it is so, and hands that back, so it can stand in an `if`. Its value is the number it went by.
    pub fn is(&self, so: bool, mut more: More) -> bool {
        let why = more.why.take();
        if so {
            add(self, Outcome::Ok, None, more);
        } else {
            let why = why.unwrap_or_else(|| match more.value {
                Some(value) => format!("saw {}", short(value)),
                None => "it isn't so".to_string(),
            });
            add(self, Outcome::Failed, Some(why), more);
        }
        so
    }
}

impl Measured for Check {
    fn name(&self) -> &'static str {
        self.metric.name
    }

    fn says(&self) -> messages::Metric {
        let mut rule = self.alert.rule();
        if !self.titled {
            let mut about = self.metric.about.chars();
            let first = about.next().map(|first| first.to_lowercase().to_string()).unwrap_or_default();
            rule.title = cut(&format!("Not so: {first}{}", about.as_str()), 120);
        }
        messages::Metric { rules: Some(vec![rule]), ..self.metric.says() }
    }
}

/// What else there is to say of a point. [`on`] and [`more`] begin one.
#[derive(Clone, Debug, Default)]
pub struct More {
    subject: Option<String>,
    value: Option<f64>,
    labels: BTreeMap<String, String>,
    detail: Option<serde_json::Value>,
    at: Option<SystemTime>,
    once: Option<String>,
    why: Option<String>,
}

/// Which subject the point is of: the job, the route, the check.
pub fn on(subject: impl Into<String>) -> More {
    More { subject: Some(subject.into()).filter(|subject| !subject.is_empty()), ..More::default() }
}

/// For a point that is of no subject.
pub fn more() -> More {
    More::default()
}

impl More {
    /// The point's one number, in the metric's unit. One that isn't a number is left out.
    pub fn value(mut self, value: f64) -> More {
        self.value = Some(value).filter(|value| value.is_finite());
        self
    }

    /// A value in milliseconds.
    pub fn took(self, time: Duration) -> More {
        self.value(time.as_micros() as f64 / 1000.0)
    }

    /// Something else to tell points apart by: an id, or one of a small set.
    pub fn label(mut self, name: impl Into<String>, value: impl Display) -> More {
        self.labels.insert(name.into(), value.to_string());
        self
    }

    /// Anything that helps to look into it. Nothing reads it, and it holds ids, never names.
    pub fn detail(mut self, detail: impl Serialize) -> More {
        let detail = serde_json::to_value(detail).unwrap_or_else(|e| format!("JSON has no words for it: {e}").into());
        self.detail = Some(detail).filter(|detail| !detail.is_null());
        self
    }

    /// When it happened, where that isn't now.
    pub fn at(mut self, when: SystemTime) -> More {
        self.at = Some(when);
        self
    }

    /// Makes the point count once, however often it is sent: the proxy keeps one of those that say the same, for the same
    /// metric and outcome, on the same day (UTC, by its time). So how many people did something can be counted without saying
    /// who.
    pub fn once(mut self, text: impl Display) -> More {
        self.once = Some(text.to_string()).filter(|text| !text.is_empty());
        self
    }

    /// Why a check isn't so, where its value doesn't say. A metric's own `refused` and `failed` are told why, and don't look
    /// at this.
    pub fn why(mut self, why: impl Into<String>) -> More {
        self.why = Some(why.into()).filter(|why| !why.is_empty());
        self
    }
}

fn add(what: &dyn Measured, outcome: Outcome, why: Option<String>, more: More) {
    match point(what.name(), outcome, why, more) {
        Some(point) => PROCESS.add(what, point),
        None => tracing::error!(event = "metric_not_recorded", metric = what.name(), why = "its time isn't one"),
    }
}

/// One point, as the contract has it. None for a time that can't be written.
pub fn point(name: &str, outcome: Outcome, why: Option<String>, more: More) -> Option<Point> {
    let at = written(more.at.unwrap_or_else(SystemTime::now))?;
    let id = match more.once {
        None => Uuid::new_v4(),
        Some(text) => {
            let outcome = match outcome {
                Outcome::Ok => "ok",
                Outcome::Refused => "refused",
                Outcome::Failed => "failed",
            };
            Uuid::new_v5(&ONCES, format!("{name} {outcome} {text}").as_bytes())
        }
    };
    Some(Point {
        at,
        detail: more.detail,
        id: id.to_string(),
        labels: (!more.labels.is_empty()).then_some(more.labels),
        metric: name.to_string(),
        outcome,
        stands_for: None,
        subject: more.subject,
        value: more.value,
        why: why.filter(|why| !why.is_empty()),
    })
}

/// The same in every client, so what is said once is said once whoever says it.
const ONCES: Uuid = Uuid::from_u128(0x6f0c3b0e_3d0b_5c0a_9a52_6d0d1b7b5a11);

/// A time as the contract has it, in UTC. None for one before 1970 or after 9999.
fn written(at: SystemTime) -> Option<String> {
    let since = at.duration_since(UNIX_EPOCH).ok()?;
    let at = DateTime::from_timestamp(since.as_secs().try_into().ok()?, since.subsec_nanos())?;
    (at.format("%Y").to_string().len() == 4).then(|| at.to_rfc3339_opts(SecondsFormat::Micros, true))
}

/// A number to six digits, as `%g` has it in the other clients: `1.23457e+06` from a million on, `1.2e-05` under 0.0001.
fn short(value: f64) -> String {
    let rounded = format!("{value:.5e}");
    let Some((digits, power)) = rounded.split_once('e').and_then(|(d, p)| Some((d, p.parse::<i32>().ok()?))) else {
        return value.to_string(); // it isn't a finite number
    };
    if (-4..6).contains(&power) {
        return rounded.parse::<f64>().unwrap_or(value).to_string();
    }
    let digits = digits.trim_end_matches('0').trim_end_matches('.');
    format!("{digits}e{}{:02}", if power < 0 { '-' } else { '+' }, power.abs())
}

/// Keeps the start of a text that is too long.
fn cut(text: &str, most: usize) -> String {
    if text.chars().count() <= most {
        return text.to_string();
    }
    text.chars().take(most - 1).chain(['…']).collect()
}

const fn characters(text: &str) -> usize {
    let (bytes, mut i, mut count) = (text.as_bytes(), 0, 0);
    while i < bytes.len() {
        if bytes[i] & 0xC0 != 0x80 {
            count += 1;
        }
        i += 1;
    }
    count
}

/// `[a-z][a-z0-9_]*(\.[a-z0-9_]+)*`
const fn is_name(name: &str) -> bool {
    let (bytes, mut i, mut before) = (name.as_bytes(), 0, b'.');
    if bytes.is_empty() || !bytes[0].is_ascii_lowercase() {
        return false;
    }
    while i < bytes.len() {
        match bytes[i] {
            b'.' if before == b'.' => return false,
            b'a'..=b'z' | b'0'..=b'9' | b'_' | b'.' => before = bytes[i],
            _ => return false,
        }
        i += 1;
    }
    before != b'.'
}
