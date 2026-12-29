"""The request timer, on a real app and on what no framework would do."""

import asyncio
import subprocess
import sys
from collections.abc import AsyncIterator
from contextlib import nullcontext
from typing import Any

import httpx
import pytest
from fastapi import APIRouter, BackgroundTasks, FastAPI, HTTPException
from fastapi.responses import StreamingResponse

from metrics_client import recording
from metrics_client.asgi import REQUESTS, Timed
from metrics_client.hardware import Container, Reading


def an_app() -> FastAPI:
    app, players, late = FastAPI(), APIRouter(prefix="/players"), APIRouter()

    @players.get("/{player_id}")
    async def player(player_id: int) -> int:    # pyright: ignore[reportUnusedFunction]
        if player_id == 0:
            raise RuntimeError("broken")
        if player_id < 0:
            raise HTTPException(404)
        return player_id

    @late.get("/events")
    async def events() -> StreamingResponse:    # pyright: ignore[reportUnusedFunction]
        async def each() -> AsyncIterator[str]:
            yield "data: 1\n\n"
            await asyncio.sleep(0.3)
            yield "data: 2\n\n"
        return StreamingResponse(each(), media_type="text/event-stream")

    @late.post("/later")
    async def later(tasks: BackgroundTasks) -> None:    # pyright: ignore[reportUnusedFunction]
        tasks.add_task(asyncio.sleep, 0.3)

    @app.get("/health")
    async def health() -> None: ...             # pyright: ignore[reportUnusedFunction]

    app.include_router(players, prefix="/v1")
    app.include_router(late)
    app.add_middleware(Timed)
    return app


def ask(*asked: tuple[str, str]) -> list[Any]:
    async def every() -> None:
        async with httpx.AsyncClient(transport=httpx.ASGITransport(an_app(), raise_app_exceptions=False), base_url="http://it") as http:
            for method, path in asked:
                await http.request(method, path)
    with recording() as points:
        asyncio.run(every())
    return points


def test_each_answer_by_the_pattern_of_its_route():
    points = ask(("GET", "/v1/players/5104157"), ("GET", "/v1/players/-1"), ("GET", "/v1/players/0"), ("GET", "/v1/players/x"))
    assert [(p["metric"], p["subject"], p["outcome"], p["labels"], p.get("why")) for p in points] == [
        ("api.request", "GET /v1/players/{player_id}", "ok", {"status": "200"}, None),
        ("api.request", "GET /v1/players/{player_id}", "refused", {"status": "404"}, "answered 404"),
        ("api.request", "GET /v1/players/{player_id}", "failed", {"status": "500"}, "answered 500"),
        ("api.request", "GET /v1/players/{player_id}", "refused", {"status": "422"}, "answered 422")]
    assert all(0 < p["value"] < 5000 for p in points)


def test_what_is_left_out():
    assert ask(("GET", "/health"), ("GET", "/wp-login.php"), ("OPTIONS", "/v1/players/1"), ("HEAD", "/v1/players/1"),
               ("DELETE", "/v1/players/1"), ("PUT", "/later")) == []


def test_the_route_that_takes_every_path_can_be_left_out():
    app = an_app()

    @app.get("/{path:path}")
    async def page(path: str) -> str:           # pyright: ignore[reportUnusedFunction]
        return "the page"

    async def every() -> None:
        async with httpx.AsyncClient(transport=httpx.ASGITransport(Timed(app, quiet={"/{path:path}"})), base_url="http://it") as http:
            await http.get("/latency")
            await http.get("/wp-login.php")
            await http.get("/v1/players/1")
    app.user_middleware.clear()
    with recording() as points:
        asyncio.run(every())
    assert [p.get("subject") for p in points] == ["GET /v1/players/{player_id}"]


def test_neither_an_open_stream_nor_work_after_the_answer_is_waited_for():
    events, later = ask(("GET", "/events"), ("POST", "/later"))
    assert events["value"] < 250 and later["value"] < 250


@pytest.mark.parametrize("status, begun", [("499", False), ("200", True)])
def test_a_caller_who_leaves(status: str, begun: bool):
    async def slow(scope: Any, receive: Any, send: Any) -> None:
        scope["route"] = type("Route", (), {"path": "/slow"})
        if begun:
            await send({"type": "http.response.start", "status": 200, "headers": []})
        await asyncio.sleep(5)

    async def leave() -> None:
        async def send(message: Any) -> None: ...
        async def receive() -> Any: ...
        asked = asyncio.create_task(Timed(slow)({"type": "http", "method": "GET", "path": "/slow"}, receive, send))     # pyright: ignore[reportArgumentType]
        await asyncio.sleep(0.05)
        asked.cancel()
        with pytest.raises(asyncio.CancelledError):
            await asked

    with recording() as points:
        asyncio.run(leave())
    assert [(p.get("subject"), p.get("labels")) for p in points] == [("GET /slow", {"status": status})]


def test_an_answer_that_breaks_halfway():
    async def breaks(scope: Any, receive: Any, send: Any) -> None:
        scope["route"] = type("Route", (), {"path": "/breaks"})
        await send({"type": "http.response.start", "status": 200, "headers": []})
        raise RuntimeError("the database went away")

    async def send(message: Any) -> None: ...
    async def receive() -> Any: ...
    with recording() as points, pytest.raises(RuntimeError):
        asyncio.run(Timed(breaks)({"type": "http", "method": "GET", "path": "/breaks"}, receive, send))     # pyright: ignore[reportArgumentType]
    assert [p["outcome"] for p in points] == ["failed"]


def test_what_goes_wrong_after_the_answer_isnt_the_answers():
    async def tidies(scope: Any, receive: Any, send: Any) -> None:
        scope["route"] = type("Route", (), {"path": "/tidies"})
        await send({"type": "http.response.start", "status": 200, "headers": []})
        await send({"type": "http.response.body", "body": b"done"})
        raise RuntimeError("the work after it broke")

    async def send(message: Any) -> None: ...
    async def receive() -> Any: ...
    with recording() as points, pytest.raises(RuntimeError):
        asyncio.run(Timed(tidies)({"type": "http", "method": "GET", "path": "/tidies"}, receive, send))     # pyright: ignore[reportArgumentType]
    assert [(p["outcome"], p.get("labels")) for p in points] == [("ok", {"status": "200"})]


def test_an_open_stream_is_told_of_at_its_first_event():
    async def stays(scope: Any, receive: Any, send: Any) -> None:
        scope["route"] = type("Route", (), {"path": "/stays"})
        await send({"type": "http.response.start", "status": 200, "headers": [(b"content-type", b"text/event-stream")]})
        for body, more in ((b"", True), (b"data: 1\n\n", True), (b"data: 2\n\n", True), (b"", False)):
            await send({"type": "http.response.body", "body": body, "more_body": more})
            seen.append(len(points))

    async def send(message: Any) -> None: ...
    async def receive() -> Any: ...
    seen: list[int] = []
    with recording() as points:
        asyncio.run(Timed(stays)({"type": "http", "method": "GET", "path": "/stays"}, receive, send))     # pyright: ignore[reportArgumentType]
    assert seen == [0, 1, 1, 1] and len(points) == 1


def test_a_caller_who_was_gone_before_the_answer():
    async def slow(scope: Any, receive: Any, send: Any) -> None:
        scope["route"] = type("Route", (), {"path": "/slow"})
        assert (await receive())["type"] == "http.disconnect"
        await send({"type": "http.response.start", "status": 200, "headers": []})
        await send({"type": "http.response.body", "body": b""})

    async def send(message: Any) -> None: ...
    async def receive() -> Any:
        return {"type": "http.disconnect"}
    with recording() as points:
        asyncio.run(Timed(slow)({"type": "http", "method": "GET", "path": "/slow"}, receive, send))     # pyright: ignore[reportArgumentType]
    assert [(p["outcome"], p.get("labels")) for p in points] == [("refused", {"status": "499"})]


@pytest.mark.parametrize("breaks", [False, True])
def test_a_caller_who_was_gone_and_got_no_answer(breaks: bool):
    async def gives_up(scope: Any, receive: Any, send: Any) -> None:
        scope["route"] = type("Route", (), {"path": "/upload"})
        assert (await receive())["type"] == "http.disconnect"
        if breaks:
            raise RuntimeError("the caller left")       # as Starlette's request.body() does

    async def send(message: Any) -> None: ...
    async def receive() -> Any:
        return {"type": "http.disconnect"}
    with recording() as points, pytest.raises(RuntimeError) if breaks else nullcontext():
        asyncio.run(Timed(gives_up)({"type": "http", "method": "PUT", "path": "/upload"}, receive, send))     # pyright: ignore[reportArgumentType]
    assert [(p["outcome"], p.get("labels")) for p in points] == [("refused", {"status": "499"})]


def test_a_push_isnt_the_answer_and_a_caller_writes_no_word_of_the_subject():
    async def pushes(scope: Any, receive: Any, send: Any) -> None:
        scope["route"] = type("Route", (), {"path": "/any/{id}"})
        await send({"type": "http.response.push", "path": "/style.css", "headers": []})
        await send({"type": "http.response.start", "status": 200, "headers": []})
        await send({"type": "http.response.body", "body": b"done"})

    async def send(message: Any) -> None: ...
    async def receive() -> Any: ...
    with recording() as points:
        for method in ("PUT", "SOMEBODY"):
            asyncio.run(Timed(pushes)({"type": "http", "method": method, "path": "/any/7"}, receive, send))     # pyright: ignore[reportArgumentType]
    assert [(p.get("subject"), p["outcome"]) for p in points] == [("PUT /any/{id}", "ok"), ("OTHER /any/{id}", "ok")]


def test_it_is_the_same_metric_in_every_service():
    assert REQUESTS.said == {
        "name": "api.request", "about": "A request that a service answered", "subject": "route", "unit": "ms", "rules": [
            {"kind": "in_a_row", "count": 5, "level": "warning", "title": "A route keeps failing",
             "do": "Look at the service's logs for that route, at the time of the last failure."},
            {"kind": "often", "count": 10, "of": 50, "level": "warning", "title": "A route often fails",
             "do": "Its page has the failed ones, with what they answered and when. The service's logs say why."}]}


def test_a_service_without_starlette_can_say_what_it_answered():
    subprocess.run([sys.executable, "-c", "import sys; sys.modules['starlette'] = None; from metrics_client.asgi import answered"], check=True)


def test_one_look_at_a_time():
    seen: list[Reading] = []

    def read(path: str) -> str:
        if len(seen) < 1:
            seen.append(container.look())       # another who asks while this one looks
        return "usage_usec 1000000" if path.endswith("cpu.stat") else "5000000"

    container = Container(read)
    whole = container.look()
    assert (seen[0].memory, seen[0].cpu, whole.memory) == (None, None, 5.0)
    assert container.look().cpu == 0
