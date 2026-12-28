"""What a service measures: a metric, the rule that makes an alert of it, and a check, which is a metric that is true or
false."""

from __future__ import annotations

import json
import logging
import math
import re
import uuid
from collections.abc import Iterable, Sequence
from datetime import datetime, timezone
from decimal import Decimal, InvalidOperation
from typing import Any, Optional

from typestry import metrics

from metrics_client import client

log = logging.getLogger("metrics_client")

NAME = re.compile(r"[a-z][a-z0-9_]*(\.[a-z0-9_]+)*")
LONGEST = {"name": 64, "about": 300, "subject": 64, "unit": 16, "across": 64, "title": 120, "do": 500}     # as the contract has it
MOST_SUBJECTS = 200
ONCE = uuid.UUID("6f0c3b0e-3d0b-5c0a-9a52-6d0d1b7b5a11")   # the same in every language's client


def in_a_row(count: int, *, level: metrics.Level, title: str, do: str, across: Optional[str] = None,
             subjects: Iterable[str] = ()) -> metrics.Rule:
    """An alert once so many have failed one after another. `across` names a label: the failures then have to come from
    so many different ones of it, whatever their subject. It may be the metric's own word for its subjects too. `subjects` says which ones the rule is for: a rule without any is
    for those that no other rule of the metric names. `do` says what to do about it, and an alert that can't say so is
    noise."""
    rule: metrics.Rule = {"kind": "in_a_row", "count": count, "level": level, "title": title, "do": do}
    if across:
        rule["across"] = across
    if named := sorted(subjects):
        rule["subjects"] = named
    return rule


class Metric:
    """One thing that a service measures. Make it with `metric`."""

    def __init__(self, name: str, about: str, *, subject: str = "", unit: str = "",
                 alert: metrics.Rule | Sequence[metrics.Rule] = ()) -> None:
        if not NAME.fullmatch(name):
            raise ValueError(f"{name!r} is not a metric's name: lower-case words with dots between, such as job.run")
        self.name = name
        self.subject = subject
        self.said: metrics.Metric = {"name": name, "about": about}
        if subject:
            self.said["subject"] = subject
        if unit:
            self.said["unit"] = unit
        rules = [alert] if isinstance(alert, dict) else list(alert)
        if rules:
            self.said["rules"] = rules
        # The proxy refuses a list with one of these too long in it, and then no rule of the service is looked at
        if any(len(rule.get("subjects", ())) > MOST_SUBJECTS for rule in rules):
            raise ValueError(f"{name}: a rule is for {MOST_SUBJECTS} subjects at most. One without any is for all the others")
        for said in (self.said, *rules):
            for what, most in LONGEST.items():
                if len(said.get(what, "")) > most:
                    raise ValueError(f"{name}: its `{what}` is longer than {most} characters")
        if any(rule.get("across") for rule in rules) and any(rule.get("subjects") for rule in rules):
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
        """A normal no. It is counted, and no rule looks at it."""
        self._add("refused", why, value, detail, at, once, labels)

    def failed(self, why: str, *, value: Optional[float] = None, detail: Any = None, at: Optional[datetime] = None,
               once: Optional[str] = None, **labels: Any) -> None:
        """It went wrong. This is sent at once, and only this can open an alert."""
        self._add("failed", why, value, detail, at, once, labels)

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
