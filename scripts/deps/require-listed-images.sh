#!/bin/sh
# Refuses, with exit 2, any third-party image the release and bundle paths are about to pull or
# save that is not exactly a reference in scripts/deps/third-party-images.txt, the list the release
# vulnerability gate scans (docs/ci.md). The deps tests' static check (third-party-images.mjs) reads
# the defaults in the scripts; this holds what they actually resolved to, so an operator's
# VELVET_*_IMAGE override, or an old .env with a bare tag exported into the shell, cannot pull or
# bundle an image the gate never scanned.
#
#   scripts/deps/require-listed-images.sh <label> <reference> [<label> <reference> ...]
#
# deploy/compose/build-local-images.sh, apps/server/scripts/create-offline-bundle.sh and the release
# workflow's pull steps run it before they pull or save. The label (the variable's name) is only
# for the message. Exit 0 when every reference is listed; 2 when one is not, or when the list is
# missing or malformed (scripts/deps/third-party-list.sh), and then nothing is pulled or saved.
set -eu

if [ "$#" -eq 0 ] || [ $(($# % 2)) -ne 0 ]; then
	echo "usage: $0 <label> <reference> [<label> <reference> ...]" >&2
	exit 2
fi
cd "$(dirname -- "$0")/../.."
third_party_who=require-listed-images
third_party_stopped='nothing was pulled or saved'
. scripts/deps/third-party-list.sh
third_party_read
# A listed image must also fill its own role: a listed Valkey reference in VELVET_POSTGRES_IMAGE,
# or the Web development Valkey 7 in the release Valkey variable, is refused too.
role_prefix() {
	case "$1" in
	VELVET_POSTGRES_IMAGE) echo 'postgres:' ;;
	VELVET_VALKEY_IMAGE) echo 'valkey/valkey:8-alpine@' ;;
	VELVET_INIT_IMAGE) echo 'debian:13-slim@' ;;
	*) echo '' ;;
	esac
}
while [ "$#" -gt 0 ]; do
	third_party_require "$1" "$2"
	prefix=$(role_prefix "$1")
	case "$2" in
	"$prefix"*) ;;
	*)
		echo "$third_party_who: $1 is '$2', a listed image that is not a ${prefix%%:*} image; $third_party_stopped" >&2
		exit 2
		;;
	esac
	shift 2
done
