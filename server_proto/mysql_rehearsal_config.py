"""Explicit configuration for the standalone MySQL player store."""
from ipaddress import ip_address
import json
import os
from pathlib import Path
import re
import sys
from uuid import UUID


_DATABASE_NAME = re.compile(r"us90_rehearsal_(?:go_)?process_[a-f0-9]{8}\Z")
_LIVE_DATABASE_NAME = re.compile(r"[A-Za-z0-9_]{1,64}\Z")
_SYSTEM_DATABASES = frozenset({"mysql", "sys", "information_schema", "performance_schema"})


def loopback_address(value):
    try:
        return ip_address(value).is_loopback
    except ValueError:
        return False


def _reject_sqlite(event, args):
    if event != "sqlite3.connect":
        return
    from game.character.gm_item_catalog_sqlite import is_readonly_catalog_connection

    if not is_readonly_catalog_connection(args[0]):
        raise RuntimeError("A MySQL route attempted to open the player store as SQLite")


def build_repository(config_path, runtime_dir, *, live=False):
    """Require the configured schema and CA-verified TLS before starting listeners."""
    from game.character.character_db import CharacterRepository
    from mysql_backend import MySQLBackend
    from mysql_dbapi import statement_scope
    import pymysql

    path = Path(config_path)
    if not path.is_absolute():
        raise ValueError("Use an absolute MySQL configuration path")
    if not runtime_dir.is_absolute() or not runtime_dir.is_dir():
        raise ValueError("USDOF_RUNTIME_STATE_DIR must name an existing absolute directory")
    config = json.loads(path.read_text("utf-8"))
    if not isinstance(config, dict):
        raise ValueError("The MySQL configuration must be an object")
    schema = config["database"]
    database_pattern = _LIVE_DATABASE_NAME if live else _DATABASE_NAME
    if not isinstance(schema, str) or not database_pattern.fullmatch(schema) or schema.lower() in _SYSTEM_DATABASES:
        raise ValueError("Use a dedicated MySQL player schema")
    host = config["host"]
    port = config["port"]
    if (not isinstance(host, str) or not host.strip() or (not live and not loopback_address(host))
            or type(port) is not int or not 1 <= port <= 65535):
        raise ValueError("Use an explicit MySQL address and port")
    expected_uuid = str(UUID(config["server_uuid"])) if live else None
    ca = Path(config["tls_ca"])
    if not ca.is_absolute() or not ca.is_file():
        raise ValueError("An absolute MySQL CA certificate path is required")
    username = config["user"]
    password = os.environ.get(config["password_env"])
    if not isinstance(username, str) or not username.strip() or not password:
        raise ValueError("The MySQL process account and its password environment variable are required")

    def connect():
        conn = pymysql.connect(
            host=host, port=port, user=username, password=password, database=schema,
            charset="utf8mb4", binary_prefix=True, ssl_ca=str(ca), ssl_verify_cert=True,
            ssl_verify_identity=live,
            connect_timeout=3, read_timeout=30, write_timeout=30, autocommit=True,
            sql_mode="STRICT_ALL_TABLES,NO_AUTO_VALUE_ON_ZERO,NO_ENGINE_SUBSTITUTION",
        )
        if expected_uuid is None:
            return conn
        try:
            with conn.cursor() as cursor:
                cursor.execute("SELECT DATABASE(), @@server_uuid")
                selected, actual_uuid = cursor.fetchone()
                if selected != schema or str(actual_uuid).lower() != expected_uuid:
                    raise ValueError("MySQL schema or server UUID does not match the configured target")
            return conn
        except BaseException:
            conn.close()
            raise

    backend = MySQLBackend(connect, database=schema, idle_capacity=24)
    try:
        with backend.session() as conn:
            with conn.cursor() as cursor:
                cursor.execute("SHOW SESSION STATUS LIKE 'Ssl_cipher'")
                if not cursor.fetchone()[1]:
                    raise ValueError("MySQL did not negotiate TLS")
            with statement_scope(conn) as db:
                if db.execute("SELECT DATABASE()").fetchone()[0] != schema:
                    raise ValueError("MySQL selected a different schema")
                if db.execute("SELECT lock_id FROM us90_write_gate WHERE lock_id = 1").fetchone() is None:
                    raise ValueError("MySQL shared write gate was not provisioned")
                db.execute("SELECT account_id FROM accounts LIMIT 0")
                db.execute("SELECT character_id FROM characters LIMIT 0")
    except BaseException:
        backend.close_idle()
        raise
    sys.addaudithook(_reject_sqlite)
    return CharacterRepository(runtime_dir / "mysql-only.invalid-sqlite", mysql_backend=backend)
