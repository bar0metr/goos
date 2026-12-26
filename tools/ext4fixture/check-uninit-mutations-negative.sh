#!/bin/sh
# M8b corrective R1 negative controls for check-uninit-mutations.sh.
#
# Produces genuine exports through the normal checker path, then runs the
# strict checker (--verify-export, the same inventory/profile/raw/replay/
# manifest checks as the normal path) on disposable copies that are broken in
# one specific way. Every negative control must exit nonzero with the
# intended diagnostic, not a harness error. The retained genuine export and
# the original raw images are never modified.
#
# usage: check-uninit-mutations-negative.sh [WORKDIR]
#        Without WORKDIR a temporary directory is removed on exit.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
checker="$here/check-uninit-mutations.sh"
work=
if [ $# -gt 1 ]; then
	echo "usage: check-uninit-mutations-negative.sh [WORKDIR]" >&2
	exit 2
fi
if [ $# -eq 1 ]; then
	work=$1
	mkdir -p "$work" || {
		echo "check-uninit-mutations-negative: cannot create $work" >&2
		exit 2
	}
else
	work=$(mktemp -d "${TMPDIR:-/tmp}/goos-uninit-mutations-negative.XXXXXX")
	trap 'rm -rf "$work"' EXIT
fi
# Keep all derived paths absolute so a relative WORKDIR cannot be resolved
# against the Go package directory or a different current directory.
work=$(cd "$work" && pwd)
exports="$work/exports"
cases="$work/cases"
logs="$work/logs"
rm -rf "$exports" "$cases" "$logs"
mkdir -p "$exports" "$cases" "$logs"

# Genuine exports and their independent verification must pass first; a
# negative control is meaningful only against valid positive preconditions.
if ! "$checker" "$exports" >"$logs/genuine.log" 2>&1; then
	echo "check-uninit-mutations-negative: genuine export verification failed:" >&2
	cat "$logs/genuine.log" >&2
	exit 1
fi
echo "check-uninit-mutations-negative: genuine exports verified: $exports"

mutations=0
# run_negative NAME EXPECTED_REGEX: copy the genuine exports, call the
# mutation named by $MUTATE on the disposable copy, then require the strict
# checker's --verify-export mode to exit nonzero with the intended diagnostic.
run_negative() {
	case_name=$1
	expected=$2
	dir="$cases/$case_name"
	log="$logs/$case_name.log"
	rm -rf "$dir"
	cp -R "$exports" "$dir"
	"$MUTATE" "$dir"
	rc=0
	if "$checker" --verify-export "$dir" >"$log" 2>&1; then
		rc=0
	else
		rc=$?
	fi
	if [ "$rc" -eq 0 ]; then
		echo "check-uninit-mutations-negative: FAIL $case_name: checker accepted the negative control (expected nonzero exit)" >&2
		cat "$log" >&2
		exit 1
	fi
	if ! grep -q "$expected" "$log"; then
		echo "check-uninit-mutations-negative: FAIL $case_name: checker failed with an unexpected diagnostic (expected /$expected/)" >&2
		cat "$log" >&2
		exit 1
	fi
	mutations=$((mutations + 1))
	echo "negative $case_name: EXPECTED nonzero exit matching /$expected/; ACTUAL exit=$rc"
	grep -m1 "$expected" "$log" | sed 's/^/  diagnostic: /'
}

# 1. Missing required inventory: remove one committed image, then one
# committed manifest. The fixed inventory must fail before any check loop.
MUTATE=mutate_missing_image
mutate_missing_image() { rm -f "$1/committed-uninit-wide.img"; }
run_negative "missing-required-committed-wide-image" "inventory missing: committed-uninit-wide.img"

MUTATE=mutate_missing_manifest
mutate_missing_manifest() { rm -f "$1/committed-uninit-32.manifest.tsv"; }
run_negative "missing-required-committed-32-manifest" "inventory missing: committed-uninit-32.manifest.tsv"

# 2. Old-tree substitution for a committed case: replace the image and its
# expected manifest with the corresponding incomplete (old baseline) case,
# keeping the committed filename and committed metadata (whose raw commit
# hash and header now cannot be found in the image).
MUTATE=mutate_old_tree_committed_32
mutate_old_tree_committed_32() {
	cp "$1/old-uninit-32.img" "$1/committed-uninit-32.img"
	cp "$1/old-uninit-32.manifest.tsv" "$1/committed-uninit-32.manifest.tsv"
}
run_negative "old-tree-substitution-committed-32" "committed raw committed-uninit-32: target commit block"

MUTATE=mutate_old_tree_committed_wide
mutate_old_tree_committed_wide() {
	cp "$1/old-uninit-wide.img" "$1/committed-uninit-wide.img"
	cp "$1/old-uninit-wide.manifest.tsv" "$1/committed-uninit-wide.manifest.tsv"
}
run_negative "old-tree-substitution-committed-wide" "committed raw committed-uninit-wide: target commit block"

# 3. A committed (new) image substituted into an incomplete case must fail
# the old-tree expectation: the target commit is unexpectedly present.
MUTATE=mutate_committed_into_incomplete
mutate_committed_into_incomplete() {
	cp "$1/committed-uninit-32.img" "$1/old-uninit-32.img"
	cp "$1/committed-uninit-32.manifest.tsv" "$1/old-uninit-32.manifest.tsv"
}
run_negative "committed-allocation-in-incomplete-32" "incomplete raw old-uninit-32: target commit block"

# 4. The clean control substituted into a committed case must fail on the
# dirty journal proof (its journal s_start is 0 and its post group state is
# already new) before any post-recovery manifest comparison.
MUTATE=mutate_clean_into_committed
mutate_clean_into_committed() {
	cp "$1/clean-uninit.img" "$1/committed-uninit-32.img"
	cp "$1/clean-uninit.manifest.tsv" "$1/committed-uninit-32.manifest.tsv"
}
run_negative "clean-control-in-committed-32" "committed raw committed-uninit-32 lacks needs_recovery"

# 5. Wrong-width/profile substitutions: each committed case receives the
# other width's image (and manifest) while its own metadata still declares
# its profile. Raw superblock descriptor size/64bit bits and journal features
# must reject it even if the tree happened to look plausible.
MUTATE=mutate_wrong_width_wide_into_32
mutate_wrong_width_wide_into_32() {
	cp "$1/committed-uninit-wide.img" "$1/committed-uninit-32.img"
	cp "$1/committed-uninit-wide.manifest.tsv" "$1/committed-uninit-32.manifest.tsv"
}
run_negative "wrong-width-committed-wide-in-32" "profile mismatch: committed-uninit-32"

MUTATE=mutate_wrong_width_32_into_wide
mutate_wrong_width_32_into_wide() {
	cp "$1/committed-uninit-32.img" "$1/committed-uninit-wide.img"
	cp "$1/committed-uninit-32.manifest.tsv" "$1/committed-uninit-wide.manifest.tsv"
}
run_negative "wrong-width-committed-32-in-wide" "profile mismatch: committed-uninit-wide"

# 6. Lost commit after the declared F2+1 cut: zero the target commit header
# (magic, type, sequence) in a disposable copy of the committed image while
# leaving every other byte intact. Recovery yields the old tree, and the
# committed raw journal/replay proof must fail.
zero_commit_header() {
	dir=$1
	profile=$2
	file="$dir/committed-uninit-$profile.img"
	block=$(sed -n 's/^commit_physical=//p' "$dir/committed-uninit-$profile.meta")
	case "$block" in
	'' | *[!0-9]*)
		echo "check-uninit-mutations-negative: bad commit_physical '$block' in committed-uninit-$profile.meta" >&2
		exit 1
		;;
	esac
	[ "$block" -gt 0 ] || {
		echo "check-uninit-mutations-negative: commit_physical $block is not a valid block" >&2
		exit 1
	}
	dd if=/dev/zero of="$file" bs=1 seek=$((block * 4096)) count=12 conv=notrunc 2>/dev/null
}
MUTATE=mutate_lost_commit_32
mutate_lost_commit_32() { zero_commit_header "$1" 32; }
run_negative "lost-commit-after-declared-cut-32" "committed raw committed-uninit-32: target commit block"

MUTATE=mutate_lost_commit_wide
mutate_lost_commit_wide() { zero_commit_header "$1" wide; }
run_negative "lost-commit-after-declared-cut-wide" "committed raw committed-uninit-wide: target commit block"

echo "check-uninit-mutations-negative: PASS $mutations negative controls all failed nonzero for the intended diagnostic; genuine exports at $exports retained"
