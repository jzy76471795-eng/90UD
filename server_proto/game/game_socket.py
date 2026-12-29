"""Poll the owning Game socket without changing its send deadline."""
from __future__ import annotations

import errno
import select
import socket


def recv_game_chunk(client: socket.socket, timeout: float) -> bytes:
    """Keep receive polling separate from the socket's bounded send timeout."""
    try:
        readable, _, _ = select.select([client], [], [], timeout)
    except ValueError as error:
        # Session revocation may close this socket from another thread.
        if client.fileno() < 0:
            raise OSError(errno.EBADF, "Game receive socket closed") from error
        raise
    if not readable:
        raise socket.timeout("Game receive poll elapsed")
    return client.recv(4096)
