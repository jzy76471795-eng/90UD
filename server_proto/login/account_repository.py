from __future__ import annotations

import sqlite3
from contextlib import closing
from dataclasses import dataclass
from datetime import datetime
from pathlib import Path
from typing import TYPE_CHECKING

from data import DB_PATH
from database_backend import open_player_database

if TYPE_CHECKING:
    from mysql_backend import MySQLBackend


@dataclass(frozen=True)
class LoginAccount:
    account_id: int
    m_id: str
    password_hash: str


class AccountExistsError(RuntimeError):
    pass


class AccountLoginRepository:
    def __init__(
        self,
        db_path: str | Path | None = None,
        *,
        mysql_read_backend: MySQLBackend | None = None,
        mysql_backend: MySQLBackend | None = None,
    ) -> None:
        if mysql_read_backend is not None and mysql_backend is not None:
            raise ValueError("Choose either the read-only or read-write MySQL backend")
        self.db_path = Path(db_path or DB_PATH).resolve()
        self._mysql_read_backend = mysql_read_backend if mysql_read_backend is not None else mysql_backend
        self._mysql_write_backend = mysql_backend

    def _open(self) -> sqlite3.Connection:
        conn = open_player_database(str(self.db_path), timeout=30.0)
        conn.row_factory = sqlite3.Row
        conn.execute("PRAGMA foreign_keys = ON")
        return conn

    @staticmethod
    def normalize_account(value: str) -> str:
        account = str(value or "").strip()
        if not 1 <= len(account) <= 64:
            raise ValueError("account length must be 1..64 characters")
        if any(char in account for char in ("\x00", "\r", "\n", "?")):
            raise ValueError("account contains an invalid character")
        return account

    def create_account(self, m_id: str, password_hash: str) -> LoginAccount:
        account = self.normalize_account(m_id)
        encoded = str(password_hash or "").strip()
        if not encoded:
            raise ValueError("password hash is required")
        if self._mysql_read_backend is not None:
            return self._create_mysql_account(account, encoded)
        conn = self._open()
        try:
            conn.execute("BEGIN IMMEDIATE")
            result = conn.execute(
                "INSERT INTO accounts (m_id, password_hash) VALUES (?, ?)",
                (account, encoded),
            )
            account_id = int(result.lastrowid)
            conn.commit()
        except sqlite3.IntegrityError as exc:
            conn.rollback()
            if str(exc) == "UNIQUE constraint failed: accounts.m_id":
                raise AccountExistsError("account already exists") from exc
            raise
        except Exception:
            conn.rollback()
            raise
        finally:
            conn.close()
        return LoginAccount(account_id, account, encoded)

    def _mysql_write_transaction(self):
        if self._mysql_write_backend is None:
            raise RuntimeError("Account writes are unavailable in MySQL read mode")
        from mysql_backend import TransactionMode
        from mysql_dbapi import statement_scope

        return statement_scope(self._mysql_write_backend.transaction(TransactionMode.IMMEDIATE))

    def _create_mysql_account(self, account: str, encoded: str) -> LoginAccount:
        with self._mysql_write_transaction() as conn:
            from pymysql.err import IntegrityError

            try:
                result = conn.execute(
                    "INSERT INTO accounts (m_id, password_hash) VALUES (?, ?)",
                    (account, encoded),
                )
                account_id = int(result.lastrowid)
            except IntegrityError as exc:
                if exc.args[:1] == (1062,) and conn.execute(
                    "SELECT 1 FROM accounts WHERE m_id = ? FOR UPDATE", (account,)
                ).fetchone() is not None:
                    raise AccountExistsError("account already exists") from None
                raise
        return LoginAccount(account_id, account, encoded)

    def find_by_m_id(self, m_id: str) -> LoginAccount | None:
        account = self.normalize_account(m_id)
        if self._mysql_read_backend is None:
            connection_scope = closing(self._open())
        else:
            from mysql_dbapi import statement_scope

            connection_scope = statement_scope(self._mysql_read_backend.session())
        with connection_scope as conn:
            row = conn.execute(
                "SELECT account_id, m_id, password_hash FROM accounts WHERE m_id = ?",
                (account,),
            ).fetchone()
        if row is None:
            return None
        return LoginAccount(
            account_id=int(row["account_id"]),
            m_id=str(row["m_id"]),
            password_hash=str(row["password_hash"] or ""),
        )

    def set_password_hash(self, account_id: int, password_hash: str) -> None:
        encoded = str(password_hash or "").strip()
        if not encoded:
            raise ValueError("password hash is required")
        self._update_account(
            "UPDATE accounts SET password_hash = ? WHERE account_id = ?",
            (encoded,),
            account_id,
        )

    def _update_account(self, statement: str, values: tuple[str, ...], account_id: int) -> None:
        if self._mysql_read_backend is not None:
            with self._mysql_write_transaction() as conn:
                target = int(account_id)
                updated = int(conn.execute(statement, (*values, target)).rowcount or 0)
                if updated == 1:
                    return
                if updated != 0 or conn.execute(
                    "SELECT 1 FROM accounts WHERE account_id = ? FOR UPDATE", (target,)
                ).fetchone() is None:
                    raise LookupError("account does not exist")
            return
        conn = self._open()
        try:
            result = conn.execute(statement, (*values, int(account_id)))
            if int(result.rowcount or 0) != 1:
                raise LookupError("account does not exist")
            conn.commit()
        finally:
            conn.close()

    def record_successful_login(self, account_id: int, remote_ip: str) -> None:
        timestamp = datetime.now().isoformat(timespec="seconds")
        self._update_account(
            "UPDATE accounts SET last_login_ip = ?, last_login_at = ? WHERE account_id = ?",
            (str(remote_ip), timestamp),
            account_id,
        )
