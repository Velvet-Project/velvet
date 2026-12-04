#!/bin/sh
# Prints the "Upgrade notes" section of a release's notes, for the release publish job.
#
#   upgrade-notes.sh <version>    run inside a checkout that has the release tag
#
# The notes are the annotated tag's message after its first line. A lightweight tag, or one whose
# message is only a first line, prints nothing.
set -eu

[ "$#" = 1 ] || { echo "usage: $0 <version>" >&2; exit 2; }
ref="refs/tags/$1"

git rev-parse -q --verify "$ref" >/dev/null || { echo "$0: no tag $1" >&2; exit 1; }
# A lightweight tag names a commit, whose message is not release notes.
[ "$(git for-each-ref --format='%(objecttype)' "$ref")" = tag ] || exit 0
notes=$(git for-each-ref --format='%(contents:body)' "$ref")
[ -n "$(printf '%s' "$notes" | tr -d '[:space:]')" ] || exit 0

printf '## Upgrade notes\n\n%s\n' "$notes"
