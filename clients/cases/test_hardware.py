"""How much memory and processor a service's container takes, `service.memory` and `service.cpu`: a client reads that itself, from
the files that Linux keeps, each time it is asked to. Here those of a container that is made up, at a time that is too."""

import http.client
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


def test_each_look_is_a_reading(player: Player, proxy: Proxy, container: Container):
    """However far apart they are: that is up to whoever asks."""
    player.start(proxy.url)
    container.at(NOON, cpu_ms=60_000)
    player("hardware")                      # how busy it is takes two looks
    container.at("2026-12-28T12:05:10Z", cpu_ms=90_000, memory="500000000\n")
    player("hardware")
    container.at("2026-12-28T12:05:20Z", cpu_ms=110_000)
    player("hardware")
    player("hardware")                      # no time has passed
    assert seen(player, proxy) == [(MEMORY, 436.207616), (MEMORY, 500), (CPU, pytest.approx(10)), (MEMORY, 436.207616),
                                   (CPU, pytest.approx(200)), (MEMORY, 436.207616)]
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


def test_it_started_again(player: Player, proxy: Proxy, container: Container):
    player.start(proxy.url)
    for time, cpu_ms in (("12:00", 60_000), ("12:05", 100), ("12:10", 3_100)):
        container.at(f"2026-12-28T{time}:00Z", cpu_ms=cpu_ms, memory=None)
        player("hardware")
    assert seen(player, proxy) == [(CPU, pytest.approx(1))]


@pytest.mark.needs("serve")
def test_a_clock_asks_for_it(player: Player, proxy: Proxy, container: Container):
    """With the token that the service itself sends with. Nothing else has it look, and it isn't a request that is timed."""
    port = player("serve")["port"]
    container.at(NOON)

    def ask(method: str, path: str, **headers: str) -> int:
        connection = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
        connection.request(method, path, headers=headers)
        answer = connection.getresponse()
        answer.read()
        connection.close()
        return answer.status

    right = {"Authorization": "Bearer secret"}
    assert ask("POST", "/hardware", **right) == 401         # it hasn't started, so there is no right one
    player.start(proxy.url)
    until(lambda: proxy.said, "the start")
    assert {MEMORY, CPU} <= {metric["name"] for metric in proxy.said[0]["metrics"]}      # known before the first reading
    assert [ask("POST", "/hardware", **headers) for headers in (
        {}, {"Authorization": ""}, {"Authorization": "Bearer "}, {"Authorization": "secret"}, {"Authorization": "Bearer secre"},
        {"Authorization": "Bearer secret2"}, {"Authorization": "Bearer s\xe9cret"})] == [401] * 7
    assert ask("GET", "/health") == 200 and ask("GET", "/things/7", **right) == 200
    until(lambda: seen(player, proxy), "the request")
    assert [name for name, _ in seen(player, proxy)] == ["api.request"]
    assert ask("POST", "/hardware", **right) == 204
    assert seen(player, proxy)[1:] == [(MEMORY, 436.207616)]
