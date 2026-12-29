"""What a service measures: a metric, the rules that make an alert of it, a run, which times something and says how it ended, and
a check, which is a metric that is true or false."""

from __future__ import annotations

import json
import logging
import math
import re
import time
import uuid
from collections.abc import Iterable, Sequence
from datetime import datetime, timezone
from decimal import Decimal, InvalidOperation
from types import TracebackType
from typing import Any, Optional

from typestry import metrics

from metrics_client import client

log = logging.getLogger("metrics_client")

NAME = re.compile(r"[a-z][a-z0-9_]*(\.[a-z0-9_]+)*")
LONGEST = {"name": 64, "about": 300, "subject": 64, "unit": 16, "across": 64, "title": 120, "do": 500}     # as the contract has it
MOST = {"count": 100, "of": 500, "hours": 336}
MOST_SUBJECTS = 200
PER_SECOND = {"ms": 1000, "s": 1}       # the units that a run can tell its own value in
ONCE = uuid.UUID("6f0c3b0e-3d0b-5c0a-9a52-6d0d1b7b5a11")   # the same in every language's client


def in_a_row(count: int, *, level: metrics.Level, title: str, do: str, across: Optional[str] = None,
             subjects: Iterable[str] = ()) -> metrics.Rule:
    """An alert once so many have failed one after another. `across` names a label: the failures then have to come from
    so many different ones of it, whatever their subject. It may be the metric's own word for its subjects too. `subjects`
    says which ones the rule is for: a rule without any is for those that no other rule of its kind names. `do` says what to
    do about it, and an alert that can't say so is noise."""
    rule: metrics.Rule = {"kind": "in_a_row", "count": count, "level": level, "title": title, "do": do}
    if across:
        rule["across"] = across
    return _named(rule, subjects)


def often(count: int, *, of: int, level: metrics.Level, title: str, do: str, subjects: Iterable[str] = ()) -> metrics.Rule:
    """An alert once so many of the last `of` have failed, whatever went well in between. It closes once there are half as
    many. A refusal isn't one of them, and neither is what is more than a week ago."""
    return _named({"kind": "often", "count": count, "of": of, "level": level, "title": title, "do": do}, subjects)


def over(limit: float, *, count: int, of: int, level: metrics.Level, title: str, do: str,
         subjects: Iterable[str] = ()) -> metrics.Rule:
    """An alert once so many of the last `of` that went well had a value over the limit, in the metric's unit: it works, and
    it is slow. It closes once there are half as many."""
    return _named({"kind": "over", "limit": limit, "count": count, "of": of, "level": level, "title": title, "do": do}, subjects)


def silent(hours: int, *, level: metrics.Level, title: str, do: str, subjects: Iterable[str] = ()) -> metrics.Rule:
    """An alert once nothing has come for so many hours, not even a failure: it no longer runs. The next one closes it. For
    what runs all year, and what runs once a day needs more than 24. Without `subjects` it is about all of them together."""
    return _named({"kind": "silent", "count": 1, "hours": hours, "level": level, "title": title, "do": do}, subjects)


def _named(rule: metrics.Rule, subjects: Iterable[str]) -> metrics.Rule:
    if named := sorted(subjects):
        rule["subjects"] = named
    return rule


def _wrong(rule: metrics.Rule) -> Optional[str]:
    """What the proxy wouldn't take of a rule."""
    for what, most in MOST.items():
        if not 1 <= rule.get(what, 1) <= most:
            return f"a rule's `{what}` is 1 to {most}"
    if rule["kind"] in ("often", "over") and rule.get("of", 0) < rule["count"]:
        return "a rule about the last ones looks at (`of`) as many as it counts, or more"
    if rule["kind"] == "over" and not math.isfinite(rule.get("limit", math.nan)):
        return "a rule's `limit` is a number"
    if rule["kind"] == "silent" and "hours" not in rule:
        return "a rule for silence says after how many `hours`"
    if rule["kind"] != "in_a_row" and rule.get("across"):
        return "a rule can go `across` a label only when it counts failures in a row"
    if len(rule.get("subjects", ())) > MOST_SUBJECTS:
        return f"a rule is for {MOST_SUBJECTS} subjects at most. One without any is for all the others"
    return None


class Metric:
    """One thing that a service measures. Make it with `metric`."""

    def __init__(self, name: str, about: str, *, subject: str = "", unit: str = "",
                 alert: metrics.Rule | Sequence[metrics.Rule] = ()) -> None:
        if not NAME.fullmatch(name):
            raise ValueError(f"{name!r} is not a metric's name: lower-case words with dots between, such as job.run")
        self.name = name
        self.subject = subject
        self.unit = unit
        self.said: metrics.Metric = {"name": name, "about": about}
        if subject:
            self.said["subject"] = subject
        if unit:
            self.said["unit"] = unit
        rules = [alert] if isinstance(alert, dict) else list(alert)
        if rules:
            self.said["rules"] = rules
        # The proxy refuses a list with one such thing in it, and then no rule of the service is looked at
        for rule in rules:
            if wrong := _wrong(rule):
                raise ValueError(f"{name}: {wrong}")
        for said in (self.said, *rules):
            for what, most in LONGEST.items():
                if len(said.get(what, "")) > most:
                    raise ValueError(f"{name}: its `{what}` is longer than {most} characters")
        rows = [rule for rule in rules if rule["kind"] == "in_a_row"]
        if any(rule.get("across") for rule in rows) and any(rule.get("subjects") for rule in rows):
            raise ValueError(f"{name}: a rule across a label and a rule for some subjects can't be on one metric")
        client.know(self.said)

    # `once` is for what may be said more than once and should count once, such as somebody's first visit of a day: the
    # point's id is made from it, and the proxy keeps one point of an id each day (UTC, by `at`). Nobody can read it back.

    def ok(self, *, value: Optional[float] = None, detail: Any = None, at: Optional[datetime] = None,
           once: Optional[str] = None, **labels: Any) -> None:
        """It went as it should."""
        self._add("ok", None, value, detail, at, once, labels)

    def refused(self, why: str, *, value: Optional[float] = None, detail: Any = None, at: Optional[datetime] = None,
                once: Optional[str] = None, **labels: Any) -> None:
        """A normal no. It is counted, and no rule takes it for a failure."""
        self._add("refused", why, value, detail, at, once, labels)

    def failed(self, why: str, *, value: Optional[float] = None, detail: Any = None, at: Optional[datetime] = None,
               once: Optional[str] = None, **labels: Any) -> None:
        """It went wrong. This is sent at once."""
        self._add("failed", why, value, detail, at, once, labels)

    def timed(self, *, refused: type[Exception] | tuple[type[Exception], ...] = (), **labels: Any) -> Run:
        """Times what runs inside it, and says how that ended:

            with MOVES.timed(source="pickup", team=25, refused=RosterFull) as run:
                ...
                run.say(lane=lane)

        It went well unless an exception leaves it, which goes on as if this weren't here. One of the types in `refused` is a
        normal no. Any other has failed, with its type's name for a reason: what it says may be a person's or a provider's
        words. `run` has more to say, where that isn't enough. The value is how long it took, if the unit is ms or s. A task
        that is cancelled was called off, which is a normal no, so what gives up after some seconds goes inside of this."""
        return Run(self, refused, labels)

    def _add(self, outcome: metrics.Outcome, why: Optional[str], value: Optional[float], detail: Any,
             at: Optional[datetime], once: Optional[str], labels: dict[str, Any]) -> None:
        try:
            client.add(self._point(outcome, why, value, detail, at, once, labels))
        except Exception:  # what is measured must never notice that it is
            log.exception("metric_not_recorded: %s", self.name)

    def _point(self, outcome: metrics.Outcome, why: Optional[str], value: Optional[float], detail: Any,
               at: Optional[datetime], once: Optional[str], labels: dict[str, Any]) -> metrics.Point:
        when = at or datetime.now(timezone.utc)
        number = _number(value)
        if when.tzinfo is None:
            raise ValueError("`at` has no time zone")
        made = uuid.uuid5(ONCE, f"{self.name} {outcome} {once}") if once else uuid.uuid4()
        point: metrics.Point = {"id": str(made), "at": when.isoformat(), "metric": self.name, "outcome": outcome}
        if self.subject and (which := labels.pop(self.subject, None)) is not None:
            point["subject"] = _text(which)
        if said := {name: _text(label) for name, label in labels.items() if label is not None}:
            point["labels"] = said
        if why:
            point["why"] = why
        if number is not None:
            point["value"] = number
        if detail is not None:
            point["detail"] = _plain(detail)
        return point


class Run:
    """Something that is being timed. `Metric.timed` makes one, and leaving it says how it ended, once."""

    def __init__(self, metric: Metric, refused: type[Exception] | tuple[type[Exception], ...], labels: dict[str, Any]) -> None:
        self._metric = metric
        self._no = refused
        self._labels = labels
        self._again()

    def _again(self) -> None:
        """Nothing is said of it yet, or of the next time that it is used."""
        self._more: dict[str, Any] = {}
        self._later: dict[str, Any] = {}        # labels that were known later
        self._ended: Optional[tuple[metrics.Outcome, str]] = None
        self._left_out = False
        self._began = time.perf_counter()

    def refused(self, why: str) -> None:
        """It was a normal no, whether or not an exception says so too."""
        self._ended = ("refused", why)

    def failed(self, why: str) -> None:
        """It went wrong, whether or not an exception says so too."""
        self._ended = ("failed", why)

    def say(self, *, value: Optional[float] = None, detail: Any = None, once: Optional[str] = None, **labels: Any) -> None:
        """What else there is to say of it, once that is known. A `value` stands in for how long it took."""
        said = {"value": value, "detail": detail, "once": once}
        self._more.update({name: one for name, one in said.items() if one is not None})
        self._later.update(labels)

    def leave_out(self) -> None:
        """It wasn't one of these after all, such as when there was nothing to do."""
        self._left_out = True

    def __enter__(self) -> Run:
        self._began = time.perf_counter()
        return self

    def __exit__(self, kind: Optional[type[BaseException]], error: Optional[BaseException], trace: Optional[TracebackType]) -> None:
        took = time.perf_counter() - self._began
        try:
            if self._left_out:
                return
            more: dict[str, Any] = {"value": None, "detail": None, "once": None}
            if self._metric.unit in PER_SECOND:
                more["value"] = took * PER_SECOND[self._metric.unit]
            outcome, why = self._ended or self._by(kind)
            self._metric._add(outcome, why, at=None, labels={**self._labels, **self._later}, **{**more, **self._more})
        except Exception:
            log.exception("metric_not_recorded: %s", self._metric.name)
        finally:
            self._again()

    def _by(self, kind: Optional[type[BaseException]]) -> tuple[metrics.Outcome, Optional[str]]:
        """How it ended, by the exception that left it."""
        if kind is None:
            return "ok", None
        if not issubclass(kind, Exception):
            return "refused", "called off"
        return "refused" if issubclass(kind, self._no) else "failed", kind.__name__


class Check(Metric):
    """Something that should be true. Call it with whether it is."""

    def __call__(self, right: object, *, saw: Optional[float] = None, why: Optional[str] = None, detail: Any = None,
                 **labels: Any) -> bool:
        """Records it, and hands back whether it was right, so it can stand in an `if`. `saw` is the number it went by."""
        try:
            passed = bool(right)
        except Exception as odd:  # neither true nor false, such as an array
            passed, why = False, f"it can't be told: {type(odd).__name__}"
        if not passed and not why:
            number = _number(saw)
            why = "it isn't so" if number is None else f"saw {number:g}"
        self._add("ok" if passed else "failed", None if passed else why, saw, detail, None, None, labels)
        return passed


def metric(name: str, about: str, *, subject: str = "", unit: str = "",
           alert: metrics.Rule | Sequence[metrics.Rule] = ()) -> Metric:
    """Declares one, at the top of the module it is about. `about` says what one point of it is, `subject` names the
    keyword that says which one (the job, the route), and `unit` what its value is in."""
    return Metric(name, about, subject=subject, unit=unit, alert=alert)


def check(name: str, about: str, *, level: metrics.Level, do: str, subject: str = "", unit: str = "",
          title: Optional[str] = None, in_a_row_of: int = 1) -> Check:
    """Declares a check: a metric whose first failure is an alert, or a few in a row."""
    return Check(name, about, subject=subject, unit=unit, alert=in_a_row(
        in_a_row_of, level=level, title=title or _cut(f"Not so: {about[:1].lower()}{about[1:]}", LONGEST["title"]), do=do))


def _cut(text: str, most: int) -> str:
    return text if len(text) <= most else text[:most - 1] + "…"


def _number(value: Any) -> Optional[float]:
    """The value as JSON has a number, if it is one."""
    try:
        number = float(value)
    except Exception:  # whatever it is, it isn't one
        return None
    return number if math.isfinite(number) else None


def _text(label: Any) -> str:
    """A label as every language's client writes it: `true` and `2`, where Python has `True` and `2.0`."""
    if isinstance(label, bool):
        return "true" if label else "false"
    text = str(label)
    if isinstance(label, float) and math.isfinite(label):
        try:
            return f"{Decimal(text):f}".removesuffix(".0")
        except InvalidOperation:    # a kind of float that has words of its own, such as an enum's
            pass
    return text


def _plain(detail: Any) -> Any:
    """The detail as JSON has it, or as text where JSON can't."""
    try:
        return json.loads(json.dumps(detail, default=str, allow_nan=False))
    except (TypeError, ValueError):
        return repr(detail)[:2000]
