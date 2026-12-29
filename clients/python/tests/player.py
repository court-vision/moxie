"""Does with the Python client what the list of cases tells it to: a line of JSON says what, and a line of JSON says what came of
it. Every client has one, and clients/cases has the list."""

import asyncio
import json
import socket
import sys
import threading
import time
from collections.abc import AsyncIterator
from datetime import datetime
from typing import Any

import uvicorn
from fastapi import FastAPI, Request, Response
from fastapi.responses import StreamingResponse

import metrics_client
from metrics_client import client


def _spec(o: dict[str, Any]) -> dict[str, Any]:
    return {name: o[name] for name in ("subject", "unit") if name in o}


_made: dict[str, Any] = {}


def _rule(alert: dict[str, Any]) -> Any:
    return getattr(metrics_client, alert.get("kind", "in_a_row"))(**{name: said for name, said in alert.items() if name != "kind"})


class Full(Exception): ...


class Lost(Exception): ...


def _timed(o: dict[str, Any]) -> None:
    """Something that takes `wait` seconds and ends as `ends` says."""
    more = _more(o)
    said = {name: more.pop(name) for name in ("detail", "once") if name in more}
    with _made[o["name"]].timed(refused=Full, **more) as run:
        time.sleep(o.get("wait", 0))
        if said or "value" in o or "later" in o:
            run.say(value=o.get("value"), **said, **o.get("later", {}))
        for what in ("refused", "failed"):
            if what in o:
                getattr(run, what)(o[what])
        if o.get("left_out"):
            run.leave_out()
        match o.get("ends"):
            case "a normal no":
                raise Full("words that nobody may keep")
            case "an error":
                raise Lost("words that nobody may keep")
            case "a crash":
                raise IndexError("words that nobody may keep")
            case "called off":
                raise asyncio.CancelledError
            case _: ...


def _more(o: dict[str, Any]) -> dict[str, Any]:
    more: dict[str, Any] = {name: o[name] for name in ("detail", "once") if name in o}
    if "at" in o:
        more["at"] = datetime.fromisoformat(o["at"])
    if "subject" in o:
        more[_made[o["name"]].subject or "subject"] = o["subject"]
    return {**more, **o.get("labels", {})}


def _serve() -> int:
    """Answers a few routes, each request timed."""
    from metrics_client import hardware     # a service that does neither doesn't say that it does
    from metrics_client.asgi import Timed, when_asked

    app = FastAPI()
    app.add_middleware(Timed)
    app.add_route("/hardware", when_asked(hardware.look), methods=["POST"])

    @app.get("/health")
    async def health() -> None: ...

    @app.get("/things/{id}")
    async def thing(id: str) -> str:
        return "a thing"

    @app.post("/things/{id}")
    async def no(id: str) -> Response:
        return Response(status_code=409)

    @app.get("/down")
    async def down() -> Response:
        return Response(status_code=503)

    @app.get("/crash")
    async def crash() -> None:
        raise RuntimeError("a slip")

    @app.get("/slow")
    async def slow(request: Request) -> None:
        for _ in range(30):
            if await request.is_disconnected():
                return
            await asyncio.sleep(0.01)

    @app.get("/stream")
    async def stream() -> StreamingResponse:
        async def events() -> AsyncIterator[str]:
            yield "data: 1\n\n"
            await asyncio.sleep(0.3)
            yield "data: 2\n\n"
        return StreamingResponse(events(), media_type="text/event-stream")

    listener = socket.create_server(("127.0.0.1", 0))
    server = uvicorn.Server(uvicorn.Config(app, log_config=None, log_level="critical"))
    threading.Thread(target=server.run, args=([listener],), daemon=True).start()
    while not server.started:       # a request that comes before then waits, and nobody times that
        time.sleep(0.005)
    return listener.getsockname()[1]


def play(o: dict[str, Any]) -> dict[str, Any]:
    match o["do"]:
        case "defaults":
            return {"waits": client.WAITS, "pace": client.FIRST_PACE, "timeout": client.TIMEOUT}
        case "start":
            if "waits" in o:
                client._client._waits = tuple(o["waits"])
            metrics_client.start(o["service"], url=o["url"], token=o["token"])
        case "stop":
            metrics_client.stop(o["timeout"])
        case "flush":
            return {"taken": metrics_client.flush(o["timeout"])}
        case "metric":
            _made[o["name"]] = metrics_client.metric(
                o["name"], o["about"], alert=[_rule(alert) for alert in o.get("alerts", [])], **_spec(o))
        case "check":
            _made[o["name"]] = metrics_client.check(o["name"], o["about"], level=o["level"], do=o["advice"], **_spec(o))
        case "ok":
            for _ in range(o.get("times", 1)):
                _made[o["name"]].ok(value=o.get("value"), **_more(o))
        case "refused" | "failed":
            getattr(_made[o["name"]], o["do"])(o["why"], value=o.get("value"), **_more(o))
        case "timed":
            try:
                _timed(o)
            except BaseException as error:
                return {"raised": type(error).__name__}
        case "is":
            return {"so": _made[o["name"]](o["so"], saw=o.get("value"), why=o.get("why"), **_more(o))}
        case "container":
            from metrics_client import hardware
            at = datetime.fromisoformat(o["at"])
            hardware._own.read, hardware._own.now = hardware.files(o["root"]), lambda: at
        case "hardware":
            from metrics_client import hardware
            hardware.look()
        case "serve":
            return {"port": _serve()}
        case other:
            return {"error": f"no such thing: {other}"}
    return {}


for line in sys.stdin:
    try:
        said = play(json.loads(line))
    except Exception as odd:  # a declaration that is refused
        said = {"error": str(odd)}
    print(json.dumps(said), flush=True)
