#!/bin/sh
# Throwaway PostgreSQL for Velvet Core tests (Core is Postgres only).
#
#   test-postgres.sh run <command> [args...]
#       Runs the command with VELVET_TEST_POSTGRES_ADMIN_DSN and
#       VELVET_TEST_POSTGRES_DSN set. When VELVET_TEST_POSTGRES_ADMIN_DSN is
#       already set the command uses that server; otherwise a new
#       PostgreSQL 18 container (pinned below) is started and removed afterwards.
#   test-postgres.sh start <name>
#       Starts the container <name> and prints KEY=VALUE lines for the two
#       variables (for example into "$GITHUB_ENV").
#   test-postgres.sh stop <name>
#       Removes the container <name>.
#
# With VELVET_TEST_POSTGRES_NETWORK set, the container joins that Docker
# network instead of publishing a port, and the DSNs name it by its
# container name: CI's Debian job container reaches it as a host on the
# job's network (GitHub's job.container.network), not through 127.0.0.1.
# A GitHub service container cannot take the server settings below.
#
# The server keeps its data on tmpfs with durability off: it holds only test
# databases, each test creates its own, and nothing survives the container.
set -eu

script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
# shellcheck source=apps/server/scripts/postgres-container.sh
. "$script_dir/postgres-container.sh"

image=${VELVET_TEST_POSTGRES_IMAGE:-postgres:18.7-trixie@sha256:5bf055c7e002b432aea71501b03b09c53097f68e4456a87529efb48637fae579}
# The PostgreSQL major the image tag names (postgres:17.11-trixie names 17),
# exported as VELVET_TEST_POSTGRES_MAJOR so a run proves the server it used
# (TestTheTestServerIsTheRequestedPostgreSQLMajor). Empty for an untagged or
# non-numeric tag.
# The tag is what lies between the last ":" and any "@sha256:" digest.
name=${image%%@*}
tag=${name##*:}
[ "$tag" = "$name" ] && tag=
major=$(printf '%s' "$tag" | sed -n 's/^\([0-9][0-9]*\).*/\1/p')

started_container=
test_pid=
cleanup() {
	if [ -n "$test_pid" ]; then
		kill "$test_pid" 2>/dev/null || true
	fi
	if [ -n "$started_container" ]; then
		remove_postgres_container "$started_container" ||
			echo "could not remove test PostgreSQL $name" >&2
	fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

start_container() {
	name=$1
	# The data lives on tmpfs, which counts against the container's memory;
	# the limit is explicit because some runtimes (Apple's container, a VM
	# per container) default to 1 GiB, which the full suite outgrows.
	if [ -n "${VELVET_TEST_POSTGRES_NETWORK:-}" ]; then
		set -- --network "$VELVET_TEST_POSTGRES_NETWORK"
	else
		set -- --publish 127.0.0.1::5432
	fi
	started_container=$(create_postgres_container 4294967296 "$image" --name "$name" \
		--memory "${VELVET_TEST_POSTGRES_MEMORY:-6g}" \
		"$@" \
		--env POSTGRES_USER=velvet --env POSTGRES_PASSWORD=velvet --env POSTGRES_DB=velvet_test \
		"$image" \
		-c max_connections=600 -c shared_buffers=256MB \
		-c fsync=off -c synchronous_commit=off -c full_page_writes=off \
		-c max_locks_per_transaction=256)
	docker start "$started_container" >/dev/null
	attempt=0
	# The image's initialization server listens on its socket only; TCP
	# readiness means the final server is up.
	until docker exec "$name" pg_isready --quiet --host 127.0.0.1 --username velvet 2>/dev/null; do
		attempt=$((attempt + 1))
		if [ "$attempt" -ge 120 ]; then
			echo "test PostgreSQL $name did not become ready" >&2
			docker logs "$name" >&2 || true
			exit 1
		fi
		sleep 0.5
	done
	if [ -n "${VELVET_TEST_POSTGRES_NETWORK:-}" ]; then
		host=$name
		port=5432
	else
		host=127.0.0.1
		published=$(docker port "$name" 5432/tcp)
		port=$(printf '%s\n' "$published" | head -n 1 | sed 's/.*://')
		[ -n "$port" ] || {
			echo "test PostgreSQL $name has no published port" >&2
			exit 1
		}
	fi
	admin_dsn="postgres://velvet:velvet@$host:$port/postgres?sslmode=disable"
	shared_dsn="postgres://velvet:velvet@$host:$port/velvet_test?sslmode=disable"
}

command=${1:-}
[ "$#" -gt 0 ] && shift
case "$command" in
run)
	[ "$#" -gt 0 ] || {
		echo "usage: test-postgres.sh run <command> [args...]" >&2
		exit 2
	}
	if [ -n "${VELVET_TEST_POSTGRES_ADMIN_DSN:-}" ]; then
		exec "$@"
	fi
	name="velvet-test-postgres-$$"
	start_container "$name"
	exec 3<&0
	# Wait for the child so INT and TERM can trigger cleanup immediately.
	VELVET_TEST_POSTGRES_ADMIN_DSN=$admin_dsn VELVET_TEST_POSTGRES_DSN=$shared_dsn VELVET_TEST_POSTGRES_MAJOR=$major "$@" <&3 3<&- &
	test_pid=$!
	test_status=0
	wait "$test_pid" || test_status=$?
	test_pid=
	exit "$test_status"
	;;
start)
	[ "$#" -eq 1 ] || {
		echo "usage: test-postgres.sh start <name>" >&2
		exit 2
	}
	start_container "$1"
	printf 'VELVET_TEST_POSTGRES_ADMIN_DSN=%s\nVELVET_TEST_POSTGRES_DSN=%s\nVELVET_TEST_POSTGRES_MAJOR=%s\n' \
		"$admin_dsn" "$shared_dsn" "$major"
	started_container=
	;;
stop)
	[ "$#" -eq 1 ] || {
		echo "usage: test-postgres.sh stop <name>" >&2
		exit 2
	}
	remove_postgres_container "$1"
	;;
*)
	echo "usage: test-postgres.sh run <command> [args...] | start <name> | stop <name>" >&2
	exit 2
	;;
esac
