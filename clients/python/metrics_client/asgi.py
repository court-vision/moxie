"""What a service that people or other services call has to say of itself: how long its requests take, and what its container does.

How long a service takes to answer, by route, is `api.request`, which means the same in every service and in every language's
client.

    from metrics_client.asgi import Timed

    app.add_middleware(Timed)       # last, so that it is the outermost

Its subject is the method and the route's pattern (`GET /v1/players/{player_id}`), its value the time in ms, its label
`status`. Under 400 is ok, 400 to 499 refused (a normal no, and 499 is a caller who left before there was an answer), the
rest failed. A path that no route matched, `QUIET`, a preflight and a HEAD are left out. A stream of events is timed
until its first byte, since how long it stays open says nothing about how fast it was.

A service that already knows how long its requests took says so with `answered`, and needs no middleware.

How much memory and processor its container takes is measured each time a clock asks for it, by a route (`hardware`).
"""

from __future__ import annotations

import asyncio
import time
from collections.abc import Awaitable, Callable, Collection, MutableMapping
from datetime import datetime, timezone
from typing import TYPE_CHECKING, Any, Optional

from metrics_client.client import token_is
from metrics_client.metrics import in_a_row, metric, often

if TYPE_CHECKING:       # only `when_asked` needs Starlette
    from starlette.requests import Request
    from starlette.responses import Response

REQUESTS = metric("api.request", "A request that a service answered", subject="route", unit="ms", alert=[
    in_a_row(5, level="warning", title="A route keeps failing",
             do="Look at the service's logs for that route, at the time of the last failure."),
    often(10, of=50, level="warning", title="A route often fails",
          do="Its page has the failed ones, with what they answered and when. The service's logs say why.")])

QUIET = frozenset({"/", "/health", "/ping", "/hardware"})
LEFT = 499      # nginx's word for a caller who left before there was an answer
METHODS = frozenset({"GET", "POST", "PUT", "PATCH", "DELETE", "CONNECT", "TRACE"})

type Scope = MutableMapping[str, Any]
type Message = MutableMapping[str, Any]
type Receive = Callable[[], Awaitable[Message]]
type Send = Callable[[Message], Awaitable[None]]
type App = Callable[[Scope, Receive, Send], Awaitable[None]]


def answered(method: str, route: str, status: int, ms: float, *, at: datetime, detail: Any = None, **labels: Any) -> None:
    """One request, by the route's pattern and never by its address, which can hold an id. `at` is when it came in. A route for
    any method takes any word a caller sends, and a subject isn't for callers to write: what isn't HTTP's own is `OTHER`."""
    route = f"{method if method in METHODS else 'OTHER'} {route}"
    said: dict[str, Any] = {"value": ms, "at": at, "detail": detail, "route": route, "status": status, **labels}
    if status < 400:
        REQUESTS.ok(**said)
    elif status < 500:
        REQUESTS.refused(f"answered {status}", **said)
    else:
        REQUESTS.failed(f"answered {status}", **said)


class Timed:
    """ASGI middleware that times every request. Add it last, so that it times all the others too. `quiet` is what it leaves
    out, by the path or by the route's pattern: a service that answers every unknown path with a page names that one here.

    The routes of an app that is mounted in another go by their own pattern, without the path it is mounted at: Starlette
    leaves no more than that. A router that is included has its prefix."""

    def __init__(self, app: App, *, quiet: Collection[str] = QUIET) -> None:
        self._app = app
        self._quiet = quiet

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        if scope["type"] != "http" or scope["method"] in ("OPTIONS", "HEAD") or scope["path"] in self._quiet:
            await self._app(scope, receive, send)
            return
        at, began = datetime.now(timezone.utc), time.perf_counter()
        status: Optional[int] = None
        gone = streams = told = False

        def tell(status: int) -> None:
            """Once, when the answer is over: neither work that a service does after it nor a slip there is part of it."""
            nonlocal told
            if not told and (route := route_of(scope)) and route not in self._quiet:
                answered(scope["method"], route, status, (time.perf_counter() - began) * 1000, at=at)
            told = True

        async def hear() -> Message:
            nonlocal gone
            message = await receive()
            gone = gone or message["type"] == "http.disconnect"
            return message

        async def note(message: Message) -> None:
            nonlocal status, streams
            await send(message)
            if message["type"] == "http.response.start":
                status = LEFT if gone else message["status"]
                streams = any(name.lower() == b"content-type" and value.startswith(b"text/event-stream")
                              for name, value in message.get("headers", ()))
            elif message["type"] == "http.response.body" and (not message.get("more_body") or (streams and message.get("body"))):
                tell(status or 500)

        try:
            await self._app(scope, hear, note)
        except asyncio.CancelledError:
            tell(status or LEFT)
            raise
        except Exception:               # also when it broke halfway through an answer that began well
            tell(LEFT if gone and not status else 500)
            raise
        tell(status or (LEFT if gone else 500))


def when_asked(look: Callable[[], None]) -> Callable[[Request], Awaitable[Response]]:
    """A route by which a clock has the service take a look. Who asks brings the token that `start` was given, as a bearer.
    `look` is `hardware.look`, or one of the service's own at something that can't measure itself."""
    from starlette.responses import Response

    async def answer(request: Request) -> Response:
        kind, _, token = request.headers.get("authorization", "").partition(" ")
        if kind != "Bearer" or not token_is(token):
            return Response(status_code=401)
        await asyncio.to_thread(look)
        return Response(status_code=204)
    return answer


def route_of(scope: Scope) -> Optional[str]:
    """The pattern of the route that took a request, once it has, as Starlette and FastAPI leave it in the scope."""
    route: Any = scope.get("route")
    if (methods := getattr(route, "methods", None)) and scope["method"] not in methods:
        return None                         # a 405: the path is known, and no route is for this method
    fastapi: Any = scope.get("fastapi")     # from 0.137 on, a router's own route lacks the prefix that it was included with
    if isinstance(fastapi, dict) and (path := getattr(fastapi.get("effective_route_context"), "path", None)):   # pyright: ignore[reportUnknownMemberType, reportUnknownArgumentType]
        return path
    return getattr(route, "path", None)
