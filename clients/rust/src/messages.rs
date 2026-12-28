// Generated from this repo's own API by typestry (python -m gen types). Do not edit.
#![allow(clippy::all, dead_code)]

/// How an object is read: each field by its name, the default of one that isn't there, and past one that isn't known.
macro_rules! reads {
    (@word $field:ident) => { stringify!($field) };
    (@word $field:ident $word:literal) => { $word };
    ($name:ident { $($field:ident $(= $word:literal)?),* }) => {
        impl<'de> serde::Deserialize<'de> for $name {
            fn deserialize<D: serde::Deserializer<'de>>(from: D) -> Result<Self, D::Error> {
                struct Object;
                impl<'de> serde::de::Visitor<'de> for Object {
                    type Value = $name;
                    fn expecting(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
                        f.write_str(concat!("an object, ", stringify!($name)))
                    }
                    #[allow(unused_mut)]
                    fn visit_map<A: serde::de::MapAccess<'de>>(self, mut map: A) -> Result<$name, A::Error> {
                        let mut read = $name::default();
                        while let Some(name) = map.next_key::<String>()? {
                            match name.as_str() {
                                $(reads!(@word $field $($word)?) => read.$field = map.next_value()?,)*
                                _ => drop(map.next_value::<serde::de::IgnoredAny>()?),
                            }
                        }
                        Ok(read)
                    }
                }
                from.deserialize_map(Object)
            }
        }
    };
}

pub const KNOW_METRICS: (&str, &str) = ("POST", "/v1/metrics");

pub const TAKE_POINTS: (&str, &str) = ("POST", "/v1/points");

#[derive(Debug, Clone, PartialEq, serde::Serialize)]
pub struct Metrics {
    /// These come on top of what the service said before. Left out, they are all of them, and one
    /// that is missing is no longer measured.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub adds: Option<bool>,
    pub metrics: Vec<Metric>,
    pub service: String,
}

#[derive(Debug, Clone, PartialEq, serde::Serialize)]
pub struct Metric {
    /// What one point of it is.
    pub about: String,
    pub name: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub rules: Option<Vec<Rule>>,
    /// What its subjects are: job, route, check.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub subject: Option<String>,
    /// What its value is in: ms, rows, usd.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub unit: Option<String>,
}

#[derive(Debug, Clone, PartialEq, serde::Serialize)]
pub struct Rule {
    /// For in_a_row: a label. The failures then have to come from so many different ones of it,
    /// whatever their subject. Left out, each subject is looked at by itself.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub across: Option<String>,
    /// How many make a problem: in a row, or for often and over among the last ones. 1 for silent.
    pub count: i64,
    /// What to do about it. An alert that can't say so is noise.
    pub r#do: String,
    /// For silent: how long nothing may come.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub hours: Option<i64>,
    pub kind: RuleKind,
    pub level: Level,
    /// For over: the most that a value should be, in the metric's unit.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub limit: Option<f64>,
    /// For often and over: how many of the last ones are looked at, a week back at most. One that
    /// was refused isn't among them.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub of: Option<i64>,
    /// Which subjects it is for. A rule that names none is for every subject that no other rule of
    /// its kind names, and one for silence that names none is for all of them together. A metric
    /// with a rule that goes across a label has no other in_a_row that names any.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub subjects: Option<Vec<String>>,
    /// What is wrong, in a few words.
    pub title: String,
}

/// What a rule looks for.
#[derive(Debug, Clone, PartialEq, Copy, Eq, Hash, serde::Serialize)]
pub enum RuleKind {
    /// So many failures one after another, with nothing that went well in between.
    #[serde(rename = "in_a_row")]
    InARow,
    /// So many failures among the last ones, whatever went well in between. It is over once there
    /// are half as many.
    #[serde(rename = "often")]
    Often,
    /// So many of the last ones that went well had a value over a limit: it works, and it is slow.
    /// It is over once there are half as many.
    #[serde(rename = "over")]
    Over,
    /// Nothing for so many hours, not even a failure: it no longer runs. The next one ends it.
    #[serde(rename = "silent")]
    Silent,
}

/// How loud an alert is.
#[derive(Debug, Clone, PartialEq, Copy, Eq, Hash, serde::Serialize)]
pub enum Level {
    /// Something to look at. It waits for the morning's email.
    #[serde(rename = "warning")]
    Warning,
    /// Something to stop for. It is sent at once, and so is the word that it recovered.
    #[serde(rename = "critical")]
    Critical,
}

#[derive(Debug, Clone, Default, PartialEq)]
pub struct MetricsKnown {
    pub pace: Pace,
}
reads! { MetricsKnown { pace } }

#[derive(Debug, Clone, Default, PartialEq)]
pub struct Pace {
    /// How many make a batch that doesn't wait.
    pub full: i64,
    /// How long to gather points before sending them.
    pub gather_ms: i64,
    /// How many to hold at most, while nothing takes them.
    pub hold: i64,
    /// By metric, what share of its successes to send, where that isn't all of them. Everything
    /// else is always sent.
    pub shares: Option<std::collections::BTreeMap<String, f64>>,
}
reads! { Pace { full, gather_ms, hold, shares } }

#[derive(Debug, Clone, PartialEq, serde::Serialize)]
pub struct Points {
    pub points: Vec<Point>,
    /// Who sends it.
    pub service: String,
}

#[derive(Debug, Clone, PartialEq, serde::Serialize)]
pub struct Point {
    /// When it happened, not when it was sent. (RFC 3339).
    pub at: String,
    /// Anything that helps to look into it. It is kept as it came. Nothing here goes by it. Whoever
    /// reads the totals can have an entry that is a map of numbers added up, by its name.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub detail: Option<serde_json::Value>,
    /// The sender makes it up, so a batch that is sent twice is kept once.
    pub id: String,
    /// What else to tell points apart by. Ids and small sets, never a name or an address.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub labels: Option<std::collections::BTreeMap<String, String>>,
    /// What was measured, such as job.run.
    pub metric: String,
    pub outcome: Outcome,
    /// How many it counts for, when the sender was asked to send only a share. 1 when it is left
    /// out.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub stands_for: Option<i64>,
    /// Which one of them: the job, the route, the check. One of a small set.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub subject: Option<String>,
    /// The one number, in the metric's unit.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub value: Option<f64>,
    /// Why it was refused or failed, in a line.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub why: Option<String>,
}

/// How the thing that a point is about went.
#[derive(Debug, Clone, PartialEq, Copy, Eq, Hash, serde::Serialize)]
pub enum Outcome {
    /// It went as it should.
    #[serde(rename = "ok")]
    Ok,
    /// A normal no. It is kept and counted, and no rule takes it for a failure.
    #[serde(rename = "refused")]
    Refused,
    /// It went wrong. The rules count these.
    #[serde(rename = "failed")]
    Failed,
}

#[derive(Debug, Clone, Default, PartialEq)]
pub struct PointsTaken {
    /// How many were here already, from a batch whose answer got lost.
    pub known: i64,
    /// How many were too old to keep, or from the future.
    pub left_out: i64,
    pub pace: Pace,
    pub saved: i64,
    /// Metrics in it that the service hasn't said anything about, so no rule was checked. Say what
    /// they are.
    pub unsaid: Option<Vec<String>>,
}
reads! { PointsTaken { known, left_out, pace, saved, unsaid } }
