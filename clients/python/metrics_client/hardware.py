"""How much memory and processor a service's container takes: `service.memory` and `service.cpu`, which mean the same in every
service and in every language's client.

They come from the files that Linux keeps about a container. One that is a small machine of its own has nothing about its memory
there, and it is then the whole machine's. Where there are no such files, nothing is measured.

Nothing here keeps time: whoever has a clock says when, by a route that a service gives it.

    from metrics_client import hardware
    from metrics_client.asgi import when_asked

    app.add_route("/hardware", when_asked(hardware.look), methods=["POST"])
"""

from __future__ import annotations

from collections.abc import Callable
from datetime import datetime, timezone
from pathlib import Path
from threading import Lock
from typing import NamedTuple, Optional

from metrics_client.metrics import metric

MEMORY = metric("service.memory", "The memory that a service's container takes, with the files that are kept in it", unit="MB")
CPU = metric("service.cpu", "How much of a processor's core a service's container took since the last look", unit="% of a core")


class Reading(NamedTuple):
    at: datetime
    memory: Optional[float]     # in MB, a million bytes each
    cpu: Optional[float]        # in percent of one core, since the look before


class _Took(NamedTuple):
    at: datetime
    usec: int       # of processor time, since the container started


class Container:
    """One container, by what `read` says is in a file there, or None where there is no such file. A service's own needs none of
    this: `look` is for that. It is for something that can't measure itself, such as a database that a service can ask."""

    def __init__(self, read: Callable[[str], Optional[str]],
                 now: Callable[[], datetime] = lambda: datetime.now(timezone.utc)) -> None:
        self.read = read
        self.now = now
        self._took: Optional[_Took] = None      # at the last look
        self._looking = Lock()

    def look(self) -> Reading:
        """What it takes now. The first look can't tell how busy the processor was, since that takes two. While one looks, another
        finds nothing: it would count from the wrong moment, and waiting for a `read` that hangs would hang it too."""
        if not self._looking.acquire(blocking=False):
            return Reading(self.now(), None, None)
        try:
            now = self.now()
            if (about := self.read("/sys/fs/cgroup/cpu.stat")) is None:
                return Reading(now, None, None)     # not Linux, or files kept another way: what there is may be about the machine it shares
            return Reading(now, self._memory(), self._cpu(now, about))
        finally:
            self._looking.release()

    def _cpu(self, now: datetime, about: str) -> Optional[float]:
        if (usec := _line(about, "usage_usec")) is None:
            return None
        before, self._took = self._took, _Took(now, usec)
        if before is None or usec < before.usec or now <= before.at:    # the first, or it started again
            return None
        return 100 * ((usec - before.usec) / 1e6) / (now - before.at).total_seconds()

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


def _line(text: str, word: str) -> Optional[int]:
    """The number after a word, in a file that has a word and a number on each line."""
    return next((int(words[1]) for words in map(str.split, text.splitlines()) if words[:1] == [word]), None)


_own = Container(files())


def look() -> None:
    """Measures the service's own container now."""
    seen = _own.look()
    if seen.memory is not None:
        MEMORY.ok(value=seen.memory, at=seen.at)
    if seen.cpu is not None:
        CPU.ok(value=seen.cpu, at=seen.at)
