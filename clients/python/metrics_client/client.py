"""The queue, and the thread that empties it.

The metrics proxy sets the pace: every answer says how long to gather points, how many make a batch that doesn't wait, how
many to hold while nothing takes them, and what share of a metric's successes to send. `FIRST_PACE` is for before the first
answer. How long to wait between tries stays here, since it matters when nothing answers.
"""

from __future__ import annotations

import gzip
import hmac
import http.client
import json
import logging
import os
import threading
import urllib.error
import urllib.request
import uuid
from collections import deque
from collections.abc import Callable, Generator
from contextlib import contextmanager
from datetime import datetime, timezone
from typing import Any, Optional

from pydantic import ValidationError
from typestry import Route, metrics

log = logging.getLogger("metrics_client")

FIRST_PACE: metrics.Pace = {"gather_ms": 5000, "full": 500, "hold": 5000}
WAITS = (5.0, 10.0, 20.0, 40.0, 60.0)  # seconds between tries; the last one is for every try after
TIMEOUT = 20.0

LOST: metrics.Metric = {
    "name": "metrics.lost", "about": "Points that were let go of because nothing took them for too long", "unit": "points",
    "rules": [{"kind": "in_a_row", "count": 1, "level": "warning", "title": "Some metrics were lost",
               "do": "The totals of that time are too low. See what kept the metrics proxy from answering."}],
}


class Refused(Exception):
    """An answer that trying again won't change."""


type Post = Callable[[str, bytes], bytes]


class Client:
    """One service's queue. A process has one, behind the functions at the end of this module."""

    def __init__(self, *, waits: tuple[float, ...] = WAITS) -> None:
        self._waits = waits
        self._known: dict[str, metrics.Metric] = {LOST["name"]: LOST}
        self._reset()

    def _reset(self) -> None:
        """Nothing queued and nothing running: also what a forked process starts from, since a thread isn't copied and a
        lock may be held by one that wasn't."""
        self._changed = threading.Condition()
        self._post: Optional[Post] = None
        self._service = ""
        self._pace = FIRST_PACE
        self._queue: deque[metrics.Point] = deque()
        self._sending = 0           # how many at its front are on their way
        self._lost = 0              # let go of, and not told yet
        self._ever_lost = 0
        self._flushes = 0           # how many wait for it all to be sent
        self._to_say: set[str] = set()
        self._said_all = False      # whether the whole list was said since the start
        self._urgent = False
        self._stopping = False
        self._thread: Optional[threading.Thread] = None

    # What a service does

    def start(self, service: str, post: Post) -> None:
        """From now on what is measured is kept and sent."""
        with self._changed:
            self._service, self._post, self._stopping = service, post, False
            self._to_say, self._said_all = set(self._known), False
            self._wake()

    def stop(self, timeout: float) -> None:
        """Sends what there is, once, and keeps nothing more."""
        with self._changed:
            self._stopping = True
            self._changed.notify_all()
            thread = self._thread
        if thread:
            thread.join(timeout)
        with self._changed:
            if self._queue:
                log.warning("metrics_left_at_the_end: %d points", len(self._queue))
            self._ever_lost += len(self._queue)
            self._post = None
            self._queue.clear()
            self._sending = 0       # an answer may still come, and then there is nothing of it left to let go of
            self._changed.notify_all()

    def flush(self, timeout: float) -> bool:
        """Sends what there is without waiting for more, and says whether it was all taken in that time."""
        with self._changed:
            if not self._queue:
                return True
            last, lost = self._queue[-1], self._ever_lost
            self._flushes += 1
            self._changed.notify_all()
            left = self._changed.wait_for(lambda: not any(point is last for point in self._queue), timeout)
            self._flushes -= 1
            return left and self._ever_lost == lost

    def know(self, metric: metrics.Metric) -> None:
        with self._changed:
            if self._known.get(metric["name"], metric) != metric:
                raise ValueError(f"{metric['name']} is declared twice, and not the same")
            if metric["name"] in self._known:
                return
            self._known[metric["name"]] = metric
            if self._post:
                self._to_say.add(metric["name"])
                self._changed.notify_all()
                self._wake()

    def add(self, point: metrics.Point) -> None:
        with self._changed:
            if self._post is None:
                return
            if point["outcome"] == "ok" and (share := self._pace.get("shares", {}).get(point["metric"], 1.0)) < 1:
                # Drawn by the point's id, so what is said once for a day is in the share or not however often it is said. The
                # same in every language's client.
                drawn = uuid.UUID(point["id"]).int
                if (drawn >> 80) / 2 ** 48 >= share:
                    return
                stands_for = 1 / share
                point["stands_for"] = int(stands_for) + (drawn % 2 ** 48 / 2 ** 48 < stands_for % 1)
            self._queue.append(point)
            if len(self._queue) > self._pace["hold"]:
                self._let_go()
            if point["outcome"] == "failed":
                self._urgent = True
            if self._urgent or len(self._queue) >= self._pace["full"]:
                self._changed.notify_all()
            self._wake()

    def _let_go(self) -> None:
        """Too many: the oldest that isn't a failure goes, and is counted."""
        waiting = range(self._sending, len(self._queue))    # those before it are on their way
        if waiting:
            del self._queue[next((i for i in waiting if self._queue[i]["outcome"] != "failed"), waiting[0])]
            self._lost += 1
            self._ever_lost += 1

    # The thread. It starts with the first thing to send and ends with the last.

    def _wake(self) -> None:
        if self._thread is None and not self._stopping:
            self._thread = threading.Thread(target=self._run, name="metrics", daemon=True)
            self._thread.start()

    def _run(self) -> None:
        tries = 0
        while True:
            with self._changed:
                if not self._queue and not self._to_say:
                    self._thread = None
                    return
                if tries:
                    self._pause(self._waits[min(tries, len(self._waits)) - 1])
                elif not self._to_say:
                    self._gather()
                post, last = self._post, self._stopping
                if post is None:
                    self._thread = None
                    return
            try:
                went = self._say(post) and self._send(post)
            except Exception:  # a slip in here, or a point that isn't one; the same batch would only do it again
                log.exception("metrics_not_sent")
                self._drop(lost=True)
                self._to_say = set()
                went = True
            tries = 0 if went else tries + 1
            if last and not went:
                with self._changed:
                    self._thread = None
                return

    def _pause(self, seconds: float) -> None:
        self._changed.wait_for(lambda: self._stopping, seconds)

    def _gather(self) -> None:
        self._changed.wait_for(
            lambda: (self._stopping or self._urgent or self._flushes or self._to_say
                     or len(self._queue) >= self._pace["full"]),
            self._pace["gather_ms"] / 1000)

    def _say(self, post: Post) -> bool:
        """Says what this service measures, if there is something that it hasn't said."""
        with self._changed:
            names, adds = set(self._to_say), self._said_all
            message: metrics.Metrics = {"service": self._service, "metrics": [self._known[n] for n in sorted(names)]}
            if adds:
                message["adds"] = True
        if not names:
            return True
        try:
            self._go_by(self._ask(post, metrics.KNOW_METRICS, message)["pace"])
        except Refused as no:
            log.error("metrics_refused: %s", no)
        except OSError as down:
            log.info("metrics_proxy_unreachable: %s", down)
            return False
        with self._changed:
            self._to_say -= names
            self._said_all = True
        return True

    def _send(self, post: Post) -> bool:
        with self._changed:
            batch = [self._queue[i] for i in range(min(len(self._queue), self._pace["full"]))]
            self._urgent = any(self._queue[i]["outcome"] == "failed" for i in range(len(batch), len(self._queue)))
            self._sending = len(batch)
        if not batch:
            return True
        try:
            answer = self._ask(post, metrics.TAKE_POINTS, {"service": self._service, "points": batch})
        except Refused as no:
            log.error("metrics_refused: %d points, %s", len(batch), no)
            self._drop(lost=True)
            return True
        except OSError as down:
            log.info("metrics_proxy_unreachable: %s", down)
            with self._changed:
                self._sending = 0   # they may be let go of while this waits
            return False
        self._drop()
        self._go_by(answer["pace"])
        with self._changed:
            self._to_say |= self._known.keys() & set(answer.get("unsaid", []))
            if self._lost:      # it answers again, so now this can be told
                self._queue.append(_lost(self._lost))
                self._lost, self._urgent = 0, True
        return True

    def _drop(self, *, lost: bool = False) -> None:
        """Lets go of what was on its way."""
        with self._changed:
            for _ in range(self._sending):
                self._queue.popleft()
            if lost:
                self._lost += self._sending
                self._ever_lost += self._sending
            self._sending = 0
            self._changed.notify_all()

    def _go_by(self, pace: metrics.Pace) -> None:
        with self._changed:
            self._pace = pace

    def _ask[Takes, Answers](self, post: Post, route: Route[Takes, Answers], message: Takes) -> Answers:
        body = post(route.path, gzip.compress(json.dumps(message, separators=(",", ":"), allow_nan=False).encode(), 6))
        try:
            return route.read(body)
        except ValidationError as odd:
            raise Refused(f"an answer that can't be read: {odd.error_count()} mistakes") from None


def _lost(count: int) -> metrics.Point:
    return {"id": str(uuid.uuid4()), "at": datetime.now(timezone.utc).isoformat(), "metric": LOST["name"], "outcome": "failed",
            "value": float(count), "why": f"{count} points were let go of"}


class _Stays(urllib.request.HTTPRedirectHandler):
    """Follows nothing: the token would go along to wherever it is sent."""

    def redirect_request(self, req: Any, fp: Any, code: int, msg: str, headers: Any, newurl: str) -> None:
        return None


_open = urllib.request.build_opener(_Stays).open


def posts_to(url: str, token: str) -> Post:
    """Posts to the metrics proxy. What is worth another try is an OSError, and any other no is Refused."""
    base = url.rstrip("/")

    def post(path: str, body: bytes) -> bytes:
        request = urllib.request.Request(base + path, data=body, method="POST", headers={
            "Authorization": f"Bearer {token}", "Content-Type": "application/json", "Content-Encoding": "gzip"})
        try:
            with _open(request, timeout=TIMEOUT) as response:
                return response.read()
        except urllib.error.HTTPError as no:
            with no:
                if no.code in (400, 404, 413, 422):
                    raise Refused(f"{no.code} {no.read(300).decode(errors='replace')}") from None
                raise   # a deploy, a database that is down, a token that is being changed: it is an OSError
        except http.client.HTTPException as cut:
            raise ConnectionError(f"the answer was cut short: {cut!r}") from None

    return post


_token: Optional[str] = None
_client = Client()
os.register_at_fork(after_in_child=_client._reset)


def start(service: str, *, url: Optional[str], token: Optional[str]) -> None:
    """Call it once the service runs, in each of its processes. Without an address nothing is kept."""
    global _token
    if url and token:
        _token = token
        _client.start(service, posts_to(url, token))
    elif url or token:
        log.warning("metrics_off: there is %s", "an address and no token" if url else "a token and no address")
    else:
        log.info("metrics_off: no address to send them to")


def stop(timeout: float = 5.0) -> None:
    """Call it before the service ends. What is queued is sent once more."""
    _client.stop(timeout)


def flush(timeout: float = 5.0) -> bool:
    """Call it only where somebody is about to read what was just measured: it waits until that is sent, and says whether
    all of it was taken in that time."""
    return _client.flush(timeout)


def know(metric: metrics.Metric) -> None:
    _client.know(metric)


def token_is(said: str) -> bool:
    """Whether it is the token that `start` was given, for a route that only we may call. Until `start` none is."""
    return _token is not None and hmac.compare_digest(said.encode(), _token.encode())


def add(point: metrics.Point) -> None:
    if _recorded is not None:
        _recorded.append(point)
        return
    _client.add(point)


_recorded: Optional[list[metrics.Point]] = None


@contextmanager
def recording() -> Generator[list[metrics.Point]]:
    """For a service's own tests: what is measured inside it goes in the list, and nowhere else."""
    global _recorded
    before, _recorded = _recorded, []
    try:
        yield _recorded
    finally:
        _recorded = before
