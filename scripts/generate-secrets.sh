#!/bin/sh
# Create or complete the compose stack's .env: copy .env.example when there is no .env yet, then
# give every empty secret an independent random value. A value that is already set is never
# changed, so running it again is safe. The file is written with mode 600.
#
#   scripts/generate-secrets.sh [stack directory]   (default: deploy/compose beside this script)
#
# Needs openssl, or /dev/urandom with od and base64.
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
STACK_DIR=${1:-$SCRIPT_DIR/../deploy/compose}
test -d "$STACK_DIR" || { echo "No stack directory at $STACK_DIR" >&2; exit 1; }
STACK_DIR=$(CDPATH= cd -- "$STACK_DIR" && pwd)
ENV_FILE="$STACK_DIR/.env"
EXAMPLE="$STACK_DIR/.env.example"

umask 077
if [ ! -f "$ENV_FILE" ]; then
  test -f "$EXAMPLE" || { echo "No $EXAMPLE to start from" >&2; exit 1; }
  cp "$EXAMPLE" "$ENV_FILE"
  echo "Created $ENV_FILE from .env.example"
fi
chmod 600 "$ENV_FILE"

# hex N: 2N lowercase hex characters from N random bytes.
hex() {
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex "$1"
  else
    od -An -N "$1" -tx1 /dev/urandom | tr -d ' \n'
    echo
  fi
}

# key: a base64-encoded 32-byte key, the form Velvet's encryption keys take.
key() {
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -base64 32
  elif command -v base64 >/dev/null 2>&1; then
    head -c 32 /dev/urandom | base64 | tr -d '\n'
    echo
  else
    echo "Needs openssl, or base64 with /dev/urandom" >&2
    exit 1
  fi
}

# current NAME: the value NAME has in .env, empty when it is missing or blank.
current() {
  sed -n "s/^$1=//p" "$ENV_FILE" | tail -n 1
}

# fill NAME VALUE: set NAME=VALUE in .env when NAME is missing, empty or still an example
# placeholder; leave any other value alone.
fill() {
  existing=$(current "$1")
  case "$existing" in
    ''|replace-with-*) ;;
    *) return 0 ;;
  esac
  tmp="$ENV_FILE.tmp.$$"
  if grep -q "^$1=" "$ENV_FILE"; then
    awk -v name="$1" -v value="$2" 'index($0, name "=") == 1 { print name "=" value; next } { print }' "$ENV_FILE" > "$tmp"
  else
    cat "$ENV_FILE" > "$tmp"
    printf '%s=%s\n' "$1" "$2" >> "$tmp"
  fi
  chmod 600 "$tmp"
  mv "$tmp" "$ENV_FILE"
  echo "Generated $1"
}

fill VELVET_ADMIN_USERNAME admin
fill VELVET_ADMIN_PASSWORD "$(hex 32)"
fill VELVET_POSTGRES_PASSWORD "$(hex 32)"
fill VELVET_BOOTSTRAP_DEVICE_TOKEN "$(hex 32)"
fill VELVET_DEVICE_TOKEN_SECRET "$(hex 32)"
fill VELVET_PROTOCOL_SERVICE_TOKEN "$(hex 32)"
fill VELVET_WEB_SESSION_SECRET "$(hex 64)"
fill VELVET_METADATA_CREDENTIAL_KEY "$(key)"
fill VELVET_DEVICE_CREDENTIAL_KEY "$(key)"
fill VELVET_USER_DATA_KEY "$(key)"
fill VELVET_BACKUP_ENCRYPTION_KEY "$(key)"
fill VELVET_WEB_ENCRYPTION_KEY "$(key)"

echo "Secrets are in $ENV_FILE (mode 600). Back it up somewhere safe: encrypted backups and stored"
echo "provider credentials cannot be read without these keys. Next, set VELVET_MEDIA_PATH,"
echo "VELVET_DATA_PATH and VELVET_PUBLIC_URL, then run preflight.sh (with --new-install the first time). OIDC is optional for additional users."
