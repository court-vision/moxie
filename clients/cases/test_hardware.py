"""How much memory and processor a service's container takes, `service.memory` and `service.cpu`: a client reads that itself, from
the files that Linux keeps. Here those of a container that is made up, at a time that is too."""

import http.client
import uuid
from collections.abc import Callable
from pathlib import Path
from typing import Any

import pytest

from clients import Player, Proxy, until

NOON = "2026-12-28T12:00:10Z"


class Container:
    """What a player finds under its root."""

    def __init__(self, player: Player, root: Path) -> None:
        self._player = player
        self.root = root

    def at(self, time: str, *, memory: str | None = "436207616\n", cpu_ms: int | None = 0, machine: str | None = None) -> None:
        cpu = None if cpu_ms is None else f"usage_usec {cpu_ms * 1000}\nuser_usec 7\nsystem_usec 5\n"
        for path, text in {"sys/fs/cgroup/memory.current": memory, "sys/fs/cgroup/cpu.stat": cpu, "proc/meminfo": machine}.items():
            file = self.root / path
            file.parent.mkdir(parents=True, exist_ok=True)
            if text is None:
                file.unlink(missing_ok=True)
            else:
                file.write_text(text)
        self._player("container", root=str(self.root), at=time)


@pytest.fixture
def container(player: Player, tmp_path: Path) -> Container:
    return Container(player, tmp_path)


def seen(player: Player, proxy: Proxy) -> list[tuple[str, Any]]:
    assert player("flush", timeout=10)["taken"]
    return [(point["metric"], point.get("value")) for point in proxy.points]


def said(proxy: Proxy) -> dict[str, dict[str, Any]]:
    return {metric["name"]: metric for message in proxy.said for metric in message["metrics"]}


MEMORY, CPU = "service.memory", "service.cpu"


def test_once_in_five_minutes(player: Player, proxy: Proxy, container: Container):
    player.start(proxy.url)
    container.at(NOON, cpu_ms=60_000)
    player("hardware")                      # how busy it is takes two looks
    container.at("2026-12-28T12:04:59Z", cpu_ms=99_000)
    player("hardware")
    container.at("2026-12-28T12:05:10Z", cpu_ms=90_000, memory="500000000\n")
    player("hardware")
    player("hardware")
    container.at("2026-12-28T12:25:10Z", cpu_ms=2_490_000)      # nobody asked for a while
    player("hardware")
    assert seen(player, proxy) == [(MEMORY, 436.207616), (MEMORY, 500), (CPU, pytest.approx(10)), (MEMORY, 436.207616),
                                   (CPU, pytest.approx(200))]
    first = proxy.points[0]
    assert first["outcome"] == "ok" and first["at"].startswith("2026-12-28T12:00:10") and "labels" not in first and "subject" not in first
    until(lambda: {MEMORY, CPU} <= said(proxy).keys(), "what they are")
    assert said(proxy)[MEMORY] == {
        "name": MEMORY, "about": "The memory that a service's container takes, with the files that are kept in it", "unit": "MB"}
    assert said(proxy)[CPU] == {
        "name": CPU, "about": "How much of a processor's core a service's container took since the last look", "unit": "% of a core"}


@pytest.mark.parametrize("nothing", [None, ""])
def test_a_small_machine_of_its_own(player: Player, proxy: Proxy, container: Container, nothing: str | None):
    player.start(proxy.url)
    container.at(NOON, memory=nothing, machine="MemTotal:        1000000 kB\nMemFree:          750000 kB\nMemAvailable:     900000 kB\n")
    player("hardware")
    assert seen(player, proxy) == [(MEMORY, 256)]


def test_nothing_that_can_be_told(player: Player, proxy: Proxy, container: Container):
    player.start(proxy.url, "plain")
    container.at(NOON, memory=None, cpu_ms=None, machine="MemTotal: 1000000 kB\nMemFree: 750000 kB\n")      # the machine it shares
    player("hardware")
    container.at("2026-12-28T12:05:10Z", memory=None, cpu_ms=5)
    player("hardware")
    player("ok", name="plain")
    assert seen(player, proxy) == [("plain", None)]
    assert not {MEMORY, CPU} & said(proxy).keys()


def test_two_looks_seconds_apart(player: Player, proxy: Proxy, container: Container):
    """They are in different five minutes, and tell little of how busy it is: the next look goes by the first."""
    player.start(proxy.url)
    for time, cpu_ms in (("12:04:58", 60_000), ("12:05:00", 63_000), ("12:10:58", 78_000)):
        container.at(f"2026-12-28T{time}Z", cpu_ms=cpu_ms)
        player("hardware")
    assert seen(player, proxy) == [(MEMORY, 436.207616)] * 3 + [(CPU, pytest.approx(5))]


def test_it_started_again(player: Player, proxy: Proxy, container: Container):
    player.start(proxy.url)
    for time, cpu_ms in (("12:00", 60_000), ("12:05", 100), ("12:10", 3_100)):
        container.at(f"2026-12-28T{time}:00Z", cpu_ms=cpu_ms, memory=None)
        player("hardware")
    assert seen(player, proxy) == [(CPU, pytest.approx(1))]


def test_a_look_before_the_start_is_none(player: Player, proxy: Proxy, container: Container):
    container.at(NOON)
    player("hardware")
    player.start(proxy.url)
    player("hardware")
    assert seen(player, proxy) == [(MEMORY, 436.207616)]


def test_a_container_counts_once(players: Callable[[], Player], proxy: Proxy, tmp_path: Path, monkeypatch: pytest.MonkeyPatch):
    """However many processes there are in it, each with a client."""
    ids: list[Any] = []
    for replica in ("a", "a", "b"):
        monkeypatch.setenv("RAILWAY_REPLICA_ID", replica)
        player = players()
        player.start(proxy.url)
        Container(player, tmp_path).at(NOON)
        player("hardware")
        assert player("flush", timeout=10)["taken"]
        ids.append(proxy.points[-1]["id"])
    slot = 1_798_459_200 // 300             # noon
    assert ids == [str(uuid.uuid5(uuid.UUID("6f0c3b0e-3d0b-5c0a-9a52-6d0d1b7b5a11"), f"service.memory ok {replica} {slot}"))
                   for replica in ("a", "a", "b")]


@pytest.mark.needs("serve")
@pytest.mark.parametrize("method", ["GET", "HEAD"])
def test_any_request_has_it_look(player: Player, proxy: Proxy, container: Container, method: str):
    port = player("serve")["port"]
    player.start(proxy.url)
    container.at(NOON)
    connection = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
    connection.request(method, "/health")
    connection.getresponse().read()
    connection.close()
    until(lambda: seen(player, proxy), "a look")
    assert seen(player, proxy) == [(MEMORY, 436.207616)]
