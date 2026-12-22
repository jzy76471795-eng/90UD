"""Small DB-API adapter for queries already verified against InnoDB."""

from contextlib import contextmanager
import re

from pymysql.constants.SERVER_STATUS import SERVER_STATUS_IN_TRANS


SQL_LITERAL = re.compile(r"'(?:''|\\.|[^'\\])*'|\"(?:\"\"|\\.|[^\"\\])*\"|`(?:``|[^`])*`|--[^\n]*|/\*.*?\*/|\?", re.S)
BUSINESS_STATEMENT = re.compile(
    r"^\s*(?:(?:--[^\n]*(?:\n|$)|/\*(?!\!).*?\*/)\s*)*"
    r"(SELECT|INSERT|UPDATE|DELETE|REPLACE|WITH|EXPLAIN)\b", re.I | re.S,
)


class UnsupportedBusinessStatement(ValueError):
    """This API is for business SQL; schema changes run in the migrator."""


def bind_qmarks(statement):
    escaped = statement.replace("%", "%%")
    return SQL_LITERAL.sub(lambda match: "%s" if match.group() == "?" else match.group(), escaped)


def _bind_values(values):
    # sqlite3.Binary returns a memoryview. PyMySQL would serialize its repr.
    return tuple(bytes(value) if isinstance(value, memoryview) else value for value in values)


class DatabaseRow:
    def __init__(self, columns, values):
        self._columns = columns
        self._values = values
        self._positions = {}
        for index, column in enumerate(columns):
            self._positions.setdefault(column.lower(), index)

    def keys(self):
        return list(self._columns)

    def __getitem__(self, key):
        return self._values[self._positions[key.lower()] if isinstance(key, str) else key]

    def __len__(self):
        return len(self._values)

    def __iter__(self):
        return iter(self._values)


class QueryResult:
    def __init__(self, cursor):
        description = cursor.description or ()
        self._columns = tuple(column[0] for column in description)
        self._rows = iter(cursor.fetchall() if description else ())
        self.rowcount = cursor.rowcount
        self.lastrowid = cursor.lastrowid

    def fetchone(self):
        values = next(self._rows, None)
        return None if values is None else DatabaseRow(self._columns, values)

    def fetchall(self):
        return list(self)

    def __iter__(self):
        return (DatabaseRow(self._columns, values) for values in self._rows)


class MySQLStatements:
    """Execute parameterized queries on an already-scoped connection."""

    dialect = "mysql"

    def __init__(self, connection):
        self._connection = connection
        self._aborted = False
        self._savepoints = 0

    @property
    def in_transaction(self):
        return bool(self._connection.server_status & SERVER_STATUS_IN_TRANS)

    def execute(self, statement, values=None):
        if self._aborted:
            raise RuntimeError("The MySQL transaction has already been rolled back")
        if not BUSINESS_STATEMENT.match(statement):
            raise UnsupportedBusinessStatement("Only business DML and queries may use this MySQL adapter")
        with self._connection.cursor() as cursor:
            if values is None:
                cursor.execute(statement)
            else:
                cursor.execute(bind_qmarks(statement), _bind_values(values))
            return QueryResult(cursor)

    def executemany(self, statement, rows):
        if self._aborted:
            raise RuntimeError("The MySQL transaction has already been rolled back")
        if not BUSINESS_STATEMENT.match(statement):
            raise UnsupportedBusinessStatement("Only business DML and queries may use this MySQL adapter")
        with self._connection.cursor() as cursor:
            cursor.executemany(bind_qmarks(statement), [_bind_values(row) for row in rows])
            return QueryResult(cursor)

    def rollback(self):
        self._connection.rollback()
        self._aborted = True

    @contextmanager
    def savepoint(self, name):
        if not re.fullmatch(r"[a-zA-Z_][a-zA-Z_0-9]{0,47}", name):
            raise ValueError("Invalid MySQL savepoint name")
        if not self.in_transaction or self._aborted:
            raise RuntimeError("A savepoint requires an active MySQL transaction")
        self._savepoints += 1
        name = f"{name}_{self._savepoints}"
        with self._connection.cursor() as cursor:
            cursor.execute(f"SAVEPOINT `{name}`")
        try:
            yield
        except BaseException:
            if not self._aborted:
                with self._connection.cursor() as cursor:
                    cursor.execute(f"ROLLBACK TO SAVEPOINT `{name}`")
            raise
        finally:
            if not self._aborted:
                with self._connection.cursor() as cursor:
                    cursor.execute(f"RELEASE SAVEPOINT `{name}`")


@contextmanager
def statement_scope(connection_scope):
    with connection_scope as connection:
        yield MySQLStatements(connection)
