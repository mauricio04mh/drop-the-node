"""Where the client processes write their log (principles P6 and P7).

Every ``dtn`` command and the panel append to the same file, ``DTN_LOG_FILE``
(``logs/dtn.log`` by default): its configuration when it starts and every
operation with its ``op_id``, so that an operation can be followed through the
logs of every process (the stores log the same ``op_id``). The normal output
of a command stays clean for scripts; ``-v`` also shows the log on stderr.
"""

from __future__ import annotations

import logging
import sys
from pathlib import Path

FORMAT = "%(asctime)s pid=%(process)d %(name)s %(levelname)s %(message)s"
_OWNED = "_dtn_log_handler"  # marks the handlers this module added


def setup_logging(path: str | Path, *, verbose: bool = False) -> Path | None:
    """Send the ``dtn`` loggers to ``path`` (appending) and, if ``verbose``,
    to stderr too. Returns the file used, or None if it could not be opened:
    a command still runs without its log, and says so on stderr.

    Calling it again replaces the handlers of the previous call.
    """
    logger = logging.getLogger("dtn")
    for handler in [h for h in logger.handlers if getattr(h, _OWNED, False)]:
        logger.removeHandler(handler)
        handler.close()
    logger.setLevel(logging.INFO)
    logger.propagate = False
    formatter = logging.Formatter(FORMAT)

    used: Path | None = Path(path)
    try:
        used.parent.mkdir(parents=True, exist_ok=True)
        file_handler = logging.FileHandler(used, encoding="utf-8")
    except OSError as exc:
        print(f"warning: cannot write the log to {used}: {exc}", file=sys.stderr)
        used = None
    else:
        file_handler.setFormatter(formatter)
        setattr(file_handler, _OWNED, True)
        logger.addHandler(file_handler)

    if verbose:
        stream = logging.StreamHandler(sys.stderr)
        stream.setFormatter(formatter)
        setattr(stream, _OWNED, True)
        logger.addHandler(stream)
    return used
