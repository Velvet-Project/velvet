#!/bin/sh
# A PostgreSQL container with no network, reachable only through its Unix
# socket directory, a named Docker volume. Release and demo conformance mount
# that volume into network-isolated Velvet containers (Core is Postgres
# only), so the database needs no network and the isolation proofs hold.
#
#   socket-postgres.sh start <container> <socket-volume> <database>
#       Creates the volume, starts the container, and waits until the final
#       server accepts connections. The database and its owner role are both
#       named <database>; authentication is trust, since only containers
#       given the volume can reach the socket. Data lives on tmpfs.
#   socket-postgres.sh stop <container> <socket-volume>
#       Removes the container and the volume.
#   socket-postgres.sh psql <container> <database> [psql arguments...]
#       Runs psql in the container as <database> on <database>.
#   socket-postgres.sh dump-digest <container> <database>
#       Prints the SHA-256 of a plain pg_dump of <database>, the same for the
#       same data: the dump's \restrict key is fixed instead of random.
set -eu

script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
# shellcheck source=apps/server/scripts/postgres-container.sh
. "$script_dir/postgres-container.sh"

image=${VELVET_CONFORMANCE_POSTGRES_IMAGE:-postgres:18.7-trixie@sha256:64c8b0d31e4ab6ea665e8426ea406a94bf52de3c05b3a4a8bf713704eefa9328}

cleanup_start() {
	if [ -n "$started_container" ]; then
		remove_postgres_container "$started_container" ||
			echo "could not remove socket PostgreSQL $container" >&2
	fi
	if [ -n "$created_volume" ]; then
		docker volume rm "$created_volume" >/dev/null || true
	fi
}

command=${1:-}
[ "$#" -gt 0 ] && shift
case "$command" in
start)
	[ "$#" -eq 3 ] || {
		echo "usage: socket-postgres.sh start <container> <socket-volume> <database>" >&2
		exit 2
	}
	container=$1 volume=$2 database=$3
	started_container=
	created_volume=
	trap cleanup_start EXIT
	trap 'exit 130' INT
	trap 'exit 143' TERM
	trap 'exit 129' HUP
	if ! docker volume inspect "$volume" >/dev/null 2>&1; then
		docker volume create "$volume" >/dev/null
		created_volume=$volume
	fi
	started_container=$(create_postgres_container 2147483648 "$image" --name "$container" --network=none \
		--memory "${VELVET_SOCKET_POSTGRES_MEMORY:-3g}" \
		--mount type=volume,src="$volume",dst=/var/run/postgresql \
		--env POSTGRES_USER="$database" --env POSTGRES_DB="$database" \
		--env POSTGRES_HOST_AUTH_METHOD=trust \
		"$image" -c unix_socket_permissions=0777)
	docker start "$started_container" >/dev/null
	attempt=0
	# The image's initialization server listens on the socket only, and is
	# stopped once initialization ends; the final server also listens on the
	# container's loopback, so loopback readiness means it is up.
	until docker exec "$container" pg_isready --quiet --host 127.0.0.1 --username "$database" 2>/dev/null; do
		attempt=$((attempt + 1))
		if [ "$attempt" -ge 120 ]; then
			echo "socket PostgreSQL $container did not become ready" >&2
			docker logs "$container" >&2 || true
			exit 1
		fi
		sleep 0.5
	done
	trap - EXIT INT TERM HUP
	;;
stop)
	[ "$#" -eq 2 ] || {
		echo "usage: socket-postgres.sh stop <container> <socket-volume>" >&2
		exit 2
	}
	remove_postgres_container "$1"
	docker volume rm "$2" >/dev/null 2>&1 || true
	;;
psql)
	[ "$#" -ge 2 ] || {
		echo "usage: socket-postgres.sh psql <container> <database> [psql arguments...]" >&2
		exit 2
	}
	container=$1 database=$2
	shift 2
	docker exec -i "$container" psql --no-psqlrc --quiet -v ON_ERROR_STOP=1 \
		--username "$database" --dbname "$database" "$@"
	;;
dump-digest)
	[ "$#" -eq 2 ] || {
		echo "usage: socket-postgres.sh dump-digest <container> <database>" >&2
		exit 2
	}
	# pg_dump writes a random \restrict key into every plain dump unless one
	# is given (PostgreSQL 17.6, 18.0 and later), which would make two dumps
	# of unchanged data differ. The key guards a dump being restored into
	# psql; this one is only hashed. The dump is taken first, so a failed
	# pg_dump stops here instead of hashing nothing.
	dump=$(docker exec "$1" pg_dump --username "$2" --restrict-key=velvetdigest "$2")
	[ -n "$dump" ] || {
		echo "socket PostgreSQL $1 produced an empty dump" >&2
		exit 1
	}
	printf '%s\n' "$dump" | sha256sum | cut -d' ' -f1
	;;
*)
	echo "usage: socket-postgres.sh start|stop|psql|dump-digest ..." >&2
	exit 2
	;;
esac
