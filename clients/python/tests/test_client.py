"""The queue and what it sends, against a proxy that is a function."""

import gzip
import http.server
import json
import os
import threading
import time
import uuid
from collections import Counter
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any, Callable, Optional

import pytest

from metrics_client import client as module, container
from metrics_client.client import Client, Refused

PACE = {"gather_ms": 60_000, "full": 500, "hold": 5000}


class Proxy:
    """Notes what it is sent, and answers as `says` has it: raises, or a change to the usual answer."""

    def __init__(self, **pace: Any) -> None:
        self.pace = {**PACE, **pace}
        self.points: list[dict[str, Any]] = []
        self.batches: list[int] = []
        self.said: list[dict[str, Any]] = []
        self.says: Callable[[int], Optional[dict[str, Any]]] = lambda nth: None
        self.asked = 0

    def __call__(self, path: str, body: bytes) -> bytes:
        message = json.loads(gzip.decompress(body))
        if path == "/v1/metrics":
            self.said.append(message)
            return json.dumps({"pace": self.pace}).encode()
        self.asked += 1
        change = self.says(self.asked)
        self.points += message["points"]
        self.batches.append(len(message["points"]))
        return json.dumps({"saved": len(message["points"]), "known": 0, "left_out": 0, "pace": self.pace, **(change or {})}).encode()


def until(true: Callable[[], object], what: str = "it") -> None:
    end = time.monotonic() + 5
    while not true():
        assert time.monotonic() < end, f"{what} never happened"
        time.sleep(0.002)


def point(outcome: str = "ok", metric: str = "m", subject: str = "") -> Any:
    return {"id": str(uuid.uuid4()), "at": "2026-12-25T12:00:00Z", "metric": metric, "outcome": outcome, "subject": subject}


def started(proxy: Proxy, *known: str) -> Client:
    client = Client(waits=(0.01, 0.02))
    for name in known or ("m",):
        client.know({"name": name, "about": "a thing"})
    client.start("backend", proxy)
    until(lambda: proxy.said and client._thread is None, "the start")
    return client


def test_it_says_what_it_measures_when_it_starts():
    proxy = Proxy()
    started(proxy, "b", "a")
    assert [m["name"] for m in proxy.said[0]["metrics"]] == ["a", "b", "metrics.lost"]
    assert proxy.said[0]["service"] == "backend" and "adds" not in proxy.said[0]
    assert len(proxy.said) == 1 and proxy.asked == 0


def test_a_success_waits_for_a_batch_and_a_failure_takes_it_along():
    proxy = Proxy()
    client = started(proxy)
    client.add(point())
    client.add(point())
    time.sleep(0.05)
    assert proxy.asked == 0 and client._thread is not None
    client.add(point("failed"))
    until(lambda: client._thread is None, "the end of the thread")
    assert [p["outcome"] for p in proxy.points] == ["ok", "ok", "failed"] and proxy.batches == [3]


def test_a_batch_goes_when_the_time_is_up_or_it_is_full():
    proxy = Proxy(gather_ms=30, full=3)
    client = started(proxy)
    client.add(point())
    until(lambda: proxy.batches == [1], "the time")
    proxy.pace["gather_ms"] = 60_000
    client.add(point())
    until(lambda: len(proxy.batches) == 2)          # the answer to this one says to gather for a minute
    for _ in range(7):
        client.add(point())
    until(lambda: sum(proxy.batches) == 8, "two full batches")
    time.sleep(0.05)
    assert proxy.batches[2:] == [3, 3] and len(client._queue) == 1


def test_the_same_points_are_sent_until_they_are_taken():
    proxy = Proxy()
    client = started(proxy)
    down = [ConnectionRefusedError("down"), TimeoutError("slow"), OSError("reset")]

    def says(nth: int) -> None:
        if nth <= 3:
            raise down[nth - 1]

    proxy.says = says
    client.add(point("failed"))
    until(lambda: proxy.batches, "the fourth try")
    until(lambda: client._thread is None)
    assert proxy.asked == 4 and len(proxy.points) == 1 and not client._queue


def test_what_nothing_takes_is_let_go_of_successes_first_and_counted():
    proxy = Proxy(hold=5)
    client = started(proxy)
    client._waits = (60.0,)

    def never(nth: int) -> None:
        raise ConnectionRefusedError("down")

    proxy.says = never
    client.add(point("failed", subject="0"))
    until(lambda: proxy.asked == 1 and not client._sending, "the first try")
    for i, outcome in enumerate(["ok", "refused", "failed", "ok", "failed", "failed"], start=1):
        client.add(point(outcome, subject=str(i)))
    assert [p.get("subject") for p in client._queue] == ["0", "3", "4", "5", "6"]
    client.add(point("failed", subject="7"))
    client.add(point("failed", subject="8"))    # nothing but failures: then the oldest of them
    proxy.says = lambda nth: None
    client.stop(5)
    assert [p.get("subject") for p in proxy.points[:5]] == ["3", "5", "6", "7", "8"]
    assert [(p["metric"], p.get("value")) for p in proxy.points[5:]] == [("metrics.lost", 4.0)]


def test_a_batch_that_is_refused_is_let_go_of(caplog: pytest.LogCaptureFixture):
    proxy = Proxy()
    client = started(proxy)

    def says(nth: int) -> None:
        if nth == 1:
            raise Refused("422")

    proxy.says = says
    client.add(point("failed", subject="bad"))
    until(lambda: client._thread is None)
    client.add(point("failed", subject="good"))
    until(lambda: client._thread is None)
    assert [p.get("subject", p["metric"]) for p in proxy.points] == ["good", "metrics.lost"]
    assert "metrics_refused: 1 points, 422" in caplog.text


def test_something_that_cant_be_sent_doesnt_stop_the_rest():
    proxy = Proxy()
    client = started(proxy)
    odd = point("failed")
    odd["detail"] = object()
    client.add(odd)
    until(lambda: client._thread is None)
    client.add(point("failed"))
    until(lambda: proxy.points, "the next one")


def test_a_share_of_the_successes():
    proxy = Proxy(shares={"busy": 0.3}, full=5000)
    client = started(proxy, "busy", "m")
    for _ in range(3000):
        client.add(point(metric="busy"))
    client.add(point("refused", metric="busy"))
    client.add(point())
    client.add(point("failed", metric="busy"))
    until(lambda: client._thread is None)
    sent = [p for p in proxy.points if p["metric"] == "busy" and p["outcome"] == "ok"]
    assert 700 < len(sent) < 1100
    assert 2500 < sum(p["stands_for"] for p in sent) < 3500
    assert len([p for p in proxy.points if "stands_for" not in p]) == 3


def test_what_is_said_again_and_again_is_in_the_share_or_not():
    proxy = Proxy(shares={"busy": 0.4}, full=5000)
    client = started(proxy, "busy", "m")
    people = [point(metric="busy") for _ in range(300)]
    for _ in range(3):
        for one in people:
            client.add(one.copy())
    client.add(point("failed"))
    until(lambda: client._thread is None)
    sent = Counter((p["id"], p["stands_for"]) for p in proxy.points if p["metric"] == "busy")
    assert 80 < len(sent) < 160 and set(sent.values()) == {3}
    assert 200 < sum(stands_for for _, stands_for in sent) < 400


def test_a_metric_that_comes_late_or_that_the_proxy_forgot():
    proxy = Proxy()
    client = started(proxy)
    client.know({"name": "late", "about": "in a module that is loaded when it is needed"})
    until(lambda: len(proxy.said) == 2, "saying it with no point to send")
    assert [m["name"] for m in proxy.said[1]["metrics"]] == ["late"] and proxy.said[1]["adds"] is True
    proxy.says = lambda nth: {"unsaid": ["m", "of.another.build"]}
    client.add(point("failed"))
    until(lambda: len(proxy.said) == 3, "saying it again")
    assert [m["name"] for m in proxy.said[2]["metrics"]] == ["m"] and proxy.said[2]["adds"] is True


def test_a_metric_that_comes_late_doesnt_wait_for_a_batch():
    proxy = Proxy(gather_ms=60_000)
    client = started(proxy)
    client.add(point())
    until(lambda: client._thread is not None)
    client.know({"name": "late", "about": "while a batch is gathered"})
    until(lambda: len(proxy.said) == 2, "saying it")
    client.stop(5)


def test_the_end_sends_what_there_is_and_waits_for_nothing():
    proxy = Proxy(full=2)
    client = started(proxy)
    client.add(point())
    client.stop(5)
    assert proxy.batches == [1]
    client.add(point())
    assert not client._queue and client._thread is None

    def never(nth: int) -> None:
        raise ConnectionRefusedError("down")

    proxy.says = never
    client = started(proxy)
    client._waits = (60.0,)
    client.add(point("failed"))
    asked = proxy.asked
    until(lambda: proxy.asked > asked)
    began = time.monotonic()
    client.stop(5)
    assert time.monotonic() - began < 1


def test_a_flush_waits_until_what_there_is_is_sent():
    proxy = Proxy()
    client = started(proxy)
    assert client.flush(0)              # there is nothing to wait for
    client.add(point())
    client.add(point())
    assert client.flush(5) and proxy.batches == [2]

    def never(nth: int) -> None:
        raise ConnectionRefusedError

    proxy.says = never
    client.add(point())
    assert not client.flush(0.05)
    client.stop(5)


def test_a_flush_waits_for_no_batch_to_fill():
    proxy = Proxy(full=2)
    client = started(proxy)
    with client._changed:                   # all five are there before the first leaves
        for _ in range(5):
            client.add(point())
    assert client.flush(5) and proxy.batches == [2, 2, 1]


def test_a_flush_of_what_nobody_takes():
    proxy = Proxy()
    client = started(proxy)

    def refuses(nth: int) -> None:
        raise Refused("422")

    proxy.says = refuses
    client.add(point())
    assert not client.flush(5) and not [p for p in client._queue if p["metric"] == "m"]

    proxy.says = lambda nth: None
    client.add(point())
    assert client.flush(5)                  # what was lost before is not of this one
    client.stop(5)


def test_a_flush_that_the_end_cuts_short():
    proxy = Proxy()
    client = started(proxy)
    answer = threading.Event()

    def slowly(nth: int) -> None:
        answer.wait(5)

    proxy.says = slowly
    client.add(point())
    said: list[bool] = []
    waits = threading.Thread(target=lambda: said.append(client.flush(5)))
    waits.start()
    until(lambda: proxy.asked)
    client.stop(0.01)
    waits.join(5)
    answer.set()
    assert said == [False]


def test_an_answer_that_comes_after_the_end(caplog: pytest.LogCaptureFixture):
    proxy = Proxy(full=1)
    client = started(proxy)
    answer = threading.Event()

    def slowly(nth: int) -> None:
        answer.wait(5)

    proxy.says = slowly
    client.add(point())
    until(lambda: proxy.asked)
    thread = client._thread
    assert thread
    client.stop(0.01)
    answer.set()
    thread.join(5)
    assert not thread.is_alive() and not client._queue and "metrics_not_sent" not in caplog.text


def test_a_redirect_isnt_followed():
    seen: list[tuple[str, Optional[str]]] = []

    class Handler(http.server.BaseHTTPRequestHandler):
        def do_POST(self) -> None:
            seen.append((self.path, self.headers["Authorization"]))
            self.send_response(302)
            self.send_header("Location", "/elsewhere")
            self.end_headers()

        do_GET = do_POST

        def log_message(self, format: str, *args: Any) -> None: ...

    with http.server.HTTPServer(("127.0.0.1", 0), Handler) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        with pytest.raises(OSError, match="302"):
            module.posts_to(f"http://127.0.0.1:{server.server_port}", "t")("/v1/points", b"")
        server.shutdown()
    assert seen == [("/v1/points", "Bearer t")]


def test_before_the_start_nothing_is_kept():
    client = Client()
    client.add(point("failed"))
    assert not client._queue and client._thread is None


def test_a_look_that_had_to_wait_goes_by_the_time_it_is_then(tmp_path: Path):
    """Or one from before a boundary of five minutes would undo the one from after it, which was faster."""
    came = datetime(2026, 12, 28, 12, 4, 59, tzinfo=timezone.utc)
    times = [came, came + timedelta(seconds=2)]
    (tmp_path / "sys/fs/cgroup").mkdir(parents=True)
    (tmp_path / "sys/fs/cgroup/cpu.stat").write_text("usage_usec 1000000\n")
    module._client.start("backend", Proxy())
    one = container.Container(container.files(str(tmp_path)), lambda: times.pop(0))
    seen = one.look()
    module._client.stop(5)
    assert seen and seen.at == came + timedelta(seconds=2)


def test_a_forked_process_starts_from_nothing():
    proxy = Proxy()
    client = module._client
    client.start("backend", proxy)
    module.add(point())
    ours, theirs = os.pipe()
    with client._changed, container._own._lock:     # held as the fork happens, by a thread that the child hasn't got
        child = os.fork()
        if child == 0:
            module.add(point())     # not started here yet
            fine = not client._queue and client._thread is None and threading.active_count() == 1
            fine = fine and not container._own._lock.locked()
            os.write(theirs, b"y" if fine else b"n")
            os._exit(0)
    os.waitpid(child, 0)
    assert os.read(ours, 1) == b"y"
    client.stop(5)
