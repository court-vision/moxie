"""Little checks in the code, and what a service measures.

    from metrics_client import check, in_a_row, metric

    MOVES = metric("espn.move", "A move we sent to ESPN", subject="source", unit="ms", alert=in_a_row(
        3, across="team", level="critical", title="ESPN isn't taking our moves",
        do="ESPN may have changed its write API. Check one move by hand."))

    MOVES.ok(source="pickup", team=25)
    MOVES.refused(source="pickup", team=25, why="roster is full")    # a normal no, which no rule counts
    MOVES.failed(source="pickup", team=25, why="ESPN gave no reason")

    with MOVES.timed(source="pickup", team=25):                      # or this, which times it and sees how it ended
        send(move)

    PRICES = check("board.prices", "A board has enough prices", subject="board", level="warning",
                   do="The morning build stored a short board. See the Model page.")

    PRICES(len(prices) > 300, board="points", saw=len(prices))

A metric is a problem when so many fail `in_a_row`, when they fail too `often`, when they take too long (`over` a limit) or when
nothing comes any more (`silent`). It may have a rule of each kind.

Declare one at the top of a module, beside the code that it is about. What names its subject is the keyword that says
which one a point is of; every other keyword is a label. A label or a subject is an id or one of a small set, never a
name, an address or what somebody wrote.

A service calls `start` once it runs and `stop` before it ends. Until `start`, and without an address to send to, nothing
is kept, so a test or a local run needs neither. Nothing here raises, waits or talks to a database: a point goes in a queue
in memory, and a thread that lives only while there is something to send sends it. `flush` alone waits, for a caller that is
about to have its points read back.
"""

from metrics_client.client import flush, recording, start, stop
from metrics_client.container import hardware
from metrics_client.metrics import Check, Metric, Run, check, in_a_row, metric, often, over, silent

__all__ = ["Check", "Metric", "Run", "check", "flush", "hardware", "in_a_row", "metric", "often", "over", "recording", "silent",
           "start", "stop"]
