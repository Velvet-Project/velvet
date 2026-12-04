#!/bin/sh
# Lints every GitHub workflow with actionlint, pinned, in a Debian container.
#
#   scripts/workflow-lint.sh
#
# actionlint is the Go module at a pinned version, verified by Go's checksum
# database, run in the digest-pinned Debian Go image (golang:<ver>-trixie, the
# server's build stage). It checks syntax, expressions and the contexts each
# key may use: a context used where GitHub does not provide it rejects the
# whole workflow before any job runs. Shell scripts in run: are not checked
# (no shellcheck). .github/actionlint.yaml names the self-hosted runner's
# label. CI runs this inside that image (VELVET_WORKFLOW_LINT_DIRECT=1);
# elsewhere it starts the image.
set -eu

version=v1.7.12
image=golang:1.27.4-trixie@sha256:0265811751813d84b20ece57dc7af6c2f9832595c5e8dc3d138f05aca9f9bf28
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)

if [ -n "${VELVET_WORKFLOW_LINT_DIRECT:-}" ]; then
	cd "$root"
	exec go run "github.com/rhysd/actionlint/cmd/actionlint@$version" -shellcheck= -pyflakes=
fi
exec docker run --rm --memory 2g \
	--mount type=bind,src="$root",dst=/src,readonly --workdir /src \
	--env GOFLAGS=-modcacherw "$image" \
	go run "github.com/rhysd/actionlint/cmd/actionlint@$version" -shellcheck= -pyflakes=
