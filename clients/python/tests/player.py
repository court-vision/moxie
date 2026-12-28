"""Does with the Python client what the list of cases tells it to: a line of JSON says what, and a line of JSON says what came of
it. Every client has one, and clients/cases has the list."""

import json
import sys
from datetime import datetime
from typing import Any

import metrics_client
from metrics_client import client


def _spec(o: dict[str, Any]) -> dict[str, Any]:
    return {name: o[name] for name in ("subject", "unit") if name in o}


_made: dict[str, Any] = {}


def _more(o: dict[str, Any]) -> dict[str, Any]:
    more: dict[str, Any] = {name: o[name] for name in ("detail", "once") if name in o}
    if "at" in o:
        more["at"] = datetime.fromisoformat(o["at"])
    if "subject" in o:
        more[_made[o["name"]].subject or "subject"] = o["subject"]
    return {**more, **o.get("labels", {})}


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
                o["name"], o["about"], alert=[metrics_client.in_a_row(**alert) for alert in o.get("alerts", [])], **_spec(o))
        case "check":
            _made[o["name"]] = metrics_client.check(o["name"], o["about"], level=o["level"], do=o["advice"], **_spec(o))
        case "ok":
            for _ in range(o.get("times", 1)):
                _made[o["name"]].ok(value=o.get("value"), **_more(o))
        case "refused" | "failed":
            getattr(_made[o["name"]], o["do"])(o["why"], value=o.get("value"), **_more(o))
        case "is":
            return {"so": _made[o["name"]](o["so"], saw=o.get("value"), why=o.get("why"), **_more(o))}
        case other:
            return {"error": f"no such thing: {other}"}
    return {}


for line in sys.stdin:
    try:
        said = play(json.loads(line))
    except Exception as odd:  # a declaration that is refused
        said = {"error": str(odd)}
    print(json.dumps(said), flush=True)
