"""What a service writes in its code, and the points that come of it."""

import asyncio
import time
from datetime import datetime, timezone
from enum import Enum
from typing import Any

import pytest

from metrics_client import check, in_a_row, metric, often, over, recording, silent

MOVES = metric("test.move", "A move we sent", subject="source", unit="ms", alert=in_a_row(
    3, across="team", level="critical", title="Moves fail", do="Look at one."))
PRICES = check("test.prices", "A board has enough prices", subject="board", level="warning", do="See the Model page.")


def test_what_it_says_it_is():
    assert MOVES.said == {
        "name": "test.move", "about": "A move we sent", "subject": "source", "unit": "ms",
        "rules": [{"kind": "in_a_row", "count": 3, "across": "team", "level": "critical", "title": "Moves fail", "do": "Look at one."}]}
    assert PRICES.said.get("rules") == [
        {"kind": "in_a_row", "count": 1, "level": "warning", "title": "Not so: a board has enough prices", "do": "See the Model page."}]


def test_a_point():
    at = datetime(2026, 12, 25, 12, tzinfo=timezone.utc)
    with recording() as points:
        MOVES.ok(source="pickup", team=25, value=812, at=at)
        MOVES.refused("roster is full", source="pickup", team=25, lane=None)
        MOVES.failed("ESPN gave no reason", team=25, detail={"at": at, "ids": (1, 2)})
    first, second, third = points
    assert first == {"id": first["id"], "at": "2026-12-25T12:00:00+00:00", "metric": "test.move", "outcome": "ok",
                     "subject": "pickup", "labels": {"team": "25"}, "value": 812.0}
    assert (second["outcome"], second.get("why"), second.get("labels")) == ("refused", "roster is full", {"team": "25"})
    assert "subject" not in third and third.get("detail") == {"at": "2026-12-25 12:00:00+00:00", "ids": [1, 2]}
    assert len({p["id"] for p in points}) == 3


def test_what_counts_once():
    with recording() as points:
        for once in ("24 2026-12-28", "24 2026-12-28", "24 2026-12-29", None, None, "", ""):
            MOVES.ok(once=once)
        MOVES.refused("full", once="24 2026-12-28")
    first, again, *others = (p["id"] for p in points)
    assert first == again == "c3b577b4-68f3-567e-946b-df52e64881a0" and len({first, *others}) == 7


def test_a_check_hands_back_what_it_was_given():
    with recording() as points:
        assert PRICES(300, board="points", saw=300) is True
        assert PRICES(None, board="categories", saw=12) is False
        assert PRICES(False, board="categories", why="no board at all") is False
    assert [(p["outcome"], p.get("subject"), p.get("value"), p.get("why")) for p in points] == [
        ("ok", "points", 300.0, None), ("failed", "categories", 12.0, "saw 12"), ("failed", "categories", None, "no board at all")]


class Broken:
    """Nothing that Python asks of it works."""

    def fails(self) -> Any:
        raise RuntimeError("broken")

    __bool__ = __float__ = __str__ = fails


@pytest.mark.parametrize("odd", [float("nan"), float("inf"), "twelve", object(), Broken()])
def test_it_never_raises(odd: Any):
    with recording() as points:
        MOVES.failed("no", source=odd, value=odd, detail=odd, team=odd)
        MOVES.ok(at=datetime(2026, 12, 25))     # no time zone
        assert PRICES(False, board="points", saw=odd) is False
        MOVES.ok(source="pickup")
    assert points[-1].get("subject") == "pickup"
    assert all("value" not in p for p in points)
    assert [p.get("why") for p in points if p["metric"] == "test.prices"] == ["it isn't so"]


def test_a_check_of_something_that_is_neither():
    with recording() as points:
        assert PRICES(Broken(), board="points", saw=3) is False
    assert [(p["outcome"], p.get("why"), p.get("value")) for p in points] == [("failed", "it can't be told: RuntimeError", 3.0)]


def test_a_number_with_words_of_its_own_keeps_them():
    class Share(float, Enum):
        HALF = 0.5
    with recording() as points:
        MOVES.ok(share=Share.HALF)
    assert [p.get("labels") for p in points] == [{"share": "Share.HALF"}]


def test_a_name_that_isnt_one_or_that_is_taken():
    for name in ("ESPN move", "espn-move", "", ".x", "x" * 65):
        with pytest.raises(ValueError):
            metric(name, "a thing")
    metric("test.move", "A move we sent", subject="source", unit="ms", alert=MOVES.said.get("rules", []))    # the same again
    with pytest.raises(ValueError, match="declared twice"):
        metric("test.move", "Something else")


def test_a_text_that_the_contract_has_no_room_for():
    with pytest.raises(ValueError, match="`do` is longer than 500"):
        check("test.long", "A thing", level="warning", do="x" * 501)
    with pytest.raises(ValueError, match="`about` is longer than 300"):
        metric("test.long", "x" * 301)
    long = check("test.long", "A" + "b" * 299, level="warning", do="Look.")
    title = long.said.get("rules", [])[0]["title"]
    assert title.startswith("Not so: abb") and title.endswith("b…") and len(title) == 120


def test_a_rule_for_some_subjects():
    rule = in_a_row(9, subjects={"b", "a"}, level="critical", title="t", do="d")
    assert rule.get("subjects") == ["a", "b"] and "subjects" not in in_a_row(9, level="critical", title="t", do="d")
    with pytest.raises(ValueError, match="across a label"):
        metric("rules.clash", "x", alert=[rule, in_a_row(3, across="team", level="critical", title="t", do="d")])
    metric("rules.no_clash", "x", alert={**in_a_row(3, across="team", level="critical", title="t", do="d"), "subjects": []})
    with pytest.raises(ValueError, match="200 subjects at most"):
        metric("rules.many", "x", alert={**rule, "subjects": [str(i) for i in range(201)]})


def test_a_rule_that_the_proxy_wouldnt_take():
    more: Any = {"level": "warning", "title": "t", "do": "d"}
    endless: Any = {"kind": "silent", "count": 1, **more}
    across: Any = {**often(3, of=9, **more), "across": "team"}
    for wrong in (often(3, of=2, **more), over(1, count=3, of=2, **more), over(float("nan"), count=1, of=2, **more), silent(400, **more),
                  endless, across):
        with pytest.raises(ValueError, match="rules.wrong: a rule"):
            metric("rules.wrong", "x", alert=wrong)
    # Only rules for so many in a row can't have one across a label beside one for some subjects
    metric("rules.fine", "x", alert=[in_a_row(3, across="team", **more), often(3, of=9, subjects=["a"], **more), silent(26, **more)])


def test_what_is_timed_goes_on_as_if_it_werent():
    class Full(Exception): ...

    def send(error: BaseException | None) -> int:
        with MOVES.timed(source="pickup", refused=(Full, LookupError)):
            if error:
                raise error
            return 7

    with recording() as points:
        assert send(None) == 7
        for error in (Full("a name"), KeyError("a name"), ValueError("a name"), KeyboardInterrupt()):
            with pytest.raises(type(error)):
                send(error)
    assert [(p["outcome"], p.get("why")) for p in points] == [
        ("ok", None), ("refused", "Full"), ("refused", "KeyError"), ("failed", "ValueError"), ("refused", "called off")]


def test_a_timed_task_that_is_given_up():
    async def inside() -> None:
        async with asyncio.timeout(0.01):
            with MOVES.timed(source="given up outside"):
                await asyncio.sleep(1)

    async def around() -> None:
        with MOVES.timed(source="given up inside"):
            async with asyncio.timeout(0.01):
                await asyncio.sleep(1)

    with recording() as points:
        for one in (inside, around):
            with pytest.raises(TimeoutError):
                asyncio.run(one())
    assert [(p.get("subject"), p["outcome"], p.get("why")) for p in points] == [
        ("given up outside", "refused", "called off"), ("given up inside", "failed", "TimeoutError")]


def test_one_run_that_is_used_twice():
    with recording() as points:
        run = MOVES.timed(source="pickup", team=25)
        with run:
            time.sleep(0.02)
        with run:
            pass
    assert [(p.get("subject"), p.get("labels")) for p in points] == [("pickup", {"team": "25"})] * 2
    first, second = (p.get("value", 0) for p in points)
    assert second < 20 <= first


def test_what_is_said_of_a_run_is_for_one_use():
    with recording() as points:
        run = MOVES.timed(team=25)
        run.say(lane="early")
        with run:
            run.say(value=7, detail="more")
            run.failed("no answer")
        with run:
            run.leave_out()
        with run:
            pass
    first, second = points
    assert (first["outcome"], first.get("value"), first.get("labels")) == ("failed", 7, {"team": "25", "lane": "early"})
    assert (second["outcome"], second.get("labels"), "detail" in second) == ("ok", {"team": "25"}, False)
    assert second.get("value", 7) < 5


def test_timing_never_raises():
    odd: Any = "not a type"
    with recording() as points:
        with MOVES.timed(source=Broken(), refused=odd) as run:
            run.say(value=odd, detail=Broken(), team=Broken())
        with pytest.raises(ValueError), MOVES.timed(refused=odd):
            raise ValueError
        with MOVES.timed(source="pickup") as run:
            run.say(team=25)
            run.say(lane="late")
    assert [(p.get("subject"), p.get("labels")) for p in points] == [("pickup", {"team": "25", "lane": "late"})]
