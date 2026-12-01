#!/bin/sh
# Refreshes the embedded Sigstore trusted root from Sigstore's TUF repository.
# Run during release prep and commit the result.
set -eu
cd "$(dirname "$0")/.."
go run ./cmd/velvet-sigstore-root -out internal/pluginsign/trusted_root.json
