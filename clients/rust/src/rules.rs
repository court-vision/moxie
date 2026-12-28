//! When a metric is a problem.

use crate::messages::{Level, Rule, RuleKind};
use crate::metric::characters;

/// What every rule says: how loud, what is wrong, what to do about it, and which subjects it is for.
#[derive(Clone, Copy)]
pub(crate) struct Says {
    pub(crate) level: Level,
    pub(crate) title: &'static str,
    pub(crate) what_to_do: &'static str,
    subjects: &'static [&'static str],
}

impl Says {
    const fn new(level: Level, title: &'static str, what_to_do: &'static str) -> Says {
        assert!(!title.is_empty() && characters(title) <= 120, "a rule's title is 1 to 120 characters");
        assert!(!what_to_do.is_empty() && characters(what_to_do) <= 500, "what to do about it is 1 to 500 characters");
        Says { level, title, what_to_do, subjects: &[] }
    }

    const fn only_for(mut self, subjects: &'static [&'static str]) -> Says {
        assert!(subjects.len() <= 200, "a rule is for 200 subjects at most. One without any is for all the others");
        self.subjects = subjects;
        self
    }

    fn rule(&self, kind: RuleKind, count: u32) -> Rule {
        let mut subjects: Vec<_> = self.subjects.iter().map(|one| one.to_string()).collect();
        subjects.sort();
        Rule {
            across: None,
            count: count.into(),
            r#do: self.what_to_do.to_string(),
            hours: None,
            kind,
            level: self.level,
            limit: None,
            of: None,
            subjects: (!subjects.is_empty()).then_some(subjects),
            title: self.title.to_string(),
        }
    }
}

/// An alert once so many have failed one after another.
#[derive(Clone, Copy)]
pub struct InARow {
    pub(crate) count: u32,
    pub(crate) says: Says,
    pub(crate) across: Option<&'static str>,
}

impl InARow {
    /// How many, how loud, what is wrong in a few words, and what to do about it: an alert that can't say so is noise.
    pub const fn new(count: u32, level: Level, title: &'static str, what_to_do: &'static str) -> InARow {
        assert!(count >= 1 && count <= 100, "a rule counts 1 to 100");
        InARow { count, says: Says::new(level, title, what_to_do), across: None }
    }

    /// The failures have to come from so many different ones of this label, whatever their subject.
    pub const fn across(mut self, label: &'static str) -> InARow {
        assert!(characters(label) <= 64, "a label's name is 64 characters at most");
        self.across = if label.is_empty() { None } else { Some(label) };
        self
    }

    /// The subjects the rule is for. A rule without any is for those that no other rule of its kind names.
    pub const fn only_for(mut self, subjects: &'static [&'static str]) -> InARow {
        self.says = self.says.only_for(subjects);
        self
    }

    pub(crate) const fn names_some(&self) -> bool {
        !self.says.subjects.is_empty()
    }

    pub(crate) fn rule(&self) -> Rule {
        Rule { across: self.across.map(str::to_string), ..self.says.rule(RuleKind::InARow, self.count) }
    }
}

/// An alert once so many of the last ones have failed, whatever went well in between. It closes once there are half as many. A
/// refusal isn't one of them, and neither is what is more than a week ago.
#[derive(Clone, Copy)]
pub struct Often {
    count: u32,
    of: u32,
    says: Says,
}

impl Often {
    /// How many of how many, how loud, what is wrong in a few words, and what to do about it.
    pub const fn new(count: u32, of: u32, level: Level, title: &'static str, what_to_do: &'static str) -> Often {
        assert!(count >= 1 && count <= 100, "a rule counts 1 to 100");
        assert!(of >= count && of <= 500, "a rule looks at as many as it counts, up to 500");
        Often { count, of, says: Says::new(level, title, what_to_do) }
    }

    /// The subjects the rule is for. A rule without any is for those that no other rule of its kind names.
    pub const fn only_for(mut self, subjects: &'static [&'static str]) -> Often {
        self.says = self.says.only_for(subjects);
        self
    }

    pub(crate) fn rule(&self) -> Rule {
        Rule { of: Some(self.of.into()), ..self.says.rule(RuleKind::Often, self.count) }
    }
}

/// An alert once so many of the last ones that went well had a value over a limit, in the metric's unit: it works, and it is
/// slow. It closes once there are half as many.
#[derive(Clone, Copy)]
pub struct Over {
    limit: f64,
    count: u32,
    of: u32,
    says: Says,
}

impl Over {
    /// The limit, how many of how many are over it, how loud, what is wrong in a few words, and what to do about it.
    pub const fn new(
        limit: f64,
        count: u32,
        of: u32,
        level: Level,
        title: &'static str,
        what_to_do: &'static str,
    ) -> Over {
        assert!(limit.is_finite(), "a rule's limit is a number");
        let Often { count, of, says } = Often::new(count, of, level, title, what_to_do);
        Over { limit, count, of, says }
    }

    /// The subjects the rule is for. A rule without any is for those that no other rule of its kind names.
    pub const fn only_for(mut self, subjects: &'static [&'static str]) -> Over {
        self.says = self.says.only_for(subjects);
        self
    }

    pub(crate) fn rule(&self) -> Rule {
        Rule { limit: Some(self.limit), of: Some(self.of.into()), ..self.says.rule(RuleKind::Over, self.count) }
    }
}

/// An alert once nothing has come for so many hours, not even a failure: it no longer runs. The next one closes it. It is for
/// what runs all year, and what runs once a day needs more than 24.
#[derive(Clone, Copy)]
pub struct Silent {
    hours: u32,
    says: Says,
}

impl Silent {
    /// How long, how loud, what is wrong in a few words, and what to do about it.
    pub const fn new(hours: u32, level: Level, title: &'static str, what_to_do: &'static str) -> Silent {
        assert!(hours >= 1 && hours <= 336, "a rule for silence waits 1 to 336 hours");
        Silent { hours, says: Says::new(level, title, what_to_do) }
    }

    /// The subjects the rule is for, each by itself. A rule without any is about all of them together.
    pub const fn only_for(mut self, subjects: &'static [&'static str]) -> Silent {
        self.says = self.says.only_for(subjects);
        self
    }

    pub(crate) fn rule(&self) -> Rule {
        Rule { hours: Some(self.hours.into()), ..self.says.rule(RuleKind::Silent, 1) }
    }
}
