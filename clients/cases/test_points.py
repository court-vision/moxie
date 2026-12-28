"""What a client says a metric is, and what a point of it says."""

import re
from datetime import datetime, timedelta, timezone
from typing import Any

import pytest

from clients import Player, Proxy, until

RULE = {"count": 3, "across": "team", "level": "critical", "title": "Moves fail", "do": "Look at one."}


def points(player: Player, proxy: Proxy) -> list[dict[str, Any]]:
    assert player("flush", timeout=10)["taken"]
    return proxy.points


def test_what_it_measures(player: Player, proxy: Proxy):
    player("metric", name="test.move", about="A move we sent", subject="source", unit="ms", alerts=[RULE])
    player("check", name="test.board", about="A board has enough prices", subject="board", level="warning", advice="See the Model page.")
    player("metric", name="job.run", about="A run", alerts=[
        {"count": 9, "level": "critical", "title": "It fails", "do": "Look.", "subjects": ["b", "a"]},
        {"count": 2, "level": "warning", "title": "It fails", "do": "Look."}])
    player.start(proxy.url, "plain")
    until(lambda: proxy.said, "the start")
    said = proxy.said[0]
    assert said["service"] == "backend" and not said.get("adds")
    assert said["metrics"] == [
        {"name": "job.run", "about": "A run", "rules": [
            {"kind": "in_a_row", "count": 9, "level": "critical", "title": "It fails", "do": "Look.", "subjects": ["a", "b"]},
            {"kind": "in_a_row", "count": 2, "level": "warning", "title": "It fails", "do": "Look."}]},
        {"name": "metrics.lost", "about": "Points that were let go of because nothing took them for too long", "unit": "points",
         "rules": [{"kind": "in_a_row", "count": 1, "level": "warning", "title": "Some metrics were lost",
                    "do": "The totals of that time are too low. See what kept the metrics proxy from answering."}]},
        {"name": "plain", "about": "A thing", "subject": "which"},
        {"name": "test.board", "about": "A board has enough prices", "subject": "board", "rules": [
            {"kind": "in_a_row", "count": 1, "level": "warning", "title": "Not so: a board has enough prices", "do": "See the Model page."}]},
        {"name": "test.move", "about": "A move we sent", "subject": "source", "unit": "ms", "rules": [{"kind": "in_a_row", **RULE}]}]


OFTEN = {"kind": "often", "count": 10, "of": 50, "level": "warning", "title": "It often fails", "do": "Look."}
OVER = {"kind": "over", "count": 5, "of": 20, "limit": 8000.5, "level": "warning", "title": "It is slow", "do": "Look."}
SILENT = {"kind": "silent", "hours": 26, "level": "critical", "title": "It no longer runs", "do": "Look."}


def test_the_other_kinds_of_rule(player: Player, proxy: Proxy):
    player("metric", name="engine.build", about="A build", alerts=[RULE, {**OFTEN, "subjects": ["b", "a"]}, OFTEN, OVER, SILENT])
    player.start(proxy.url)
    until(lambda: proxy.said, "the start")
    assert proxy.said[0]["metrics"][0]["rules"] == [
        {"kind": "in_a_row", **RULE}, {**OFTEN, "subjects": ["a", "b"]}, OFTEN, OVER, {**SILENT, "count": 1}]


@pytest.mark.parametrize("wrong", [
    {"name": "ESPN move"}, {"name": "espn-move"}, {"name": ".x"}, {"name": "x" * 65}, {"about": "x" * 301}, {"subject": "x" * 65},
    {"unit": "x" * 17}, {"alerts": [{**RULE, "title": "x" * 121}]}, {"alerts": [{**RULE, "do": "x" * 501}]},
    {"alerts": [RULE, {"count": 1, "level": "warning", "title": "t", "do": "d", "subjects": ["a"]}]},
    {"alerts": [{"count": 1, "level": "warning", "title": "t", "do": "d", "subjects": [str(i) for i in range(201)]}]},
    {"alerts": [{**RULE, "count": 0}]}, {"alerts": [{**RULE, "count": 101}]},
    {"alerts": [{**OFTEN, "of": 9}]}, {"alerts": [{**OFTEN, "of": 501}]}, {"alerts": [{**OVER, "of": 4}]},
    {"alerts": [{**SILENT, "hours": 0}]}, {"alerts": [{**SILENT, "hours": 337}]}, {"alerts": [{**SILENT, "title": "x" * 121}]},
    {"alerts": [{**OFTEN, "subjects": [str(i) for i in range(201)]}]},
], ids=lambda wrong: next(iter(wrong)))
def test_a_metric_that_the_proxy_would_refuse(player: Player, wrong: dict[str, Any]):
    assert "error" in player.tell("metric", **{"name": "test.wrong", "about": "A thing", **wrong})


def test_the_same_metric_twice(player: Player):
    player("metric", name="test.move", about="A move we sent", alerts=[RULE])
    player("metric", name="test.move", about="A move we sent", alerts=[RULE])
    assert "declared twice" in player.tell("metric", name="test.move", about="Something else")["error"]


def test_a_point(player: Player, proxy: Proxy):
    player("metric", name="test.move", about="A move we sent", subject="source", unit="ms")
    player.start(proxy.url)
    before = datetime.now(timezone.utc)
    player("ok", name="test.move", subject="pickup", value=812.5, labels={"team": 25, "lane": None}, at="2026-12-25T12:00:00Z")
    player("refused", name="test.move", subject="pickup", why="roster is full", labels={"team": "24"})
    player("failed", name="test.move", why="ESPN gave no reason", detail={"ids": [1, 2], "none": None})
    first, second, third = points(player, proxy)
    assert datetime.fromisoformat(first.pop("at")) == datetime(2026, 12, 25, 12, tzinfo=timezone.utc)
    when = datetime.fromisoformat(second.pop("at"))
    assert before - timedelta(milliseconds=1) <= when <= datetime.now(timezone.utc) and when.utcoffset() == timedelta(0)
    third.pop("at")
    ids = [point.pop("id") for point in (first, second, third)]
    assert len(set(ids)) == 3 and all(re.fullmatch(r"[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}", i) for i in ids)
    assert first == {"metric": "test.move", "outcome": "ok", "subject": "pickup", "value": 812.5, "labels": {"team": "25"}}
    assert second == {"metric": "test.move", "outcome": "refused", "subject": "pickup", "why": "roster is full", "labels": {"team": "24"}}
    assert third == {"metric": "test.move", "outcome": "failed", "why": "ESPN gave no reason", "detail": {"ids": [1, 2], "none": None}}


def test_a_label_is_the_same_text_from_every_client(player: Player, proxy: Proxy):
    player("metric", name="test.move", about="A move we sent")
    player.start(proxy.url)
    player("ok", name="test.move", labels={"late": True, "own": False, "tries": 2, "days": 2.0, "share": 0.25,
                                                "least": 0.00001, "ms": 1000000.0, "most": 1e23})
    (point,) = points(player, proxy)
    assert point["labels"] == {"late": "true", "own": "false", "tries": "2", "days": "2", "share": "0.25", "least": "0.00001",
                               "ms": "1000000", "most": "1" + "0" * 23}


def test_a_check(player: Player, proxy: Proxy):
    player("check", name="test.board", about="A board has enough prices", subject="board", level="warning", advice="Look.")
    player.start(proxy.url)
    assert player("is", name="test.board", so=True, subject="points", value=300)["so"] is True
    assert player("is", name="test.board", so=False, subject="points", value=12)["so"] is False
    player("is", name="test.board", so=False, subject="points", value=1234.5)
    player("is", name="test.board", so=False, subject="points")
    player("is", name="test.board", so=False, subject="points", value=12, why="no board at all")
    assert [(p["outcome"], p.get("value"), p.get("why")) for p in points(player, proxy)] == [
        ("ok", 300, None), ("failed", 12, "saw 12"), ("failed", 1234.5, "saw 1234.5"), ("failed", None, "it isn't so"),
        ("failed", 12, "no board at all")]


def test_what_a_check_saw_is_the_same_text_from_every_client(player: Player, proxy: Proxy):
    player("check", name="test.board", about="A board has enough prices", level="warning", advice="Look.")
    player.start(proxy.url)
    saw = {0: "0", -3: "-3", 0.1234567: "0.123457", 0.0001: "0.0001", 0.0000123: "1.23e-05", 999999: "999999", 1000000: "1e+06",
           1234567: "1.23457e+06", 999999.7: "1e+06", 1.5e100: "1.5e+100"}
    for value in saw:
        player("is", name="test.board", so=False, value=value)
    assert [p.get("why") for p in points(player, proxy)] == [f"saw {text}" for text in saw.values()]
