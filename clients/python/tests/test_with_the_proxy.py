"""The client and the metrics proxy itself, with a real database and a notification service that is made up: what goes in at
one end comes out as rows and as one message, also when the proxy is replaced or was never there."""

import http.server
import json
import os
import shutil
import socket
import subprocess
import threading
import time
import urllib.request
from collections.abc import Callable, Generator
from pathlib import Path
from typing import Any, Optional

import pytest

from metrics_client.client import Client, posts_to

REPO = Path(__file__).resolve().parents[3]
MOVE: Any = {"name": "espn.move", "about": "A move", "subject": "source", "rules": [
    {"kind": "in_a_row", "count": 2, "across": "team", "level": "critical", "title": "Moves fail", "do": "Look at one."}]}


def until(true: Callable[[], object], what: str) -> None:
    end = time.monotonic() + 20
    while not true():
        assert time.monotonic() < end, f"{what} never happened"
        time.sleep(0.02)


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
        threading.Thread(target=self.server.serve_forever, daemon=True).start()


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

    def stop(self) -> None:
        if self.running:
            self.running.terminate()
            assert self.running.wait(15) == 0
            self.running = None


@pytest.fixture(scope="module")
def program(tmp_path_factory: pytest.TempPathFactory) -> Path:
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
def proxy(program: Path, phone: Phone) -> Generator[Proxy]:
    sql("TRUNCATE ops.metrics, ops.metric_points, ops.metric_days, ops.alerts")
    proxy = Proxy(program, phone)
    yield proxy
    proxy.stop()


@pytest.fixture
def client(proxy: Proxy) -> Generator[Client]:
    client = Client(waits=(0.1, 0.2))
    client.know(MOVE)
    client.start("backend", posts_to(proxy.url, "secret"))
    yield client
    client.stop(5)


_nth = 0


def move(outcome: str, team: int, **more: Any) -> Any:
    global _nth
    _nth += 1
    at = f"{time.strftime('%Y-%m-%dT%H:%M:%S', time.gmtime())}.{_nth:06d}Z"
    return {"id": f"00000000-0000-4000-8000-{os.urandom(6).hex()}", "at": at, "metric": "espn.move", "outcome": outcome,
            "subject": "pickup", "labels": {"team": str(team)}, **more}


def test_an_alert_reaches_a_phone_once(proxy: Proxy, phone: Phone, client: Client):
    client.add(move("failed", 25, why="no reason"))     # the proxy isn't there yet, and nothing notices
    time.sleep(0.3)
    proxy.start()
    until(lambda: sql("SELECT count(*) FROM ops.metric_points") == "1", "the first point")
    assert sql("SELECT rules->0->>'title' FROM ops.metrics WHERE name = 'espn.move'") == "Moves fail"
    assert phone.asked == 0

    phone.answer = 502          # the notification service is being replaced
    client.add(move("failed", 24, why="still no reason"))
    until(lambda: phone.asked, "the alert")
    proxy.stop()                # and so is the proxy
    phone.answer = 200
    client.add(move("failed", 23))
    proxy.start()
    until(lambda: phone.got, "the alert from the next build")
    until(lambda: sql("SELECT failures FROM ops.alerts") == "3", "the third failure")
    client.add(move("failed", 25))
    until(lambda: sql("SELECT count(*) FROM ops.metric_points") == "4", "the fourth")

    client.add(move("ok", 25))
    client.add(move("refused", 25, why="roster is full"))
    client.stop(5)
    until(lambda: len(phone.got) == 2, "that it recovered")
    first, second = phone.got
    assert (first["title"], first["by"], first["user_id"]) == ("Moves fail", "push", 1)
    assert "still no reason" in first["body"] and "What to do: Look at one." in first["body"]
    assert second["title"] == "Recovered: Moves fail" and second["tag"] == first["tag"] and second["key"] != first["key"]
    assert sql("SELECT concat_ws(' ', points, ok, refused, failed) FROM ops.metric_days") == "6 1 1 4"


def test_another_token(proxy: Proxy, client: Client):
    proxy.start()
    until(lambda: client._thread is None, "the start")
    stranger = Client(waits=(0.05,))
    stranger.start("backend", posts_to(proxy.url, "guess"))
    time.sleep(0.3)
    assert stranger._to_say     # it keeps trying: the token may be the one that is about to be changed
    stranger.stop(5)
