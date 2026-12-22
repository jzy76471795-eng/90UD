"""Connection selection for the shared player database."""

import os
import sqlite3
from typing import Any


def open_player_database(path: str | os.PathLike[str], **options: Any) -> sqlite3.Connection:
    """Open the current SQLite backend using the caller's connection options."""
    return sqlite3.connect(path, **options)
