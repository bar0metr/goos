#!/bin/sh
# M8c negative controls for check-sparse-super2-mutations.sh.
#
# Produces genuine exports through the normal checker path, then runs the
# strict --verify-export mode on disposable copies broken in exactly one
# way. Every negative control must exit nonzero with the intended raw/meta/
# manifest diagnostic, not a harness error. The genuine export and original
# raw images are never modified.
#
# usage: check-sparse-super2-mutations-negative.sh [WORKDIR]
set -eu
here=$(cd "$(dirname "$0")" && pwd)
checker="$here/check-sparse-super2-mutations.sh"
work=
if [ $# -gt 1 ]; then
	echo "usage: check-sparse-super2-mutations-negative.sh [WORKDIR]" >&2
	exit 2
fi
if [ $# -eq 1 ]; then
	work=$1
	mkdir -p "$work" || { echo "check-sparse-super2-mutations-negative: cannot create $work" >&2; exit 2; }
else
	work=$(mktemp -d "${TMPDIR:-/tmp}/goos-sparse2-mutations-negative.XXXXXX")
	trap 'rm -rf "$work"' EXIT
fi
work=$(cd "$work" && pwd)
exports="$work/exports"
cases="$work/cases"
logs="$work/logs"
rm -rf "$exports" "$cases" "$logs"
mkdir -p "$exports" "$cases" "$logs"

# Genuine exports and their independent verification must pass first.
if ! "$checker" "$exports" >"$logs/genuine.log" 2>&1; then
	echo "check-sparse-super2-mutations-negative: genuine export verification failed:" >&2
	cat "$logs/genuine.log" >&2
	exit 1
fi
echo "check-sparse-super2-mutations-negative: genuine exports verified: $exports"

mutations=0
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
		echo "check-sparse-super2-mutations-negative: FAIL $case_name: checker accepted the negative control (expected nonzero exit)" >&2
		cat "$log" >&2
		exit 1
	fi
	if ! grep -q "$expected" "$log"; then
		echo "check-sparse-super2-mutations-negative: FAIL $case_name: checker failed with an unexpected diagnostic (expected /$expected/)" >&2
		cat "$log" >&2
		exit 1
	fi
	mutations=$((mutations + 1))
	echo "negative $case_name: EXPECTED nonzero exit matching /$expected/; ACTUAL exit=$rc"
	grep -m1 "$expected" "$log" | sed 's/^/  diagnostic: /'
}
replace_meta() {
	file=$1 key=$2 value=$3
	tmp="$file.tmp"
	awk -v k="$key" -v v="$value" 'BEGIN { done=0 } index($0, k "=") == 1 { print k "=" v; done=1; next } { print } END { if (!done) exit 1 }' "$file" >"$tmp"
	mv "$tmp" "$file"
}

# 1. Fixed inventory failures.
MUTATE=mutate_missing_image
mutate_missing_image() { rm -f "$1/clean-sparse-gdt.img"; }
run_negative "missing-clean-gdt-image" "inventory missing: clean-sparse-gdt.img"

MUTATE=mutate_missing_meta
mutate_missing_meta() { rm -f "$1/committed-sparse-csum.meta"; }
run_negative "missing-committed-csum-meta" "inventory missing: committed-sparse-csum.meta"

# 2. Old tree substituted for a committed cut: the target commit header is
# absent from the raw image, even though its meta still names the target.
MUTATE=mutate_old_into_committed_csum
mutate_old_into_committed_csum() {
	cp "$1/old-sparse-csum.img" "$1/committed-sparse-csum.img"
	cp "$1/old-sparse-csum.manifest.tsv" "$1/committed-sparse-csum.manifest.tsv"
}
run_negative "old-tree-committed-csum" "committed raw committed-sparse-csum: target commit block"

MUTATE=mutate_old_into_committed_gdt
mutate_old_into_committed_gdt() {
	cp "$1/old-sparse-gdt.img" "$1/committed-sparse-gdt.img"
	cp "$1/old-sparse-gdt.manifest.tsv" "$1/committed-sparse-gdt.manifest.tsv"
}
run_negative "old-tree-committed-gdt" "committed raw committed-sparse-gdt: target commit block"

# 3. Committed cut substituted for an incomplete cut: the commit is
# unexpectedly present at the declared F1+1 boundary.
MUTATE=mutate_committed_into_old_csum
mutate_committed_into_old_csum() {
	cp "$1/committed-sparse-csum.img" "$1/old-sparse-csum.img"
	cp "$1/committed-sparse-csum.manifest.tsv" "$1/old-sparse-csum.manifest.tsv"
}
run_negative "committed-in-incomplete-csum" "incomplete raw old-sparse-csum: target commit block"

MUTATE=mutate_committed_into_old_gdt
mutate_committed_into_old_gdt() {
	cp "$1/committed-sparse-gdt.img" "$1/old-sparse-gdt.img"
	cp "$1/committed-sparse-gdt.manifest.tsv" "$1/old-sparse-gdt.manifest.tsv"
}
run_negative "committed-in-incomplete-gdt" "incomplete raw old-sparse-gdt: target commit block"

# 4. Clean control substituted for a committed cut: no needs_recovery.
MUTATE=mutate_clean_into_committed_csum
mutate_clean_into_committed_csum() {
	cp "$1/clean-sparse-csum.img" "$1/committed-sparse-csum.img"
	cp "$1/clean-sparse-csum.manifest.tsv" "$1/committed-sparse-csum.manifest.tsv"
}
run_negative "clean-in-committed-csum" "committed raw committed-sparse-csum lacks needs_recovery"

# 5. Wrong profile substitution: GDT_CSUM image in the CRC32C case.
MUTATE=mutate_wrong_profile
mutate_wrong_profile() {
	cp "$1/clean-sparse-gdt.img" "$1/clean-sparse-csum.img"
	cp "$1/clean-sparse-gdt.manifest.tsv" "$1/clean-sparse-csum.manifest.tsv"
}
run_negative "wrong-profile-clean-csum" "profile mismatch: clean-sparse-csum"

# 6. Exported manifest tampering must fail the checker's literal comparison.
MUTATE=mutate_manifest
mutate_manifest() { printf 'extra\tline\n' >>"$1/clean-sparse-csum.manifest.tsv"; }
run_negative "tampered-clean-manifest" "exported manifest differs from the predeclared clean manifest for clean-sparse-csum"

# 7. Metadata tampering: declared backup slots disagree with raw slots.
MUTATE=mutate_backup_slots_meta
mutate_backup_slots_meta() { replace_meta "$1/clean-sparse-gdt.meta" backup_bgs "0,7"; }
run_negative "tampered-backup-bgs-meta" "meta backup_bgs=0,7 does not match raw sparse_super2 slots 1,7"

# 8. Old/committed target boundary tampering: committed cut claims an extra
# target home block, so the two same-profile cuts disagree.
MUTATE=mutate_target_blocks_meta
mutate_target_blocks_meta() {
	file="$1/committed-sparse-csum.meta"
	awk 'BEGIN { done=0 } index($0, "target_blocks=") == 1 { print $0 ",29999"; done=1; next } { print } END { if (!done) exit 1 }' "$file" >"$file.tmp"
	mv "$file.tmp" "$file"
}
run_negative "tampered-committed-target-blocks" "old/committed csum cuts disagree on target_blocks"

# 9. Raw primary superblock corruption must fail the raw checksum check
# before any e2fsck/backup recovery is attempted.
MUTATE=mutate_primary_checksum
mutate_primary_checksum() {
	printf '\377' | dd of="$1/clean-sparse-csum.img" bs=1 seek=$((1024 + 0x100)) count=1 conv=notrunc 2>/dev/null
}
run_negative "tampered-primary-checksum" "clean-sparse-csum: primary superblock checksum mismatch"

echo "check-sparse-super2-mutations-negative: PASS $mutations negative controls all failed nonzero for the intended diagnostic; genuine exports at $exports retained"
