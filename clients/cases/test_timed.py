"""What a client times by itself. A player that is told of something `timed` takes `wait` seconds over it, says what the case has
it say on the way, and ends as `ends` says:

    (nothing)       it comes back
    a normal no     with an error that the case's code calls a normal no
    an error        with any other
    a crash         with a slip in the code
    called off      as something does that is no longer wanted
"""

from typing import Any

import pytest

from clients import Player, Proxy

NEVER = "words that nobody may keep"        # what each error says


@pytest.fixture
def sender(player: Player, proxy: Proxy) -> Player:
    player("metric", name="test.move", about="A move we sent", subject="source", unit="ms")
    player("metric", name="test.answer", about="An answer", unit="s")
    player("metric", name="test.call", about="A call", unit="usd")
    player.start(proxy.url)
    return player


def points(player: Player, proxy: Proxy) -> list[dict[str, Any]]:
    assert player("flush", timeout=10)["taken"]
    assert not any(NEVER in str(point) for point in proxy.points)
    return proxy.points


def test_how_long_it_took(sender: Player, proxy: Proxy):
    sender("timed", name="test.move", subject="pickup", labels={"team": 25}, wait=0.1)
    sender("timed", name="test.answer", wait=0.1)
    sender("timed", name="test.call", wait=0.1)
    move, answer, call = points(sender, proxy)
    assert (move["outcome"], move["subject"], move["labels"], "why" in move) == ("ok", "pickup", {"team": "25"}, False)
    assert 100 <= move["value"] < 1000 and 0.1 <= answer["value"] < 1
    assert "value" not in call              # it knows of no money


def test_how_it_ended(sender: Player, proxy: Proxy):
    for ends in ("a normal no", "an error", "a crash"):
        sender("timed", name="test.move", ends=ends)
    no, error, crash = points(sender, proxy)
    assert [point["outcome"] for point in (no, error, crash)] == ["refused", "failed", "failed"]
    assert all(point["why"] and point["value"] < 100 for point in (no, error, crash))


@pytest.mark.needs("called off")
def test_one_that_is_called_off(sender: Player, proxy: Proxy):
    sender("timed", name="test.move", ends="called off")
    (point,) = points(sender, proxy)
    assert (point["outcome"], point["why"]) == ("refused", "called off")


def test_what_the_code_says_of_it_goes_first(sender: Player, proxy: Proxy):
    sender("timed", name="test.move", refused="roster is full")
    sender("timed", name="test.move", refused="roster is full", ends="an error")
    sender("timed", name="test.move", failed="ESPN gave no reason")
    sender("timed", name="test.move", failed="ESPN gave no reason", ends="a normal no")
    assert [(p["outcome"], p["why"]) for p in points(sender, proxy)] == [
        ("refused", "roster is full"), ("refused", "roster is full"),
        ("failed", "ESPN gave no reason"), ("failed", "ESPN gave no reason")]


def test_what_is_only_known_later(sender: Player, proxy: Proxy):
    sender("timed", name="test.call", value=0.0213, later={"model": "one"}, labels={"team": 25}, detail={"ids": [1, 2]})
    sender("timed", name="test.move", value=7, wait=0.05, ends="an error")
    call, move = points(sender, proxy)
    assert (call["value"], call["labels"], call["detail"]) == (0.0213, {"team": "25", "model": "one"}, {"ids": [1, 2]})
    assert move["value"] == 7


def test_one_that_is_left_out(sender: Player, proxy: Proxy):
    for ends in (None, "an error", "a crash"):
        how = sender("timed", name="test.move", left_out=True, **({"ends": ends} if ends else {}))
        assert bool(how.get("raised")) == bool(ends)
    sender("ok", name="test.move", subject="the only one")
    assert [point.get("subject") for point in points(sender, proxy)] == ["the only one"]
