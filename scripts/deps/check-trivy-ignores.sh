#!/bin/sh
# Fails when a Trivy exception file has an entry the release vulnerability gate does not accept.
#
#   scripts/deps/check-trivy-ignores.sh <.trivyignore.yaml>...
#
# Runs cmd/velvet-trivy-exceptions, whose rules (internal/trivyexceptions) are the ones
# TestTrivyExceptionsAreNarrowAndExpire holds the tracked files to: it reads each file as YAML,
# as Trivy does, and fails on an entry that has expired (from its expired_at day, UTC), expires
# more than 60 days ahead or never, has no statement, names anything but one CVE or GHSA, or uses
# a wildcard path, and on any key, section or shape it does not understand. Trivy itself would
# apply an entry with no expiry forever and drop an expired one without a word.
#
# With VELVET_SCAN_DIRECT=1 (CI's Debian job containers, which set up Go) it runs in place;
# otherwise in the digest-pinned Debian Go image scripts/workflow-lint.sh uses, with the
# repository mounted read-only. The files must lie inside the repository. VELVET_TODAY
# (YYYY-MM-DD) checks as of another day, for tests.
set -eu

image=golang:1.27.4-trixie@sha256:0265811751813d84b20ece57dc7af6c2f9832595c5e8dc3d138f05aca9f9bf28
root=$(CDPATH='' cd -- "$(dirname -- "$0")/../.." && pwd -P)

if [ "$#" -eq 0 ]; then
	echo "usage: $0 <.trivyignore.yaml>..." >&2
	exit 2
fi

# Each file as a path relative to the repository root.
count=$#
for file do
	if [ ! -f "$file" ]; then
		echo "check-trivy-ignores: $file does not exist" >&2
		exit 2
	fi
	absolute=$(CDPATH='' cd -- "$(dirname -- "$file")" && pwd -P)/$(basename -- "$file")
	case "$absolute" in
	*[[:space:]]*)
		echo "check-trivy-ignores: $file: a path with spaces is not supported" >&2
		exit 2
		;;
	"$root"/*) set -- "$@" "${absolute#"$root"/}" ;;
	*)
		echo "check-trivy-ignores: $file is outside the repository" >&2
		exit 2
		;;
	esac
done
shift "$count"

if [ "${VELVET_SCAN_DIRECT:-}" = 1 ]; then
	cd "$root/apps/server"
	files=
	for file do files="$files ../../$file"; done
	# shellcheck disable=SC2086 # repository paths, none with spaces (checked above).
	exec go run ./cmd/velvet-trivy-exceptions $files
fi
container_files=
for file do container_files="$container_files /src/$file"; done
# shellcheck disable=SC2086
exec docker run --rm --memory 2g \
	--mount "type=bind,src=$root,dst=/src,readonly" --workdir /src/apps/server \
	--env GOFLAGS=-modcacherw --env "VELVET_TODAY=${VELVET_TODAY:-}" \
	"$image" go run ./cmd/velvet-trivy-exceptions $container_files
