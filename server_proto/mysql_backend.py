"""MySQL connections and explicit transactions for the player database."""

from contextlib import contextmanager
from enum import Enum
from queue import Empty, Full, LifoQueue


WRITE_GATE_TABLE_SQL = """
CREATE TABLE us90_write_gate (
    lock_id TINYINT UNSIGNED PRIMARY KEY,
    CHECK (lock_id = 1)
) ENGINE=InnoDB
"""
WRITE_GATE_SEED_SQL = "INSERT INTO us90_write_gate (lock_id) VALUES (1)"
_LOCK_WRITE_GATE_SQL = "SELECT lock_id FROM us90_write_gate WHERE lock_id = 1 FOR UPDATE"
_COM_RESET_CONNECTION = 0x1F


class TransactionMode(Enum):
    DEFERRED = "BEGIN"
    IMMEDIATE = "BEGIN IMMEDIATE"
    READ_SNAPSHOT = "READ SNAPSHOT"


class MySQLWriteGateUnavailable(RuntimeError):
    """The shared InnoDB write gate has no lock row."""


class MySQLBackend:
    """Lease an exclusive PyMySQL connection per session.

    Configure the connection factory with the target schema and TLS options.
    Create and seed the write gate through schema migration before starting
    writers. All writers using IMMEDIATE must use the same schema and gate.
    """

    def __init__(self, connect, *, time_zone="+00:00", database=None, idle_capacity=0):
        if idle_capacity < 0 or (idle_capacity and not database):
            raise ValueError("Connection reuse requires a fixed database and a nonnegative idle capacity")
        self._connect = connect
        self._time_zone = time_zone
        self._database = database
        self._idle = LifoQueue(idle_capacity) if idle_capacity else None

    @staticmethod
    def _discard(connection):
        if connection.open:
            connection.close()

    def _checkout(self):
        if self._idle is not None:
            from pymysql import MySQLError

            while True:
                try:
                    connection, profile = self._idle.get_nowait()
                except Empty:
                    break
                try:
                    connection.ping(reconnect=False)
                    return connection, profile
                except (MySQLError, OSError):
                    self._discard(connection)

        connection = self._connect()
        try:
            connection.autocommit(True)
            with connection.cursor() as cursor:
                cursor.execute("SET SESSION time_zone = %s", (self._time_zone,))
            profile = (connection.charset, connection.collation, connection.sql_mode) if self._idle is not None else None
            return connection, profile
        except BaseException:
            self._discard(connection)
            raise

    def _release(self, connection, profile):
        if not connection.open:
            return
        if self._idle is None:
            self._discard(connection)
            return
        from pymysql import MySQLError

        try:
            # PyMySQL exposes these protocol methods but has no public reset method.
            connection._execute_command(_COM_RESET_CONNECTION, b"")
            connection._read_ok_packet()
            charset, collation, sql_mode = profile
            connection.set_character_set(charset, collation)
            connection.select_db(self._database)
            connection.autocommit(True)
            with connection.cursor() as cursor:
                if sql_mode is None:
                    cursor.execute("SET SESSION time_zone=%s", (self._time_zone,))
                else:
                    cursor.execute("SET SESSION time_zone=%s, SESSION sql_mode=%s", (self._time_zone, sql_mode))
            self._idle.put_nowait((connection, profile))
        except (Full, MySQLError, OSError):
            self._discard(connection)

    def close_idle(self):
        if self._idle is None:
            return
        while True:
            try:
                connection, _ = self._idle.get_nowait()
            except Empty:
                return
            self._discard(connection)

    @contextmanager
    def session(self):
        """Open an autocommit session for queries outside explicit transactions."""
        connection, profile = self._checkout()
        try:
            yield connection
        finally:
            self._release(connection, profile)

    @contextmanager
    def transaction(self, mode=TransactionMode.DEFERRED):
        """Run work in one transaction, with a shared write lock for IMMEDIATE."""
        mode = TransactionMode(mode)
        with self.session() as connection:
            try:
                if mode is TransactionMode.READ_SNAPSHOT:
                    with connection.cursor() as cursor:
                        cursor.execute("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ")
                        cursor.execute("START TRANSACTION WITH CONSISTENT SNAPSHOT, READ ONLY")
                else:
                    connection.begin()
                if mode is TransactionMode.IMMEDIATE:
                    with connection.cursor() as cursor:
                        cursor.execute(_LOCK_WRITE_GATE_SQL)
                        if cursor.fetchone() is None:
                            raise MySQLWriteGateUnavailable("The shared MySQL write gate row is missing")
                yield connection
                connection.commit()
            except BaseException as error:
                try:
                    connection.rollback()
                except Exception as rollback_error:
                    error.add_note(f"MySQL rollback also failed ({type(rollback_error).__name__})")
                raise
