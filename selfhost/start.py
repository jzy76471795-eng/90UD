"""Start a standalone Windows game and management instance."""
from __future__ import annotations

import argparse
from contextlib import ExitStack, closing
from datetime import datetime, timedelta, timezone
import ipaddress
import json
import os
from pathlib import Path
import secrets
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time

SELFHOST = Path(__file__).resolve().parent
sys.path.insert(0, str(SELFHOST))
ROOT = SELFHOST.parent
SERVER = ROOT / "server_proto"
STATE = ROOT / "instance"
DATABASE = STATE / "game.sqlite3"
MANAGER_CONFIG = STATE / "go-manager.json"
SCHEMA = ROOT / "server-pack-win10" / "resources" / "schema_inventory_full.sql"
GM_SCHEMA = SERVER / "data" / "resources" / "selfhost-gm-schema.sql"
LOOPBACK = "127.0.0.1"
SEASON_START_ENV = "USDOF_GAME_ADVENTURE_CN_START"


def initialize_sqlite() -> None:
    STATE.mkdir(exist_ok=True)
    if not DATABASE.exists():
        with tempfile.NamedTemporaryFile(dir=STATE, suffix=".sqlite3", delete=False) as temp:
            path = Path(temp.name)
        try:
            with closing(sqlite3.connect(path)) as db, db:
                db.executescript(SCHEMA.read_text(encoding="utf-8") + GM_SCHEMA.read_text(encoding="utf-8"))
                db.execute("INSERT INTO gmkit_config(section,value) VALUES (?,?)", (
                    "maintenancePolicy", json.dumps({"enabled": False, "allowAccountIds": []}),
                ))
            sys.path.insert(0, str(SERVER))
            from login.pvf_releases import PvfReleaseRegistry

            PvfReleaseRegistry(path).initialize()
            try:
                path.rename(DATABASE)
            except FileExistsError:
                pass
        finally:
            path.unlink(missing_ok=True)
    if not MANAGER_CONFIG.exists():
        config = {
            "listen": f"{LOOPBACK}:17890",
            "token": secrets.token_hex(32),
            "data_directory": str(STATE / "gm"),
            "game_database": str(DATABASE),
            "control_endpoint_file": str(SERVER / "log" / "control_endpoint.json"),
            "direct_database": True,
        }
        try:
            with MANAGER_CONFIG.open("x", encoding="utf-8") as file:
                json.dump(config, file, indent=2, ensure_ascii=False)
        except FileExistsError:
            pass


def initialize_mysql(instance, uuid, manager_port, launcher_port):
    runtime_dir = STATE / "game"
    runtime_dir.mkdir(exist_ok=True)
    config = json.loads(MANAGER_CONFIG.read_text(encoding="utf-8")) if MANAGER_CONFIG.exists() else {
        "listen": f"{LOOPBACK}:{manager_port}", "launcher_listen": f"{LOOPBACK}:{launcher_port}",
        "launcher_public_host": LOOPBACK, "token": secrets.token_hex(32),
        "data_directory": str(STATE / "gm"), "direct_database": True,
        "tls_certificate": str(instance.ca), "tls_key": str(instance.key),
        "launcher_certificate": str(instance.ca), "launcher_key": str(instance.key),
    }
    if "game_database" in config or "mysql_rehearsal" in config:
        raise RuntimeError("This directory contains a different database configuration. Use a separate self-host directory.")
    config.update({"server_root": str(SERVER), "control_endpoint_file": str(runtime_dir / "log" / "control_endpoint.json"),
                   "mysql": instance.manager_settings(uuid)})
    from mysql_instance import write_json
    write_json(MANAGER_CONFIG, config)
    return runtime_dir


def wait_for_control(game: subprocess.Popen, port: int, instance=None) -> None:
    deadline = time.monotonic() + 300
    while time.monotonic() < deadline:
        if game.poll() is not None:
            raise RuntimeError(f"Game service exited with code {game.returncode}.")
        try:
            with socket.create_connection((LOOPBACK, port), timeout=1):
                if instance is not None:
                    from mysql_instance import SCHEMA
                    with closing(instance.connection(database=SCHEMA)) as connection, connection.cursor() as cursor:
                        cursor.execute("SELECT 1 FROM character_wallet_migrations LIMIT 1")
                        if cursor.fetchone():
                            return
                else:
                    with closing(sqlite3.connect(DATABASE.as_uri() + "?mode=ro", uri=True, timeout=1)) as db:
                        if db.execute("SELECT 1 FROM character_wallet_migrations LIMIT 1").fetchone():
                            return
        except (OSError, sqlite3.Error):
            pass
        time.sleep(0.5)
    raise RuntimeError("Game control or wallet migration did not become ready within five minutes.")


def stop(process: subprocess.Popen) -> None:
    if process.poll() is None:
        process.terminate()
        try:
            process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()


def season_start(value: str) -> str:
    try:
        moment = datetime.fromisoformat(value)
        if moment.utcoffset() is not None:
            local = moment.astimezone(timezone(timedelta(hours=8)))
            if (local.hour, local.minute, local.second, local.microsecond) == (6, 0, 0, 0):
                return local.isoformat()
    except ValueError:
        pass
    raise argparse.ArgumentTypeError("use an ISO 8601 time with an offset at 06:00 in China")


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--pvf", type=Path, default=ROOT / "Script.pvf")
    parser.add_argument("--init-only", action="store_true", help="create instance state and stop")
    parser.add_argument("--sqlite", action="store_true", help="start an existing SQLite self-host instance")
    parser.add_argument("--mysql-port", type=int, choices=range(1, 65536), default=13306, metavar="PORT")
    parser.add_argument("--manager-port", type=int, choices=range(1, 65536), default=17890, metavar="PORT")
    parser.add_argument("--launcher-port", type=int, choices=range(1, 65536), default=18443, metavar="PORT")
    parser.add_argument("--host", type=ipaddress.IPv4Address, default=ipaddress.IPv4Address(LOOPBACK))
    parser.add_argument("--advertise-host", type=ipaddress.IPv4Address, default=ipaddress.IPv4Address(LOOPBACK))
    parser.add_argument("--channel-port", type=int, choices=range(1, 65536), default=7001, metavar="PORT")
    parser.add_argument("--game-port", type=int, choices=range(1, 65536), default=10052, metavar="PORT")
    parser.add_argument("--control-port", type=int, choices=range(1, 65536), default=17600, metavar="PORT")
    parser.add_argument("--adventure-season-start", type=season_start, default=os.environ.get(SEASON_START_ENV) or None,
                        metavar="ISO_TIME", help="start the adventure season at 06:00 China time")
    args = parser.parse_args()

    if os.name != "nt":
        parser.error("This release requires Windows x64.")
    if sys.version_info[:3] != (3, 12, 10) or sys.maxsize <= 2**32:
        parser.error("Use the included CPython 3.12.10 x64.")
    if args.sqlite and (STATE / "mysql").exists():
        parser.error("Use a separate directory for the SQLite package.")
    if not args.sqlite and DATABASE.exists():
        parser.error("Existing SQLite instance. Keep using --sqlite or unpack the MySQL package into a new directory.")
    pvf = args.pvf.resolve()
    gm_exe = ROOT / "gm_manager" / "gmserver.exe"
    if not args.init_only and not pvf.is_file():
        parser.error("Supply a compatible Script.pvf with --pvf or place it beside Start-90UD.cmd.")
    if not args.init_only and not gm_exe.is_file():
        parser.error("Extract the Windows release ZIP to obtain the management executable.")
    with ExitStack() as stack:
        env = os.environ.copy()
        env.pop("USDOF_SQLITE_DB", None)
        instance = None
        if args.sqlite:
            initialize_sqlite()
            env["USDOF_SQLITE_DB"] = str(DATABASE)
            database_args = ["--db-path", str(DATABASE)]
        else:
            from mysql_instance import MySQLInstance, PASSWORD_ENV

            STATE.mkdir(exist_ok=True)
            instance = MySQLInstance(ROOT, STATE, args.mysql_port)
            uuid = stack.enter_context(instance.running())
            runtime_dir = initialize_mysql(instance, uuid, args.manager_port, args.launcher_port)
            env[PASSWORD_ENV] = instance.passwords["app"]
            env["USDOF_RUNTIME_STATE_DIR"] = str(runtime_dir)
            database_args = ["--mysql-config", str(instance.config)]
        if args.init_only:
            print(f"Instance files are ready in {STATE}")
            return
        run_services(args, pvf, gm_exe, env, database_args, instance)


def run_services(args, pvf, gm_exe, env, database_args, instance):
    env.update({
        "USDOF_SERVER_HOME": str(SERVER),
        "USDOF_REPO_ROOT": str(ROOT),
        "USDOF_PATH_BASE": str(ROOT),
        "USDOF_PVF_PATH": str(pvf),
        "USDOF_ITEM_PVF": str(pvf),
        "USDOF_LAUNCHER_TOKEN": secrets.token_hex(32),
    })
    # Match the wire settings used by the bundled Windows session launcher.
    env.setdefault("USDOF_GAME_PLAIN_WIRE", "0")
    env.setdefault("USDOF_GAME_C2S_PLAIN_WIRE", "1")
    env.setdefault("USDOF_GAME_S2C_PLAIN_WIRE", "0")
    env.setdefault("USDOF_GAME_PLAIN_WIRE_HEADER", "16")
    env.setdefault("USDOF_GAME_CHANNEL_INDEX", "10")
    env.setdefault("USDOF_CN2018_SHOP", "1")
    env.setdefault("USDOF_PVF_INDEX_CACHE_DIR", str(STATE / "pvf"))
    if args.adventure_season_start is not None:
        env[SEASON_START_ENV] = args.adventure_season_start
    if args.game_port != 10052:
        env.setdefault("USDOF_CHANNELINFO_PORT_BASE", str(args.game_port))
    command = [
        sys.executable, "-B", "-X", "utf8", str(SERVER / "start.py"),
        "--host", str(args.host), "--advertise-host", str(args.advertise_host),
        "--channel-port", str(args.channel_port), "--game-port", str(args.game_port),
        "--control-host", LOOPBACK, "--login-host", LOOPBACK,
        "--control-port", str(args.control_port),
        "--game-probes", "0x0000",
        *database_args, "--game-db-userinfo",
    ]
    game = subprocess.Popen(command, cwd=ROOT, env=env)
    try:
        wait_for_control(game, args.control_port, instance)
        manager = subprocess.Popen([str(gm_exe), "-config", str(MANAGER_CONFIG)], cwd=ROOT, env=env)
        try:
            print("Management service is starting. Press Ctrl+C to stop both services.", flush=True)
            while game.poll() is None and manager.poll() is None:
                time.sleep(0.5)
            service, code = ("Game", game.returncode) if game.returncode is not None else ("Management", manager.returncode)
            raise RuntimeError(f"{service} service exited with code {code}.")
        finally:
            stop(manager)
    finally:
        stop(game)


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        sys.exit(0)
    except (OSError, RuntimeError, sqlite3.Error) as exc:
        sys.exit(str(exc))
