"""When a client sends, what it does with an answer, and what it lets go of."""

import time
import uuid
from collections import Counter
from collections.abc import Callable
from typing import Any

import pytest

from clients import Player, Proxy, until

ONCES = uuid.UUID("6f0c3b0e-3d0b-5c0a-9a52-6d0d1b7b5a11")


def subjects(points: list[dict[str, Any]]) -> list[str]:
    return [point.get("subject", point["metric"]) for point in points]


def started(player: Player, proxy: Proxy, *known: str) -> None:
    """It has said what it measures, and read the answer: what comes in before that goes out right after it."""
    player.start(proxy.url, *known)
    until(lambda: proxy.said, "the start")
    time.sleep(0.1)


def test_what_it_starts_out_with(player: Player):
    assert player("defaults") == {"waits": [5, 10, 20, 40, 60], "pace": {"gather_ms": 5000, "full": 500, "hold": 5000}, "timeout": 20}


def test_it_says_what_it_measures_and_nothing_else(player: Player, proxy: Proxy):
    started(player, proxy, "m")
    assert proxy.asked == [("/v1/metrics", "Bearer secret")]


def test_a_success_waits_for_a_batch_and_a_failure_takes_it_along(player: Player, proxy: Proxy):
    started(player, proxy, "m")
    player("ok", name="m")
    player("refused", name="m", why="no")
    time.sleep(0.1)
    assert not proxy.tries
    player("failed", name="m", why="broken")
    until(lambda: proxy.batches, "the failure")
    assert [[p["outcome"] for p in batch] for batch in proxy.batches] == [["ok", "refused", "failed"]]


def test_a_failure_behind_a_full_batch_waits_for_nothing_either(player: Player, proxies: Callable[..., Proxy]):
    proxy = proxies(full=2)
    started(player, proxy, "m")
    proxy.always = 503
    player("ok", name="m", times=2)
    until(lambda: proxy.tries, "a try")
    player("failed", name="m", why="broken")
    proxy.always = None
    until(lambda: len(proxy.batches) == 2, "the failure")
    assert [[p["outcome"] for p in batch] for batch in proxy.batches] == [["ok", "ok"], ["failed"]]


def test_a_batch_goes_when_the_time_is_up_or_it_is_full(player: Player, proxies: Callable[..., Proxy]):
    proxy = proxies(gather_ms=30, full=3)
    started(player, proxy, "m")
    player("ok", name="m")
    until(lambda: proxy.batches, "the time")
    proxy.pace["gather_ms"] = 60_000
    player("ok", name="m")
    until(lambda: len(proxy.batches) == 2)      # the answer to this one says to gather for a minute
    for _ in range(7):
        player("ok", name="m")
    until(lambda: len(proxy.points) == 8, "two full batches")
    time.sleep(0.05)
    assert [len(batch) for batch in proxy.batches[2:]] == [3, 3]


@pytest.mark.parametrize("no", [None, 503, 500, 502, 401, 403, 429, 302])
def test_the_same_points_are_sent_until_they_are_taken(player: Player, proxy: Proxy, no: int | None):
    proxy.answers = [no, no, no]
    player.start(proxy.url, "m")
    player("failed", name="m", why="broken")
    until(lambda: proxy.batches, "the fourth try")
    assert len(proxy.tries) == 4 and all(batch == proxy.tries[0] for batch in proxy.tries)
    assert {path for path, _ in proxy.asked} == {"/v1/metrics", "/v1/points"}      # a redirect isn't followed


@pytest.mark.parametrize("no", [400, 404, 413, 422, b"<html>a page of something else</html>", b"{}"])
def test_a_batch_that_is_refused_is_let_go_of(player: Player, proxy: Proxy, no: int | bytes):
    proxy.answers = [no]
    player.start(proxy.url, "m")
    player("failed", name="m", why="broken", subject="bad")
    until(lambda: proxy.tries, "the first try")
    player("failed", name="m", why="broken", subject="good")
    until(lambda: "metrics.lost" in subjects(proxy.points), "that it was lost")
    assert [subjects(batch) for batch in proxy.tries] == [["bad"], ["good"], ["metrics.lost"]]
    lost = proxy.points[-1]
    assert (lost["outcome"], lost["value"], lost["why"]) == ("failed", 1, "1 points were let go of")


def test_what_nothing_takes_is_let_go_of_successes_first(player: Player, proxies: Callable[..., Proxy]):
    proxy = proxies(hold=5)
    proxy.answers = [503]
    player.start(proxy.url, "m", waits=(60,))
    player("failed", name="m", why="broken", subject="0")
    until(lambda: proxy.tries, "the first try")
    time.sleep(0.05)                            # until its answer is read
    for i, outcome in enumerate(["ok", "refused", "failed", "ok", "failed", "failed", "failed", "failed"], start=1):
        player(outcome, name="m", subject=str(i), why="w")
    player("stop", timeout=10)
    # The three that aren't failures, and then the oldest failure
    assert subjects(proxy.points) == ["3", "5", "6", "7", "8", "metrics.lost"] and proxy.points[-1]["value"] == 4


def test_a_share_of_the_successes(player: Player, proxies: Callable[..., Proxy]):
    proxy = proxies(shares={"busy": 0.3}, full=5000)
    started(player, proxy, "busy", "m")
    player("ok", name="busy", times=3000)
    player("refused", name="busy", why="no")
    player("ok", name="m")
    player("failed", name="busy", why="broken")
    until(lambda: proxy.batches)
    sent = [p for p in proxy.points if p["metric"] == "busy" and p["outcome"] == "ok"]
    assert 700 < len(sent) < 1100 and 2500 < sum(p["stands_for"] for p in sent) < 3500
    assert len([p for p in proxy.points if "stands_for" not in p]) == 3


def test_a_metric_that_comes_late_or_that_the_proxy_forgot(player: Player, proxy: Proxy):
    started(player, proxy, "m")
    player("ok", name="m")                      # which would wait for a minute
    player("metric", name="late", about="A thing")
    until(lambda: len(proxy.said) == 2, "saying it")
    assert [m["name"] for m in proxy.said[1]["metrics"]] == ["late"] and proxy.said[1]["adds"] is True
    proxy.answers = [{"unsaid": ["m", "of.another.build"]}]
    player("failed", name="m", why="broken")
    until(lambda: len(proxy.said) == 3, "saying it again")
    assert [m["name"] for m in proxy.said[2]["metrics"]] == ["m"] and proxy.said[2]["adds"] is True


def test_the_end_sends_what_there_is(player: Player, proxies: Callable[..., Proxy]):
    proxy = proxies(full=2)
    started(player, proxy, "m")
    player("ok", name="m", times=5)
    player("stop", timeout=10)
    assert [len(batch) for batch in proxy.batches] == [2, 2, 1]
    player("failed", name="m", why="broken")
    time.sleep(0.05)
    assert len(proxy.tries) == 3


def test_the_end_tries_once_more_and_waits_for_nothing(player: Player, proxy: Proxy):
    proxy.always = 503
    player.start(proxy.url, "m", waits=(60,))
    player("failed", name="m", why="broken")
    until(lambda: proxy.tries)
    time.sleep(0.05)
    began = time.monotonic()
    player("stop", timeout=10)
    assert time.monotonic() - began < 5 and len(proxy.tries) == 2


def test_a_flush(player: Player, proxies: Callable[..., Proxy]):
    proxy = proxies(full=2)
    started(player, proxy, "m")
    assert player("flush", timeout=0)["taken"]          # there is nothing to wait for
    player("ok", name="m", times=3)
    assert player("flush", timeout=10)["taken"] and len(proxy.points) == 3
    proxy.answers = [422]
    player("ok", name="m")
    assert not player("flush", timeout=10)["taken"]     # nobody took it
    player("ok", name="m")
    assert player("flush", timeout=10)["taken"]         # and that isn't held against the next
    proxy.always = 503
    player("ok", name="m")
    assert not player("flush", timeout=0.1)["taken"]


@pytest.mark.parametrize("where", [{}, {"url": ""}, {"token": ""}])
def test_without_an_address_nothing_is_kept(player: Player, proxy: Proxy, where: dict[str, str]):
    player("metric", name="m", about="A thing")
    if where:
        player("start", **{"service": "backend", "url": proxy.url, "token": "secret", **where})
    player("failed", name="m", why="broken")
    assert player("flush", timeout=0)["taken"]
    player("stop", timeout=1)
    assert not proxy.asked


@pytest.mark.needs("once")
def test_what_is_said_once(player: Player, proxy: Proxy):
    player.start(proxy.url, "test.move")
    for day in ("2026-12-28", "2026-12-28", "2026-12-29"):
        player("ok", name="test.move", once=f"24 {day}")
    player("failed", name="test.move", why="broken", once="24 2026-12-28")
    until(lambda: len(proxy.points) == 4)
    ids = [p["id"] for p in proxy.points]
    assert ids[0] == ids[1] == "c3b577b4-68f3-567e-946b-df52e64881a0" == str(uuid.uuid5(ONCES, "test.move ok 24 2026-12-28"))
    assert len(set(ids)) == 3


@pytest.mark.needs("once")
def test_a_share_of_what_is_said_once(player: Player, proxies: Callable[..., Proxy]):
    """Somebody who opens the app nine times has the chance to be in the share that somebody has who opens it once."""
    proxy = proxies(shares={"busy": 0.4}, full=5000)
    started(player, proxy, "busy", "m")
    for _ in range(3):
        for person in range(100):
            player("ok", name="busy", once=f"{person} 2026-12-28")
    player("failed", name="m", why="broken")
    until(lambda: proxy.batches)
    sent = Counter((p["id"], p["stands_for"]) for p in proxy.points if p["metric"] == "busy")
    assert 20 < len(sent) < 60 and set(sent.values()) == {3}
    assert 60 < sum(stands_for for _, stands_for in sent) < 140
