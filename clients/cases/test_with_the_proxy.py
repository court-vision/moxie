"""Every client and the metrics proxy itself, with a real database and a notification service that is made up: what goes in at
one end comes out as rows and as one message, also when the proxy is replaced or was never there."""

import http.server
import json
import os
import re
import shutil
import socket
import subprocess
import threading
import time
import urllib.request
from collections.abc import Callable, Generator
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any, Optional

import pytest

from clients import Player, until

REPO = Path(__file__).resolve().parents[2]
MOVE: Any = {"name": "espn.move", "about": "A move", "subject": "source", "alerts": [
    {"count": 2, "across": "team", "level": "critical", "title": "Moves fail", "do": "Look at one."}]}


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def sql(statement: str) -> str:
    done = subprocess.run(["psql", os.environ["TEST_ADMIN_URL"], "-qAtc", statement], capture_output=True, text=True, check=True)
    return done.stdout.strip()


class Phone:
    """The notification service: notes what it is asked to send, and answers `answer`."""

    def __init__(self) -> None:
        self.got: list[dict[str, Any]] = []
        self.asked = 0
        self.answer = 200
        phone = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_POST(self) -> None:
                message = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                phone.asked += 1
                if phone.answer == 200:
                    phone.got.append(message)
                self.send_response(phone.answer)
                self.end_headers()
                self.wfile.write(b'{"devices": 1, "email": false, "off": false}')

            def log_message(self, format: str, *args: Any) -> None: ...

        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.server.server_address[1]}"
        threading.Thread(target=self.server.serve_forever, args=(0.01,), daemon=True).start()


class Proxy:
    def __init__(self, program: Path, phone: Phone) -> None:
        self.port = free_port()
        self.url = f"http://127.0.0.1:{self.port}"
        self.program = program
        self.env = {"PORT": str(self.port), "DATABASE_URL": os.environ["TEST_DATABASE_URL"], "METRICS_TOKEN": "secret",
                    "NOTIFIER_URL": phone.url, "NOTIFIER_TOKEN": "t", "ALERT_USER_IDS": "1"}
        self.running: Optional[subprocess.Popen[bytes]] = None

    def start(self) -> None:
        self.running = subprocess.Popen([self.program], env=self.env, stdout=subprocess.DEVNULL)
        until(self.up, "the proxy's start")

    def up(self) -> bool:
        try:
            with urllib.request.urlopen(self.url + "/health", timeout=2) as answer:
                return answer.status == 200
        except OSError:
            return False

    def ask(self, path: str) -> dict[str, Any]:
        request = urllib.request.Request(self.url + path, b"{}", {"Authorization": "Bearer secret", "Content-Type": "application/json"})
        with urllib.request.urlopen(request, timeout=10) as answer:
            return json.load(answer)

    def stop(self) -> None:
        if self.running:
            self.running.terminate()
            assert self.running.wait(15) == 0
            self.running = None


@pytest.fixture(scope="module")
def moxie(tmp_path_factory: pytest.TempPathFactory) -> Path:
    if not os.environ.get("TEST_DATABASE_URL") or not os.environ.get("TEST_ADMIN_URL") or not shutil.which("go"):
        assert not os.environ.get("CI"), "CI has a database and Go"
        pytest.skip("needs Go, TEST_DATABASE_URL and TEST_ADMIN_URL")
    out = tmp_path_factory.mktemp("bin") / "moxie"
    subprocess.run(["go", "build", "-o", out, "./cmd/moxie"], cwd=REPO, check=True)
    return out


@pytest.fixture
def phone() -> Generator[Phone]:
    phone = Phone()
    yield phone
    phone.server.shutdown()


@pytest.fixture
def proxy(moxie: Path, phone: Phone) -> Generator[Proxy]:
    sql("TRUNCATE ops.metrics, ops.metric_points, ops.metric_days, ops.alerts")
    proxy = Proxy(moxie, phone)
    yield proxy
    proxy.stop()


def test_an_alert_reaches_a_phone_once(proxy: Proxy, phone: Phone, player: Player):
    player("metric", **MOVE)
    player("start", service="backend", url=proxy.url, token="secret", waits=[0.1, 0.2])

    def move(outcome: str, team: int, why: str = "") -> None:
        player(outcome, name="espn.move", subject="pickup", labels={"team": team}, why=why)

    move("failed", 25, "no reason")         # the proxy isn't there yet, and nothing notices
    time.sleep(0.3)
    proxy.start()
    until(lambda: sql("SELECT count(*) FROM ops.metric_points") == "1", "the first point")
    assert sql("SELECT rules->0->>'title' FROM ops.metrics WHERE name = 'espn.move'") == "Moves fail"
    assert phone.asked == 0

    phone.answer = 502                      # the notification service is being replaced
    move("failed", 24, "still no reason")
    until(lambda: phone.asked, "the alert")
    proxy.stop()                            # and so is the proxy
    phone.answer = 200
    move("failed", 23, "nor now")
    proxy.start()
    until(lambda: phone.got, "the alert from the next build")
    until(lambda: sql("SELECT failures FROM ops.alerts") == "3", "the third failure")
    move("failed", 25, "nor now")
    until(lambda: sql("SELECT count(*) FROM ops.metric_points") == "4", "the fourth")

    move("ok", 25)
    move("refused", 25, "roster is full")
    player("stop", timeout=10)
    until(lambda: len(phone.got) == 2, "that it recovered")
    first, second = phone.got
    assert (first["title"], first["by"], first["user_id"]) == ("Moves fail", "push", 1)
    assert "still no reason" in first["body"] and "What to do: Look at one." in first["body"]
    assert second["title"] == "Recovered: Moves fail" and second["tag"] == first["tag"] and second["key"] != first["key"]
    assert sql("SELECT concat_ws(' ', points, ok, refused, failed) FROM ops.metric_days") == "6 1 1 4"


def test_one_that_fails_now_and_then_and_one_that_is_slow(proxy: Proxy, phone: Phone, player: Player):
    more: Any = {"count": 3, "of": 10, "level": "critical", "do": "Look at one."}
    proxy.start()
    player("metric", name="espn.move", about="A move", subject="source", unit="ms", alerts=[
        {**more, "kind": "often", "title": "Moves often fail"}, {**more, "kind": "over", "limit": 40, "title": "Moves are slow"},
        {"kind": "silent", "hours": 26, "level": "critical", "title": "No move for a day", "do": "Look at the clock."}])
    player("start", service="backend", url=proxy.url, token="secret")

    def moves(*ends: str, slow: bool = False) -> None:
        for how in ends:
            player("timed", name="espn.move", subject="pickup", wait=0.05 if slow else 0, **({"ends": how} if how else {}))
        assert player("flush", timeout=10)["taken"]

    moves("an error", "", "an error", "", "a normal no", "")
    assert phone.asked == 0
    moves("an error")
    until(lambda: phone.got, "that they often fail")
    moves("", "", slow=True)
    moves("")
    assert len(phone.got) == 1
    moves("", slow=True)
    until(lambda: len(phone.got) == 2, "that they are slow")
    often, slow = phone.got
    assert often["title"] == "Moves often fail: pickup" and "3 of the last 6 failed, the newest of them with: " in often["body"]
    assert slow["title"] == "Moves are slow: pickup"
    newest = re.search(r"3 of the last 7 were over 40 ms, the newest of them at ([\d.]+) ms", slow["body"])
    assert newest and float(newest[1]) > 40
    moves(*[""] * 9)
    until(lambda: len(phone.got) == 4, "that both recovered")
    assert sorted(message["title"] for message in phone.got[2:]) == ["Recovered: Moves are slow: pickup", "Recovered: Moves often fail: pickup"]
    # The calendar hears when the first silence can be, which nobody else asks for
    due = {timer["job"]: datetime.fromisoformat(timer["due_at"]) for timer in proxy.ask("/v1/timers")["timers"]}
    assert timedelta(hours=25) < due["metrics-silence"] - datetime.now(timezone.utc) < timedelta(hours=26)


@pytest.mark.needs("once")
def test_somebody_counts_once(proxy: Proxy, player: Player):
    proxy.start()
    player("metric", name="person.seen", about="Somebody who used the app that day", subject="kind")
    player("start", service="backend", url=proxy.url, token="secret")
    for person in (24, 25, 24):
        player("ok", name="person.seen", subject="user", once=f"{person} today")
    assert player("flush", timeout=10)["taken"]
    player("ok", name="person.seen", subject="user", once="25 today")
    player("stop", timeout=10)
    assert sql("SELECT points FROM ops.metric_days WHERE metric = 'person.seen'") == "2"


def test_another_token(proxy: Proxy, players: Callable[[], Player]):
    proxy.start()
    stranger = players()
    stranger("metric", name="m", about="A thing")
    stranger("start", service="backend", url=proxy.url, token="guess", waits=[0.05])
    stranger("failed", name="m", why="broken")
    assert not stranger("flush", timeout=0.3)["taken"]      # it keeps trying: the token may be about to change
    assert sql("SELECT count(*) FROM ops.metrics WHERE service = 'backend'") == "0"


def test_the_proxy_says_what_it_takes(proxy: Proxy):
    """When it is asked to, like any service. It sends that to itself."""
    if not Path("/sys/fs/cgroup/cpu.stat").exists():
        assert not os.environ.get("CI"), "CI has it"
        pytest.skip("Linux keeps no such file here")
    proxy.start()
    ask = urllib.request.Request(proxy.url + "/hardware", method="POST", headers={"Authorization": "Bearer secret"})
    with urllib.request.urlopen(ask, timeout=10) as answer:
        assert answer.status == 204
    until(lambda: sql("SELECT count(*) FROM ops.metric_points WHERE service = 'moxie' AND metric = 'service.memory'") == "1", "its memory")
    assert sql("SELECT unit FROM ops.metrics WHERE service = 'moxie' AND name = 'service.memory'") == "MB"
