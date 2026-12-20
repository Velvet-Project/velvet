#!/bin/sh
# Explicit offline preparation for operators. For a normal install run deploy/compose/start.py.
set -eu
compose_dir=$(CDPATH= cd -- "$(dirname -- "$0")/../deploy/compose" && pwd)
exec python3 "$compose_dir/start.py" --generate-only "${1:-$compose_dir}"
