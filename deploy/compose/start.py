#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-only
"""Initialize a Velvet Compose installation once, then start it. Python 3, Linux."""
import argparse
import base64
import fcntl
import getpass
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import stat
import sys
import tempfile
import warnings

USERNAME = "VELVET_ADMIN_USERNAME"
PASSWORD = "VELVET_ADMIN_PASSWORD"
OIDC = ("VELVET_OIDC_ISSUER", "VELVET_OIDC_CLIENT_ID", "VELVET_OIDC_CLIENT_SECRET")
REQUIRED = {
    "VELVET_POSTGRES_PASSWORD", "VELVET_BOOTSTRAP_DEVICE_TOKEN", "VELVET_DEVICE_TOKEN_SECRET",
    "VELVET_WEB_SESSION_SECRET", "VELVET_METADATA_CREDENTIAL_KEY", "VELVET_WEB_ENCRYPTION_KEY",
}
OPTIONAL = {
    "VELVET_DEVICE_CREDENTIAL_KEY", "VELVET_PROTOCOL_SERVICE_TOKEN",
    "VELVET_BACKUP_ENCRYPTION_KEY", "VELVET_USER_DATA_KEY",
}
MANAGED = "# Velvet first start. Preserve these settings and keys across upgrades."
ENV = Path(".env")


def generate(name):
    if name.endswith("_KEY"):
        return base64.b64encode(secrets.token_bytes(32)).decode("ascii")
    return secrets.token_hex(64 if name == "VELVET_WEB_SESSION_SECRET" else 32)


def ask_password():
    if not sys.stdin.isatty():
        sys.exit("Run in a terminal to choose the administrator password or set VELVET_ADMIN_PASSWORD in .env.")
    # Never fall back to an echoed read if the terminal cannot hide input.
    with warnings.catch_warnings():
        warnings.simplefilter("error", getpass.GetPassWarning)
        password = getpass.getpass("Choose an administrator password (12–1024 bytes): ")
        if not password.isprintable() or not password.strip() or not 12 <= len(password.encode()) <= 1024:
            sys.exit("Use 12–1024 printable bytes for the administrator password.")
        if password != getpass.getpass("Confirm password: "):
            sys.exit("Passwords do not match. No changes saved.")
    # Compose interprets double-quoted escapes and interpolates dollars even inside quotes.
    return json.dumps(password.replace("$", "$$"), ensure_ascii=False)


def settings(lines):
    # Only edit unambiguous single-line assignments. Never source an operator's .env.
    values, positions = {}, {}
    for i, line in enumerate(lines):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        match = re.fullmatch(r"(?:export\s+)?([A-Za-z_]\w*)\s*=\s*(.*)", line.strip())
        if not match:
            sys.exit(f"Use one NAME=value per line in .env (line {i+1}).")
        name, value = match.groups()
        if name in positions:
            sys.exit(f"Remove the duplicate {name} from .env.")
        positions[name] = i
        if value.startswith(("'", '"')):
            if len(value) < 2 or value[-1] != value[0]:
                sys.exit(f"Use a single quoted line for {name} without a trailing comment.")
            value = value[1:-1]
        else:
            value = re.split(r"\s+#", value, maxsplit=1)[0].rstrip()
        if value and (name not in REQUIRED or not value.startswith("replace-with-")):
            values[name] = value
    return values, positions


def install(lines):
    # Same filesystem, owner-only permissions, atomic replacement even on interruption.
    with tempfile.NamedTemporaryFile(dir=".", prefix=".env.", delete=False, mode="w", encoding="utf-8") as f:
        tmp = Path(f.name)
        try:
            f.write("\n".join(lines) + "\n")
            f.flush()
            os.fsync(f.fileno())
            os.replace(tmp, ENV)
        finally:
            tmp.unlink(missing_ok=True)


def prepare(generate_only):
    if ENV.is_symlink() or (ENV.exists() and not ENV.is_file()):
        sys.exit("Use a regular .env file in the Compose directory.")
    source = ENV if ENV.exists() or not generate_only else Path(".env.example")
    if not source.is_file():
        sys.exit("Missing .env. Set your paths and public URL for a new install or restore the original .env.")
    original = source.read_text(encoding="utf-8")
    lines = original.splitlines()
    values, positions = settings(lines)
    missing = (REQUIRED | OPTIONAL) - values.keys()
    managed = MANAGED in lines
    if managed and (missing or (USERNAME in values and PASSWORD not in values)):
        sys.exit("Missing first-start keys. Restore the original .env before starting.")
    oidc_only = USERNAME not in values and PASSWORD not in values and any(k in values for k in OIDC)
    if not generate_only:
        for key in sorted(REQUIRED | OPTIONAL | {USERNAME, PASSWORD, "VELVET_DATA_PATH", "VELVET_MEDIA_PATH"}):
            if key in os.environ:
                sys.exit(f"Unset {key} in your shell. First start reads this setting from .env.")
        if oidc_only and not all(k in values for k in OIDC):
            sys.exit("Complete the OIDC configuration or configure a local administrator.")
        for key in ("VELVET_DATA_PATH", "VELVET_MEDIA_PATH", "VELVET_PUBLIC_URL"):
            if key not in values:
                sys.exit(f"Set {key} in .env first.")
        data, media = (Path(values[k]) for k in ("VELVET_DATA_PATH", "VELVET_MEDIA_PATH"))
        if any(not p.is_absolute() or "$" in str(p) or "\\" in str(p) for p in (data, media)):
            sys.exit("Use literal absolute paths for data and media.")
        if not media.is_dir():
            sys.exit("VELVET_MEDIA_PATH must be an existing directory.")
        data, media = data.resolve(), media.resolve()
        if data == media or data in media.parents or media in data.parents:
            sys.exit("Keep Velvet data and media in separate directories.")
        if any(folder in Path.cwd().parents or folder == Path.cwd() for folder in (data, media)):
            sys.exit("Keep the Compose folder and its secrets outside data and media.")
        try:
            mode = data.stat().st_mode
        except FileNotFoundError:
            existing = False
        else:
            if not stat.S_ISDIR(mode):
                sys.exit("VELVET_DATA_PATH must be a directory.")
            existing = any(data.iterdir())
        if managed or existing:
            needed = REQUIRED if oidc_only else REQUIRED | {USERNAME, PASSWORD}
            if not needed.issubset(values):
                sys.exit("Existing installation is missing credentials. Restore the original .env before starting.")
            # An existing installation may intentionally leave optional features off.
            ENV.chmod(0o600)
            return

    def put(name, value):
        entry = f"{name}={value}"
        if name in positions:
            lines[positions[name]] = entry
        else:
            lines.append(entry)

    if not oidc_only:
        if USERNAME not in values:
            put(USERNAME, "admin")
        if PASSWORD not in values:
            put(PASSWORD, generate(PASSWORD) if generate_only else ask_password())
    for key in sorted(missing):
        put(key, generate(key))
    if not generate_only:
        lines.append(MANAGED)
    if (source == ENV and original != source.read_text(encoding="utf-8")) or (source != ENV and ENV.exists()):
        sys.exit(".env changed during setup. Review the file and try again.")
    install(lines)
    print("Saved private settings in .env (mode 600). Back up this file separately before upgrading.", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--generate-only", metavar="DIRECTORY", help="explicitly fill empty settings without starting Docker")
    args = parser.parse_args()
    os.chdir(Path(__file__).resolve().parent if args.generate_only is None else args.generate_only)
    directory = os.open(".", os.O_RDONLY | os.O_DIRECTORY)
    try:
        try:
            fcntl.flock(directory, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            sys.exit("Another Velvet setup is running in this directory.")
        prepare(args.generate_only is not None)
        os.fsync(directory)
        if args.generate_only is not None:
            return
        compose = ["docker", "compose", "--env-file", ".env"]
        if Path("release.env").exists():
            compose.extend(["--env-file", "release.env"])
        if Path("preflight.sh").is_file():
            subprocess.run(["sh", "./preflight.sh"], check=True)
        else:
            subprocess.run(compose + ["config", "--quiet"], check=True)
        subprocess.run(compose + ["up", "-d", "--wait"], check=True)
    finally:
        os.close(directory)


if __name__ == "__main__":
    try:
        main()
    except subprocess.CalledProcessError as err:
        sys.exit(err.returncode)
    except (EOFError, KeyboardInterrupt, getpass.GetPassWarning):
        sys.exit("Password entry cancelled. Use a private terminal.")
    except OSError as err:
        sys.exit(f"Velvet setup failed: {err}")
