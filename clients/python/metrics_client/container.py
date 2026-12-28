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


class Reading(NamedTuple):
    at: datetime
    memory: Optional[float]     # in MB, a million bytes each
    cpu: Optional[float]        # in percent of one core, since the look before
    slot: int                   # which five minutes it is of. With the container's name it is what counts `once`


class _Took(NamedTuple):
    at: datetime
    usec: int       # of processor time, since the container started


class Container:
    """One container, by what `read` says is in a file there, or None where there is no such file. A service's own needs none of
    this: `hardware` is for that. It is for something that can't measure itself, such as a database that a service can ask."""

    def __init__(self, read: Callable[[str], Optional[str]],
                 now: Callable[[], datetime] = lambda: datetime.now(timezone.utc)) -> None:
        self.read = read
        self.now = now
        self.forget()

    def forget(self) -> None:
        """As if nobody had looked: also what a forked process starts from, since its lock may be held by a thread that it
        doesn't have."""
        self._lock = threading.Lock()
        self._slot = -1                         # the five minutes that the last look was in
        self._took: Optional[_Took] = None      # at the last look

    def look(self) -> Optional[Reading]:
        """What it takes, once in five minutes: any other call reads nothing, and neither does one before `start`."""
        if _slot(self.now()) == self._slot or not client.sends():
            return None
        with self._lock:
            now = self.now()    # read again: whoever waited here brings a moment from before the last look
            if (slot := _slot(now)) == self._slot:
                return None
            self._slot = slot
            if (about := self.read("/sys/fs/cgroup/cpu.stat")) is None:
                return None     # not Linux, or files kept another way: what there is may be about the machine it shares
            return Reading(now, self._memory(), self._cpu(now, about), slot)

    def _cpu(self, now: datetime, about: str) -> Optional[float]:
        if (usec := _line(about, "usage_usec")) is None:
            return None
        before = self._took
        passed = (now - before.at).total_seconds() if before else SHORTEST
        if passed < SHORTEST:
            return None
        self._took = _Took(now, usec)
        if before is None or usec < before.usec:    # it started again
            return None
        return 100 * ((usec - before.usec) / 1e6) / passed

    def _memory(self) -> Optional[float]:
        if text := self.read("/sys/fs/cgroup/memory.current"):
            return int(text) / 1e6
        machine = self.read("/proc/meminfo") or ""
        total, free = _line(machine, "MemTotal:"), _line(machine, "MemFree:")
        return None if total is None or free is None else (total - free) * 1024 / 1e6


def files(root: str = "") -> Callable[[str], Optional[str]]:
    """Those of the container that this runs in, or in a test those of one that is made up."""
    def read(path: str) -> Optional[str]:
        try:
            return Path(root + path).read_text()
        except OSError:
            return None
    return read


def _slot(now: datetime) -> int:
    """Which five minutes it is in. None crosses midnight UTC, and `once` counts by the day."""
    return int(now.timestamp()) // EVERY


def _line(text: str, word: str) -> Optional[int]:
    """The number after a word, in a file that has a word and a number on each line."""
    return next((int(words[1]) for words in map(str.split, text.splitlines()) if words[:1] == [word]), None)


_own = Container(files())
os.register_at_fork(after_in_child=_own.forget)


def hardware() -> None:
    """Measures it, now and then: call this from something that comes round often, such as a health check. It looks once in
    five minutes, and any other call does nothing. `Timed` calls it for every request, so a service that has that needs no
    call."""
    try:
        if (seen := _own.look()) is None:
            return
        once = f"{os.environ.get('RAILWAY_REPLICA_ID') or socket.gethostname()} {seen.slot}"    # however many processes say so
        if seen.memory is not None:
            _memory().ok(value=seen.memory, at=seen.at, once=once)
        if seen.cpu is not None:
            _cpu().ok(value=seen.cpu, at=seen.at, once=once)
    except Exception:   # whoever asked something of the service must never notice this
        log.exception("hardware_not_measured")
