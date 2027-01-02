#!/bin/sh
# Checks the stack's settings before docker compose up: secrets, paths, sign-in, the optional GPU
# overlay and, for locally built images (release.env), that the images are exactly the ones built.
# It creates nothing, except the data folders of a new installation with --new-install.
set -eu

check_tls=false
new_install=false
settings_only=false
for option in "$@"; do
  case "$option" in
    --check-postgres-tls) check_tls=true ;;
    --new-install) new_install=true ;;
    # Only for run-smoke.sh, which has data folders of its own. Not in the usage line on purpose.
    --settings-only) settings_only=true ;;
    *) echo "Usage: ./preflight.sh [--new-install] [--check-postgres-tls]" >&2; exit 1 ;;
  esac
done
test "$new_install$settings_only" != truetrue || { echo "Use either --new-install or --settings-only." >&2; exit 1; }

SCRIPT_DIR=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
BASE_COMPOSE_FILE="$SCRIPT_DIR/compose.yaml"
test -f "$SCRIPT_DIR/.env" || { echo "Missing $SCRIPT_DIR/.env: use the OpenSSL block in docs/install.md for a new install or restore your original file" >&2; exit 1; }
# release.env exists only for images built by build-local-images.sh; published images need none.
LOCAL_IMAGES=false
test -f "$SCRIPT_DIR/release.env" && LOCAL_IMAGES=true
# A subsequent Compose command gives the invoking shell precedence over .env.
shell_files=${COMPOSE_FILE-}
shell_dsn=${VELVET_DATABASE_DSN-}
shell_lan=${VELVET_WEB_LAN_ADDRESS-}
for file in "$SCRIPT_DIR/.env" "$SCRIPT_DIR/release.env"; do
  test -f "$file" || continue
  # Never execute .env as shell code. Compose loads the original file itself below.
  while IFS= read -r entry || test -n "$entry"; do
    case "$entry" in *=*) ;; *) continue;; esac
    entry=${entry#export }
    name=${entry%%=*}
    case "$name" in *[!a-zA-Z0-9_]*) continue;; VELVET_*|COMPOSE_FILE) ;; *) continue;; esac
    value=${entry#*=}
    case "$value" in
      \"*\") value=${value#\"}; value=${value%\"} ;;
      \'*\') value=${value#\'}; value=${value%\'} ;;
      *) value=${value%% #*} ;;
    esac
    # Keep validation values out of Compose's environment (especially escaped dollars).
    unset "$name"
    IFS= read -r "${name?}" <<VALUE
$value
VALUE
  done < "$file"
done

# Core checks byte lengths, including for non-ASCII administrator passwords.
LC_ALL=C
require_value() { eval "value=\${$1:-}"; test -n "$value" || { echo "$1 is required in .env (see docs/install.md)" >&2; exit 1; }; }
for name in VELVET_MEDIA_PATH VELVET_DATA_PATH VELVET_POSTGRES_PASSWORD VELVET_BOOTSTRAP_DEVICE_TOKEN VELVET_METADATA_CREDENTIAL_KEY VELVET_DEVICE_TOKEN_SECRET; do require_value "$name"; done
if { test -n "$shell_files" && test "$shell_files" != "${COMPOSE_FILE:-}"; } ||
   { test -n "$shell_dsn" && test "$shell_dsn" != "${VELVET_DATABASE_DSN:-}"; }; then
  echo "Unset conflicting COMPOSE_FILE or VELVET_DATABASE_DSN in your shell before using .env." >&2
  exit 1
fi
case ":${COMPOSE_FILE:-}:" in
  *:compose.external-postgres.yaml:*|*/compose.external-postgres.yaml:*)
    require_value VELVET_DATABASE_DSN
    database=external ;;
  *)
    test -z "${VELVET_DATABASE_DSN:-}" || {
      echo "VELVET_DATABASE_DSN requires compose.external-postgres.yaml in COMPOSE_FILE. Refusing to start bundled PostgreSQL." >&2
      exit 1
    }
    database=bundled ;;
esac
if [ "$LOCAL_IMAGES" = true ]; then
  for name in VELVET_SERVER_IMAGE VELVET_WEB_IMAGE VELVET_SERVER_REVISION VELVET_WEB_REVISION VELVET_SERVER_IMAGE_ID VELVET_WEB_IMAGE_ID VELVET_VALKEY_IMAGE VELVET_VALKEY_IMAGE_ID VELVET_INIT_IMAGE VELVET_INIT_IMAGE_ID; do require_value "$name"; done
  if [ "$database" = bundled ]; then
    require_value VELVET_POSTGRES_IMAGE
    require_value VELVET_POSTGRES_IMAGE_ID
  fi
fi
case ":${COMPOSE_FILE:-}:" in
  *compose.speaches.yaml:*)
    printf '%s\n' "${VELVET_SPEACHES_IMAGE:-}" | grep -Eq '^[^[:space:]@]+@sha256:[0-9a-f]{64}$' || {
      echo "Pin VELVET_SPEACHES_IMAGE to a reviewed image with @sha256:<64 hex digits>." >&2
      exit 1
    } ;;
esac
# Published to the network without a proxy: one address, and no device trusted as the proxy.
case ":${COMPOSE_FILE:-}:" in
  *compose.lan.yaml:*)
    case "${VELVET_WEB_LAN_ADDRESS:-}" in
      ''|0.0.0.0|*[!0-9.]*) echo "VELVET_WEB_LAN_ADDRESS must be this host's own IPv4 address on your network, not 0.0.0.0." >&2; exit 1 ;;
    esac
    test -z "$shell_lan" || test "$shell_lan" = "$VELVET_WEB_LAN_ADDRESS" || {
      echo "Unset VELVET_WEB_LAN_ADDRESS in your shell: Compose would use it instead of the one in .env." >&2
      exit 1
    }
    test -z "${VELVET_WEB_BEHIND_PROXY:-}${VELVET_WEB_TRUSTED_PROXIES:-}" || {
      echo "With compose.lan.yaml, leave VELVET_WEB_BEHIND_PROXY and VELVET_WEB_TRUSTED_PROXIES empty: devices could count as the proxy." >&2
      exit 1
    }
    echo "Note: Web is published over plain HTTP on $VELVET_WEB_LAN_ADDRESS. Passwords, sessions and video travel unencrypted." >&2 ;;
esac
# A rootless daemon maps container UID 0 to the host account. Reject rootful Docker,
# including userns-remap, before creating the data directory or invoking Compose.
case ":${COMPOSE_FILE:-}:" in
  *compose.rootless.yaml:*)
    case ":${COMPOSE_FILE:-}:" in
      *compose.gpu.yaml:*) echo "The rootless stack uses software playback. Remove compose.gpu.yaml." >&2; exit 1 ;;
    esac
    if ! docker info --format '{{range .SecurityOptions}}{{println .}}{{end}}' | grep -Eq '^name=rootless(,|$)'; then
      echo "compose.rootless.yaml requires an active rootless Docker daemon." >&2
      exit 1
    fi
    test "$(id -u)" != 0 || { echo "Run rootless preflight as the unprivileged daemon user." >&2; exit 1; }
    test ! -d "$VELVET_DATA_PATH" ||
      { test -w "$VELVET_DATA_PATH" && test -x "$VELVET_DATA_PATH" && test "$(stat -c %u "$VELVET_DATA_PATH")" = "$(id -u)"; } ||
      { echo "VELVET_DATA_PATH must belong to the rootless daemon user." >&2; exit 1; }
    test -r "$VELVET_MEDIA_PATH" && test -x "$VELVET_MEDIA_PATH" ||
      { echo "The rootless daemon user must be able to read VELVET_MEDIA_PATH." >&2; exit 1; }
    ;;
esac
# The GPU render node is checked only when compose.gpu.yaml is selected; the default stack is
# software-only and maps no device.
case ":${COMPOSE_FILE:-}:" in
  *compose.gpu.yaml*)
    VELVET_RENDER_DEVICE=${VELVET_RENDER_DEVICE:-/dev/dri/renderD128}
    VELVET_RENDER_GID=${VELVET_RENDER_GID:-}
    test -c "$VELVET_RENDER_DEVICE" || { echo "VELVET_RENDER_DEVICE must identify an existing character device (compose.gpu.yaml is selected)" >&2; exit 1; }
    case "$VELVET_RENDER_GID" in ''|*[!0-9]*) echo "VELVET_RENDER_GID must be the numeric host group ID that owns $VELVET_RENDER_DEVICE" >&2; exit 1;; esac
    export VELVET_RENDER_DEVICE VELVET_RENDER_GID
    GPU=", render device $VELVET_RENDER_DEVICE"
    ;;
  *) GPU=", no GPU overlay" ;;
esac
test -d "$VELVET_MEDIA_PATH" || { echo "VELVET_MEDIA_PATH must be an existing directory" >&2; exit 1; }
case "$VELVET_MEDIA_PATH:$VELVET_DATA_PATH" in /*:/*) ;; *) echo "Media and data paths must be absolute" >&2; exit 1;; esac
after_mounting="After mounting a disk, run this check again, then docker compose up -d --force-recreate --wait."
# The real path of a folder that may not exist yet: its nearest existing parent, resolved, and the rest.
real_path() {
  parent=$1
  rest=
  while test ! -d "$parent"; do
    if test -e "$parent"; then echo "$parent is not a folder." >&2; return 1; fi
    if test -L "$parent"; then
      echo "$parent is a link to a folder that is not there. Nothing was created." >&2
      echo "Its disk may not be mounted, or the link may be wrong. $after_mounting" >&2
      return 1
    fi
    rest="/$(basename -- "$parent")$rest"
    parent=$(dirname -- "$parent")
  done
  case "$rest/" in */../*|*/./*) echo "Write $1 without . or .. in it." >&2; return 1;; esac
  parent=$(CDPATH='' cd -- "$parent" && pwd -P)
  printf '%s\n' "${parent%/}$rest"
}
media_path=$(CDPATH='' cd -- "$VELVET_MEDIA_PATH" && pwd -P)
data_path=$(real_path "$VELVET_DATA_PATH")
case "$media_path/" in "$data_path/"*) echo "Media must not be inside Velvet data" >&2; exit 1;; esac
case "$data_path/" in "$media_path/"*) echo "Velvet data must not be inside media" >&2; exit 1;; esac
# An unmounted disk or a mistyped path looks like a new installation, and Velvet would start with an
# empty library. So only --new-install creates folders, at the very end, and Compose creates none.
# Folders decide, not files: the database folder belongs to another user.
mounted_folders="valkey web"
data_folders="valkey web generated backups exports extensions instance velvet"
if [ "$database" = bundled ]; then
  mounted_folders="postgres $mounted_folders"
  data_folders="postgres $data_folders"
fi
found=
for folder in postgres valkey web generated backups exports extensions instance velvet; do
  test ! -d "$data_path/$folder" || found="$found $folder"
done
missing=
for folder in $mounted_folders; do
  test -d "$data_path/$folder" || missing="$missing $folder"
done
# The database folder can be a disk of its own. Only a folder this user can read is known to be empty.
empty_database() {
  test "$database" = bundled && test -r "$data_path/postgres" && test -x "$data_path/postgres" || return 1
  contents=$(ls -A "$data_path/postgres" 2>/dev/null) && test -z "$contents"
}
if [ "$settings_only" = true ]; then
  echo "Note: only the settings were checked, not the data folders." >&2
elif [ "$new_install" = true ]; then
  if [ -n "$found" ]; then
    echo "This is not a new installation: $VELVET_DATA_PATH already has the Velvet folders$found. Nothing was changed." >&2
    echo "Run ./preflight.sh without --new-install." >&2
    exit 1
  fi
elif [ -z "$found" ]; then
  if [ "$check_tls" = true ]; then
    echo "Note: $VELVET_DATA_PATH has no Velvet data. Check the disk and the path, or for a new installation run ./preflight.sh --new-install before you start Velvet." >&2
  else
    echo "There is no Velvet data in $VELVET_DATA_PATH (VELVET_DATA_PATH in .env). Nothing was created." >&2
    echo "If you already use Velvet, its disk may not be mounted, or the path may be wrong. $after_mounting" >&2
    echo "Only for a new installation, run ./preflight.sh --new-install." >&2
    exit 1
  fi
elif [ -n "$missing" ]; then
  echo "$VELVET_DATA_PATH has Velvet folders, but these are missing:$missing. Nothing was created." >&2
  echo "Check that the right disk is mounted and that VELVET_DATA_PATH in .env is right. $after_mounting" >&2
  case "$missing " in
    *" postgres "*) echo "The postgres folder holds your library. Create it yourself only if you want to start with an empty database." >&2 ;;
    *) echo "If the disk and the path are right, create the missing folder yourself." >&2 ;;
  esac
  exit 1
elif empty_database; then
  echo "NOTE: PostgreSQL will start with an empty database. If your library should be there, check its disk." >&2
fi
test ${#VELVET_POSTGRES_PASSWORD} -ge 24 || { echo "VELVET_POSTGRES_PASSWORD is too short" >&2; exit 1; }
test ${#VELVET_BOOTSTRAP_DEVICE_TOKEN} -ge 32 || { echo "VELVET_BOOTSTRAP_DEVICE_TOKEN is too short" >&2; exit 1; }
test ${#VELVET_DEVICE_TOKEN_SECRET} -ge 32 || { echo "VELVET_DEVICE_TOKEN_SECRET must be at least 32 characters" >&2; exit 1; }
case "$VELVET_POSTGRES_PASSWORD$VELVET_BOOTSTRAP_DEVICE_TOKEN$VELVET_DEVICE_TOKEN_SECRET$VELVET_METADATA_CREDENTIAL_KEY" in *replace-with-*) echo "Replace example secrets using the OpenSSL block in docs/install.md" >&2; exit 1;; esac
test "$VELVET_POSTGRES_PASSWORD" != replace-with-a-long-random-secret || { echo "Replace the example PostgreSQL password" >&2; exit 1; }
test "$VELVET_BOOTSTRAP_DEVICE_TOKEN" != replace-with-an-independent-32-byte-random-token || { echo "Replace the example bootstrap token" >&2; exit 1; }
test "$VELVET_DEVICE_TOKEN_SECRET" != replace-with-an-independent-32-byte-random-secret || { echo "Replace the example device-token secret" >&2; exit 1; }
test ${#VELVET_METADATA_CREDENTIAL_KEY} -ge 43 || { echo "VELVET_METADATA_CREDENTIAL_KEY is too short" >&2; exit 1; }
test "$VELVET_METADATA_CREDENTIAL_KEY" != replace-with-a-base64-encoded-32-byte-key || { echo "Replace the example metadata credential key" >&2; exit 1; }
# Optional keys, checked only when set: a malformed one stops Velvet Server at startup.
for name in VELVET_DEVICE_CREDENTIAL_KEY VELVET_BACKUP_ENCRYPTION_KEY; do
  eval "value=\${$name:-}"
  test -z "$value" || test ${#value} -eq 44 || { echo "$name must be a base64-encoded 32-byte key (44 characters)" >&2; exit 1; }
done
protocol_token=${VELVET_PROTOCOL_SERVICE_TOKEN:-}
test -z "$protocol_token" || test ${#protocol_token} -ge 32 || { echo "VELVET_PROTOCOL_SERVICE_TOKEN must be at least 32 characters" >&2; exit 1; }
test -n "${VELVET_DEVICE_CREDENTIAL_KEY:-}" && test -n "$protocol_token" ||
  echo "Note: media player credentials and device pairing stay off until VELVET_DEVICE_CREDENTIAL_KEY and VELVET_PROTOCOL_SERVICE_TOKEN are set." >&2
# Production cannot disable sign-in, even with the retired insecure override.
test "${VELVET_DISABLE_AUTH:-false}" = false || { echo "Production requires sign-in; VELVET_DISABLE_AUTH is only for explicit developer mode." >&2; exit 1; }
require_value VELVET_PUBLIC_URL
require_value VELVET_WEB_SESSION_SECRET
require_value VELVET_WEB_ENCRYPTION_KEY
if test -z "${VELVET_USER_DATA_KEY:-}"; then
  echo "User Data sync requires VELVET_USER_DATA_KEY. Existing unencrypted plugin files stay unencrypted until it is set." >&2
elif test "$VELVET_USER_DATA_KEY" = "$VELVET_WEB_ENCRYPTION_KEY" || test "${VELVET_USER_DATA_PREVIOUS_KEY:-}" = "$VELVET_WEB_ENCRYPTION_KEY"; then
  echo "Use separate keys for User Data and Web sessions." >&2
  exit 1
elif test "$VELVET_USER_DATA_KEY" = "${VELVET_BACKUP_ENCRYPTION_KEY:-}" || test ${#VELVET_USER_DATA_KEY} -ne 44; then
  echo "Server sync will be disabled. Configure a separate 32-byte User Data key in base64." >&2
fi
test ${#VELVET_WEB_SESSION_SECRET} -ge 32 || { echo "VELVET_WEB_SESSION_SECRET must be at least 32 characters" >&2; exit 1; }
if [ -n "${VELVET_ADMIN_USERNAME:-}${VELVET_ADMIN_PASSWORD:-}" ]; then
  require_value VELVET_ADMIN_USERNAME
  require_value VELVET_ADMIN_PASSWORD
  test ${#VELVET_ADMIN_PASSWORD} -ge 12 || { echo "VELVET_ADMIN_PASSWORD must be at least 12 bytes" >&2; exit 1; }
elif [ -z "${VELVET_OIDC_ISSUER:-}" ] || [ -z "${VELVET_OIDC_CLIENT_ID:-}" ] || [ -z "${VELVET_OIDC_CLIENT_SECRET:-}" ]; then
  echo "Configure VELVET_ADMIN_USERNAME and VELVET_ADMIN_PASSWORD, or complete the OIDC settings." >&2
  exit 1
fi

if [ "$LOCAL_IMAGES" = true ]; then
  server_label=$(docker image inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' "$VELVET_SERVER_IMAGE")
  web_label=$(docker image inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' "$VELVET_WEB_IMAGE")
  test "$server_label" = "$VELVET_SERVER_REVISION" || { echo "Server image revision mismatch" >&2; exit 1; }
  test "$web_label" = "$VELVET_WEB_REVISION" || { echo "Web image revision mismatch" >&2; exit 1; }
  verify_image_id() {
    actual=$(docker image inspect --format '{{.Id}}' "$1")
    test "$actual" = "$2" || { echo "$1 image content does not match release.env" >&2; exit 1; }
  }
  verify_image_id "$VELVET_SERVER_IMAGE" "$VELVET_SERVER_IMAGE_ID"
  verify_image_id "$VELVET_WEB_IMAGE" "$VELVET_WEB_IMAGE_ID"
  verify_repo_digest() {
    digests=$(docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$1")
    case "$digests" in
      *"@$2"*) ;;
      *) echo "$1 repository digest does not match release.env" >&2; exit 1 ;;
    esac
  }
  if [ "$database" = bundled ]; then
    verify_repo_digest "$VELVET_POSTGRES_IMAGE" "$VELVET_POSTGRES_IMAGE_ID"
  fi
  verify_repo_digest "$VELVET_VALKEY_IMAGE" "$VELVET_VALKEY_IMAGE_ID"
  verify_repo_digest "$VELVET_INIT_IMAGE" "$VELVET_INIT_IMAGE_ID"
  IMAGES="exact locally built images"
else
  IMAGES="published images ${VELVET_VERSION:-v0.3.0-beta.3}"
fi

# COMPOSE_FILE entries in .env are relative to the working directory. Check the merged
# service list without printing resolved settings. Only the opt-in TLS check contacts a host.
cd "$SCRIPT_DIR"
set -- --env-file "$SCRIPT_DIR/.env"
test "$LOCAL_IMAGES" = false || set -- "$@" --env-file "$SCRIPT_DIR/release.env"
services=$(docker compose --project-directory "$SCRIPT_DIR" "$@" config --services)
if [ "$database" = external ] && printf '%s\n' "$services" | grep -qx postgres; then
  echo "The merged stack still includes postgres. Put compose.external-postgres.yaml last in COMPOSE_FILE." >&2
  exit 1
fi
if [ "$check_tls" = true ]; then
  test "$database" = external || { echo "The TLS check requires external PostgreSQL." >&2; exit 1; }
  command -v python3 >/dev/null || { echo "The optional TLS check requires Python 3." >&2; exit 1; }
  # Read the effective service settings privately. Never put a DSN in argv or send a login.
  python3 -I - "$@" <<'PY'
import json, re, signal, socket, ssl, struct, subprocess, sys
from pathlib import Path

config = subprocess.check_output(["docker", "compose", *sys.argv[1:], "config", "--format", "json"])
server = json.loads(config)["services"]["velvet-server"]
env = server["environment"]
params = {}
for field in env["VELVET_DATABASE_DSN"].split():
    key, _, value = field.partition("=")
    if (key not in {"host", "port", "user", "dbname", "sslmode", "sslrootcert", "connect_timeout"}
            or key in params or not re.fullmatch(r"[A-Za-z0-9_.:/-]+", value)):
        sys.exit("The TLS check supports the single-host key=value format in the external PostgreSQL guide.")
    params[key] = value
if params.get("sslmode", env.get("PGSSLMODE")) != "verify-full":
    sys.exit("TLS check requires sslmode=verify-full. The current settings skip full server verification.")
host = params.get("host", "")
port = params.get("port", "5432")
if not host or "/" in host or not re.fullmatch(r"[0-9]{1,5}", port) or not 1 <= int(port) <= 65535:
    sys.exit("Set a single PostgreSQL hostname or IP address and a valid port.")
ca = None
if "sslrootcert" in params:
    if params["sslrootcert"] != "/data/postgres-ca.crt":
        sys.exit("For the TLS check use sslrootcert=/data/postgres-ca.crt.")
    data = next((v["source"] for v in server["volumes"] if v["target"] == "/data" and v["type"] == "bind"), None)
    if not data:
        sys.exit("The TLS check needs a /data bind mount to read the PostgreSQL CA file.")
    ca = Path(data) / "postgres-ca.crt"
    if ca.is_symlink() or not ca.is_file():
        sys.exit("Place the public CA certificate at VELVET_DATA_PATH/postgres-ca.crt.")
try:
    context = ssl.create_default_context(cafile=ca)
    context.hostname_checks_common_name = False  # Match Go's requirement for a subject alternative name.
except (OSError, ssl.SSLError):
    sys.exit("Cannot load the PostgreSQL CA certificate. Check its format and permissions.")

def timed_out(*_):
    sys.exit("PostgreSQL TLS check timed out.")

signal.signal(signal.SIGALRM, timed_out)
signal.alarm(10)
try:
    with socket.create_connection((host, int(port)), timeout=5) as conn:
        conn.sendall(struct.pack("!II", 8, 80877103))  # PostgreSQL SSLRequest
        if conn.recv(1) != b"S":
            sys.exit("PostgreSQL declined TLS. Enable it on the database listener before switching Velvet.")
        with context.wrap_socket(conn, server_hostname=host) as tls:
            print("PostgreSQL server certificate and host verified from this machine using", tls.version())
except ssl.SSLCertVerificationError:
    sys.exit("PostgreSQL certificate verification failed. Check the CA, expiry and host name or IP.")
except OSError:
    sys.exit("PostgreSQL TLS handshake failed. Check the database address, network and TLS settings.")
PY
elif [ "$database" = external ] && printf '%s\n' "$VELVET_DATABASE_DSN" | grep -Eiq '(^|[?&[:space:]])sslmode=(disable|allow|prefer|require|verify-ca)($|[&[:space:]])'; then
  echo "Warning: external PostgreSQL lacks full server verification. Use sslmode=verify-full when the listener supports it." >&2
fi
grep -q 'read_only: true' "$BASE_COMPOSE_FILE"
grep -q 'internal: true' "$BASE_COMPOSE_FILE"
if [ "$new_install" = true ]; then
  # Every check has passed. Take back what this run made if one folder cannot be created.
  made=
  new_root=false
  # Velvet's user must be able to enter the data folder, also after sudo with a strict umask.
  # Rootless, that folder belongs to Velvet's user and keeps the rights the user chose.
  case ":${COMPOSE_FILE:-}:" in *compose.rootless.yaml:*) ;; *) umask 022 ;; esac
  undo() {
    for folder in $made; do rmdir "$data_path/$folder" || true; done
    test "$new_root" = false || rmdir "$data_path" || true
    echo "Could not create the Velvet folders in $VELVET_DATA_PATH. Check who owns it, or run this with sudo." >&2
    exit 1
  }
  if [ ! -d "$data_path" ]; then
    mkdir -p "$data_path" || undo
    new_root=true
  fi
  for folder in $data_folders; do
    mkdir "$data_path/$folder" || undo
    made="$made $folder"
  done
  echo "Created the folders for a new installation in $VELVET_DATA_PATH."
fi
echo "Preflight passed: $IMAGES, $database PostgreSQL, no default host port for Web, read-only media$GPU, and a private backend network."
