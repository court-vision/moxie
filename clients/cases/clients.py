"""Every client, as a program that does what a case tells it to (its `player`), and what stands in for the metrics proxy."""

import gzip
import http.server
import json
import os
import shutil
import subprocess
import sys
import threading
import time
from collections.abc import Callable, Sequence
from pathlib import Path
from typing import Any, Optional

CLIENTS = Path(__file__).resolve().parents[1]
WAITS = (0.05, 0.1)     # between tries, so a case doesn't take a minute


def until(true: Callable[[], object], what: str = "it", most: float = 20) -> None:
    end = time.monotonic() + most
    while not true():
        assert time.monotonic() < end, f"{what} never happened"
        time.sleep(0.005)


class Player:
    """One process with a client in it."""

    def __init__(self, program: Sequence[str]) -> None:
        self._runs = subprocess.Popen(program, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True,
                                      env={**os.environ, "GORACE": "atexit_sleep_ms=0"})     # or each ends a second late

    def tell(self, do: str, **more: Any) -> dict[str, Any]:
        assert self._runs.stdin and self._runs.stdout
        self._runs.stdin.write(json.dumps({"do": do, **more}) + "\n")
        self._runs.stdin.flush()
        said = self._runs.stdout.readline()
        assert said, f"the player ended at {do}"
        return json.loads(said)

    def __call__(self, do: str, **more: Any) -> dict[str, Any]:
        """Tells it something that it has to take."""
        said = self.tell(do, **more)
        assert "error" not in said, said
        return said

    def start(self, url: str, *known: str, service: str = "backend", token: str = "secret", waits: Sequence[float] = WAITS) -> None:
        for name in known:
            self("metric", name=name, about="A thing", subject="which")
        self("start", service=service, url=url, token=token, waits=waits)

    def end(self) -> None:
        assert self._runs.stdin and self._runs.stdout
        self._runs.stdin.close()
        self._runs.stdout.close()
        assert self._runs.wait(30) == 0     # Go's race detector says so at the end


class Proxy:
    """Takes what the metrics proxy takes, and notes it. `answers` says what becomes of the next batches, one after another:
    a status, a change to the usual answer, an answer that isn't one, or no answer at all (None)."""

    def __init__(self, **pace: Any) -> None:
        self.pace = {"gather_ms": 60_000, "full": 500, "hold": 5000, **pace}
        self.answers: list[int | dict[str, Any] | bytes | None] = []
        self.always: Optional[int] = None           # a status for every batch
        self.tries: list[list[dict[str, Any]]] = []     # every batch that came, taken or not
        self.batches: list[list[dict[str, Any]]] = []   # those that were taken
        self.said: list[dict[str, Any]] = []
        self.asked: list[tuple[str, str]] = []      # each call's path and token
        proxy = self

        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def do_POST(self) -> None:
                body = self.rfile.read(int(self.headers["Content-Length"]))
                assert self.headers["Content-Encoding"] == "gzip" and self.headers["Content-Type"] == "application/json"
                proxy.asked.append((self.path, self.headers["Authorization"]))
                answer = proxy.answer(self.path, json.loads(gzip.decompress(body)))
                if answer is None:
                    self.close_connection = True
                    return
                status, said = answer
                self.send_response(status)
                if status in (301, 302, 307, 308):
                    self.send_header("Location", "/elsewhere")
                self.send_header("Content-Length", str(len(said)))
                self.end_headers()
                self.wfile.write(said)

            def do_GET(self) -> None:
                proxy.asked.append((self.path, self.headers.get("Authorization", "")))
                self.send_error(404)

            def log_message(self, format: str, *args: Any) -> None: ...

        self._server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self._server.server_address[1]}"
        threading.Thread(target=self._server.serve_forever, args=(0.01,), daemon=True).start()

    @property
    def points(self) -> list[dict[str, Any]]:
        return [point for batch in self.batches for point in batch]

    def answer(self, path: str, message: dict[str, Any]) -> Optional[tuple[int, bytes]]:
        if path == "/v1/metrics":
            self.said.append(message)
            return 200, json.dumps({"pace": self.pace}).encode()
        assert path == "/v1/points", path
        points = message["points"]
        self.tries.append(points)
        how = self.always or (self.answers.pop(0) if self.answers else {})
        if how is None:
            return None
        if isinstance(how, int):
            return how, b"no"
        self.batches.append(points)
        if isinstance(how, bytes):
            return 200, how
        return 200, json.dumps({"saved": len(points), "known": 0, "left_out": 0, "pace": self.pace, **how}).encode()

    def close(self) -> None:
        self._server.shutdown()
        self._server.server_close()


def built(language: str, into: Path) -> Optional[list[str]]:
    """The command that runs a client's player, or None where what it is built with isn't there."""
    if language == "python":
        return [sys.executable, str(CLIENTS / "python/tests/player.py")]
    if not shutil.which({"go": "go", "rust": "cargo"}[language]):
        return None
    if language == "go":
        subprocess.run(["go", "build", "-race", "-o", into / "player", "./player"], cwd=CLIENTS / "go", check=True)
        return [str(into / "player")]
    subprocess.run(["cargo", "build", "-q", "--locked", "--all-features", "--example", "player", "--target-dir", "target"],
                   cwd=CLIENTS / "rust", check=True)
    return [str(CLIENTS / "rust/target/debug/examples/player")]
