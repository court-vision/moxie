"""How much memory and processor a service's container takes: `service.memory` and `service.cpu`, which mean the same in every
service and in every language's client.

They come from the files that Linux keeps about a container. One that is a small machine of its own has nothing about its memory
there, and it is then the whole machine's. Where there are no such files, nothing is measured.
"""

from __future__ import annotations

import logging
import os
import socket
import threading
from collections.abc import Callable
from datetime import datetime, timezone
from functools import cache
from pathlib import Path
from typing import NamedTuple, Optional

from metrics_client import client
from metrics_client.metrics import Metric, metric

log = logging.getLogger("metrics_client")

EVERY = 300     # seconds that a look counts for: there is one in each five minutes of the clock
SHORTEST = 60   # seconds that say how busy the processor is: two looks may be closer, around a boundary of five minutes


# A service whose container can't be read doesn't say that it measures these
@cache
def _memory() -> Metric:
    return metric("service.memory", "The memory that a service's container takes, with the files that are kept in it", unit="MB")


@cache
def _cpu() -> Metric:
    return metric("service.cpu", "How much of a processor's core a service's container took since the last look", unit="% of a core")


class Took(NamedTuple):
    at: datetime
    usec: int       # of processor time, since the container started


class Container:
    """The one that this runs in, or in a test one that is made up."""

    def __init__(self, root: Path = Path("/"), now: Callable[[], datetime] = lambda: datetime.now(timezone.utc)) -> None:
        self.root = root
        self.now = now
        self.forget()

    def forget(self) -> None:
        """As if nobody had looked: also what a forked process starts from, since its lock may be held by a thread that it
        doesn't have."""
        self._lock = threading.Lock()
        self._slot = -1                         # the five minutes that the last look was in
        self._took: Optional[Took] = None       # at the last look

    def look(self) -> None:
        if _slot(self.now()) == self._slot or not client.sends():
            return
        with self._lock:
            now = self.now()    # read again: whoever waited here brings a moment from before the last look
            if (slot := _slot(now)) == self._slot:
                return
            self._slot, before = slot, self._took
            if (about := self._read("sys/fs/cgroup/cpu.stat")) is None:
                return      # not Linux, or files kept another way: what there is may be about the machine it shares
            passed = (now - before.at).total_seconds() if before else SHORTEST
            if (usec := _line(about, "usage_usec")) is not None and passed >= SHORTEST:
                self._took = Took(now, usec)
        once = f"{os.environ.get('RAILWAY_REPLICA_ID') or socket.gethostname()} {slot}"    # however many processes say so
        if (taken := self._memory()) is not None:
            _memory().ok(value=taken / 1e6, at=now, once=once)
        if usec is not None and before and usec >= before.usec and passed >= SHORTEST:
            _cpu().ok(value=100 * ((usec - before.usec) / 1e6) / passed, at=now, once=once)

    def _memory(self) -> Optional[int]:
        if text := self._read("sys/fs/cgroup/memory.current"):
            return int(text)
        machine = self._read("proc/meminfo") or ""
        total, free = _line(machine, "MemTotal:"), _line(machine, "MemFree:")
        return None if total is None or free is None else (total - free) * 1024

    def _read(self, path: str) -> Optional[str]:
        try:
            return (self.root / path).read_text()
        except OSError:
            return None


def _slot(now: datetime) -> int:
    """Which five minutes it is in. None crosses midnight UTC, and `once` counts by the day."""
    return int(now.timestamp()) // EVERY


def _line(text: str, word: str) -> Optional[int]:
    """The number after a word, in a file that has a word and a number on each line."""
    return next((int(words[1]) for words in map(str.split, text.splitlines()) if words[:1] == [word]), None)


_own = Container()
os.register_at_fork(after_in_child=_own.forget)


def hardware() -> None:
    """Measures it, now and then: call this from something that comes round often, such as a health check. It looks once in
    five minutes, and any other call does nothing. `Timed` calls it for every request, so a service that has that needs no
    call."""
    try:
        _own.look()
    except Exception:   # whoever asked something of the service must never notice this
        log.exception("hardware_not_measured")
