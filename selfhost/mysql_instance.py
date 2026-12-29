"""Create and run a private MySQL instance for the Windows standalone package."""
from contextlib import closing, contextmanager
import json
import os
from pathlib import Path
import re
import secrets
import socket
import subprocess
import tempfile
import time

import pymysql

HOST = "127.0.0.1"
USER = "90ud_app"
SCHEMA = "90ud"
PASSWORD_ENV = "UD90_MYSQL_PASSWORD"
SQL_MODE = "STRICT_ALL_TABLES,NO_AUTO_VALUE_ON_ZERO,NO_ENGINE_SUBSTITUTION"


def write_json(path, value):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as stream:
        temp = Path(stream.name)
        stream.write(json.dumps(value, indent=2, ensure_ascii=False).encode("utf-8"))
    try:
        temp.replace(path)
    finally:
        temp.unlink(missing_ok=True)


class MySQLInstance:
    def __init__(self, root, state, port):
        self.root = root
        self.state = state
        self.port = port
        self.runtime = root / "runtime" / "mysql"
        self.database = state / "mysql"
        self.data = self.database / "data"
        self.tls = state / "tls"
        self.ca = self.tls / "loopback-cert.pem"
        self.key = self.tls / "loopback-key.pem"
        self.config = state / "mysql-game.json"
        self.secrets_file = self.database / "credentials.json"
        self.ready_file = self.database / "schema-ready.json"

    def connection(self, root=False, database=None):
        return pymysql.connect(
            host=HOST, port=self.port, user="root" if root else USER,
            password=self.passwords["root" if root else "app"], database=database,
            ssl_ca=str(self.ca), ssl_verify_cert=True, ssl_verify_identity=True,
            charset="utf8mb4", binary_prefix=True, connect_timeout=4,
            read_timeout=15, write_timeout=15, autocommit=True, sql_mode=SQL_MODE,
        )

    def prepare(self):
        executable = self.runtime / "bin" / "mysqld.exe"
        if not executable.is_file():
            raise RuntimeError("MySQL runtime missing. Use the Windows MySQL self-host ZIP.")
        self.data.mkdir(parents=True, exist_ok=True)
        self.tls.mkdir(exist_ok=True)
        if not self.ca.is_file() or not self.key.is_file():
            if (self.data / "mysql.ibd").exists():
                raise RuntimeError("Restore the existing instance TLS certificate and key before restarting.")
            subprocess.run([str(self.root / "selfhost" / "90ud-instance-tls.exe"), str(self.tls)], check=True)
        if not self.secrets_file.exists():
            if (self.data / "mysql.ibd").exists():
                raise RuntimeError("Restore this instance's MySQL credentials before restarting.")
            with self.secrets_file.open("x", encoding="utf-8") as handle:
                json.dump({"root": secrets.token_hex(32), "app": secrets.token_hex(32)}, handle)
        self.passwords = json.loads(self.secrets_file.read_text(encoding="utf-8"))
        if set(self.passwords) != {"root", "app"} or not all(
            isinstance(value, str) and re.fullmatch(r"[0-9a-f]{64}", value)
            for value in self.passwords.values()
        ):
            raise RuntimeError("MySQL instance credentials are invalid.")
        common = [str(executable), "--no-defaults", f"--basedir={self.runtime}", f"--datadir={self.data}"]
        if not (self.data / "mysql.ibd").is_file():
            if any(self.data.iterdir()):
                raise RuntimeError("MySQL data directory contains an unfinished server initialization. See mysql-initialize.log.")
            with (self.database / "mysql-initialize.log").open("wb") as log:
                subprocess.run([*common, "--initialize-insecure", "--console"], cwd=self.database,
                               stdout=log, stderr=subprocess.STDOUT, timeout=120, check=True)
        return common

    def install_schema(self):
        with closing(self.connection(root=True)) as connection, connection.cursor() as cursor:
            cursor.execute("SELECT @@server_uuid")
            server_uuid = cursor.fetchone()[0]
            if not self.ready_file.exists():
                cursor.execute(f"CREATE DATABASE IF NOT EXISTS `{SCHEMA}` CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_bin")
                cursor.execute(f"USE `{SCHEMA}`")
                statements = json.loads((self.root / "selfhost" / "mysql-schema.json").read_text(encoding="utf-8"))
                cursor.execute('SET SESSION FOREIGN_KEY_CHECKS=0')
                for statement in statements:
                    table = re.match(r"CREATE TABLE(?: IF NOT EXISTS)? `([a-z0-9_]+)`", statement)
                    trigger = re.match(r"CREATE TRIGGER `([a-z0-9_]+)`", statement)
                    if table:
                        statement = re.sub(r"^CREATE TABLE(?: IF NOT EXISTS)?", "CREATE TABLE IF NOT EXISTS", statement)
                    if trigger:
                        cursor.execute("SELECT 1 FROM information_schema.TRIGGERS WHERE TRIGGER_SCHEMA=DATABASE() "
                                       "AND TRIGGER_NAME=%s", (trigger[1],))
                        if cursor.fetchone():
                            continue
                    if statement.startswith("ALTER TABLE"):
                        for name in re.findall(r"ADD CONSTRAINT `([^`]+)`", statement):
                            cursor.execute("SELECT 1 FROM information_schema.TABLE_CONSTRAINTS WHERE CONSTRAINT_SCHEMA=DATABASE() "
                                           "AND CONSTRAINT_NAME=%s", (name,))
                            if cursor.fetchone():
                                statement = None
                                break
                    if statement:
                        cursor.execute(statement.replace("INSERT INTO", "INSERT IGNORE INTO", 1)
                                       if statement.startswith("INSERT INTO") else statement)
                cursor.execute('SET SESSION FOREIGN_KEY_CHECKS=1')
                cursor.execute(f"CREATE USER IF NOT EXISTS '{USER}'@'127.0.0.1' IDENTIFIED BY %s REQUIRE SSL",
                               (self.passwords["app"],))
                cursor.execute(f"GRANT SELECT, INSERT, UPDATE, DELETE, CREATE TEMPORARY TABLES, TRIGGER ON `{SCHEMA}`.* TO '{USER}'@'127.0.0.1'")
                with closing(self.connection(database=SCHEMA)) as app, app.cursor() as probe:
                    probe.execute("SELECT lock_id FROM us90_write_gate WHERE lock_id=1")
                    if probe.fetchone() != (1,):
                        raise RuntimeError("MySQL write gate was not initialized.")
                write_json(self.ready_file, {"server_uuid": server_uuid})
            elif json.loads(self.ready_file.read_text(encoding="utf-8"))["server_uuid"] != server_uuid:
                raise RuntimeError("MySQL data directory no longer matches the recorded server UUID.")
        write_json(self.config, {
            "host": HOST, "port": self.port, "user": USER, "database": SCHEMA,
            "password_env": PASSWORD_ENV, "tls_ca": str(self.ca), "server_uuid": server_uuid,
        })
        return server_uuid

    @contextmanager
    def running(self):
        with socket.socket() as probe:
            probe.bind((HOST, self.port))
        common = self.prepare()
        init = self.database / "first-start.sql"
        if not self.ready_file.exists():
            init.write_text("ALTER USER 'root'@'localhost' IDENTIFIED BY '" + self.passwords["root"] + "';\n", encoding="ascii")
            common.append(f"--init-file={init}")
        command = [*common, "--console", "--no-monitor", f"--bind-address={HOST}", f"--port={self.port}",
                   "--mysqlx=OFF", "--skip-log-bin", "--local-infile=OFF", "--require-secure-transport=ON",
                   "--innodb-buffer-pool-size=128M", f"--ssl-ca={self.ca}", f"--ssl-cert={self.ca}", f"--ssl-key={self.key}"]
        with (self.database / "mysql.log").open("ab") as log:
            process = subprocess.Popen(command, cwd=self.database, stdout=log, stderr=subprocess.STDOUT,
                                       stdin=subprocess.DEVNULL, creationflags=subprocess.CREATE_NO_WINDOW)
            try:
                deadline = time.monotonic() + 45
                while process.poll() is None and time.monotonic() < deadline:
                    try:
                        with closing(self.connection(root=True)):
                            break
                    except pymysql.MySQLError:
                        time.sleep(0.4)
                else:
                    raise RuntimeError("Local MySQL failed to start. See instance/mysql/mysql.log.")
                init.unlink(missing_ok=True)
                yield self.install_schema()
            finally:
                init.unlink(missing_ok=True)
                if process.poll() is None:
                    try:
                        with closing(self.connection(root=True)) as connection, connection.cursor() as cursor:
                            cursor.execute("SHUTDOWN")
                        process.wait(timeout=15)
                    except (pymysql.MySQLError, subprocess.TimeoutExpired):
                        process.terminate()
                        process.wait(timeout=10)

    def manager_settings(self, uuid):
        return {"address": f"{HOST}:{self.port}", "database": SCHEMA, "user": USER,
                "password_env": PASSWORD_ENV, "tls_mode": "required", "tls_ca_file": str(self.ca),
                "server_uuid": uuid, "dump_binary": str(self.runtime / "bin" / "mysqldump.exe")}
