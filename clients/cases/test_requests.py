"""The timer for a server's requests, `api.request`. A player that is told to `serve` answers these:

    GET /things/{id}    a thing
    POST /things/{id}   409
    GET /down           503
    GET /crash          a slip in the code, before it answers
    GET /slow           nothing, after 0.3 seconds
    GET /stream         an event at once, and one more after 0.3 seconds
    GET /health
"""

import http.client
import socket
import time
from collections.abc import Callable
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

import pytest

from clients import Player, Proxy, until

pytestmark = pytest.mark.needs("serve")


@pytest.fixture
def ask(player: Player, proxy: Proxy, tmp_path: Path) -> Callable[..., int]:
    player("container", root=str(tmp_path), at="2026-12-28T12:00:00Z")      # an empty one, so it measures nothing
    port = player("serve")["port"]
    player.start(proxy.url)

    def ask(method: str, path: str) -> int:
        connection = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
        try:
            connection.request(method, path)
            answer = connection.getresponse()
            answer.read()
            return answer.status
        except (http.client.HTTPException, OSError):
            return 0
        finally:
            connection.close()

    setattr(ask, "port", port)
    return ask


def taken(player: Player, proxy: Proxy, many: int) -> list[dict[str, Any]]:
    """The points, once there are so many. A server may note a request a moment after its caller has the answer."""
    def there() -> bool:
        player("flush", timeout=5)
        return len(proxy.points) >= many
    until(there, f"{many} points", most=5)
    return sorted(proxy.points, key=lambda point: point["at"])


def test_what_it_says_of_itself(ask: Callable[..., int], proxy: Proxy):
    until(lambda: proxy.said, "the start")
    assert proxy.said[0]["metrics"][0] == {
        "name": "api.request", "about": "A request that a service answered", "subject": "route", "unit": "ms", "rules": [
            {"kind": "in_a_row", "count": 5, "level": "warning", "title": "A route keeps failing",
             "do": "Look at the service's logs for that route, at the time of the last failure."},
            {"kind": "often", "count": 10, "of": 50, "level": "warning", "title": "A route often fails",
             "do": "Its page has the failed ones, with what they answered and when. The service's logs say why."}]}


def test_each_request_is_a_point(player: Player, proxy: Proxy, ask: Callable[..., int]):
    assert [ask("GET", "/things/7?with=all"), ask("POST", "/things/8"), ask("GET", "/down")] == [200, 409, 503]
    ask("GET", "/crash")
    points = taken(player, proxy, 4)
    assert [(p["outcome"], p["subject"], p["labels"], p.get("why")) for p in points] == [
        ("ok", "GET /things/{id}", {"status": "200"}, None),
        ("refused", "POST /things/{id}", {"status": "409"}, "answered 409"),
        ("failed", "GET /down", {"status": "503"}, "answered 503"),
        ("failed", "GET /crash", {"status": "500"}, "answered 500")]
    assert all(0 <= p["value"] < 250 and "detail" not in p for p in points)


def test_what_is_left_out(player: Player, proxy: Proxy, ask: Callable[..., int]):
    assert ask("GET", "/health") == 200 and ask("GET", "/nothing/here") == 404
    ask("HEAD", "/things/7")
    ask("OPTIONS", "/things/7")
    ask("DELETE", "/down")          # no route is for that
    ask("GET", "/down")
    assert [p["subject"] for p in taken(player, proxy, 1)] == ["GET /down"]


def test_a_slow_one_and_a_stream(player: Player, proxy: Proxy, ask: Callable[..., int]):
    began = datetime.now(timezone.utc)
    assert ask("GET", "/slow") == 200 and ask("GET", "/stream") == 200
    slow, stream = taken(player, proxy, 2)
    assert slow["subject"] == "GET /slow" and 300 <= slow["value"] < 600
    assert stream["subject"] == "GET /stream" and stream["value"] < 250         # until its first event
    assert abs((datetime.fromisoformat(slow["at"]) - began).total_seconds()) < 0.25     # when it came in


def test_a_caller_who_left(player: Player, proxy: Proxy, ask: Callable[..., int]):
    with socket.create_connection(("127.0.0.1", getattr(ask, "port"))) as caller:
        caller.sendall(b"GET /slow HTTP/1.1\r\nHost: here\r\n\r\n")
        time.sleep(0.1)
    (point,) = taken(player, proxy, 1)
    assert (point["outcome"], point["labels"], point["why"]) == ("refused", {"status": "499"}, "answered 499")
    assert 50 <= point["value"] < 290          # it came in a little after it was sent, on a slow machine more than a little
