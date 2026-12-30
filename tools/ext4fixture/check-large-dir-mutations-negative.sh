#!/bin/sh
# Negative controls for check-large-dir-mutations-raw.py: the independent
# checker must reject a missing inventory case, a wrong meta depth, an old
# manifest substituted for a committed cut, a raw feature-bit mismatch and
# an extra image. It runs the export once and mutates disposable copies.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
for tool in go python3; do
	command -v "$tool" >/dev/null || { echo "check-large-dir-negative: missing $tool" >&2; exit 1; }
done
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-large-dir-negative.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/out"
(cd "$repo" && GOOS_EXT4_LARGE_DIR_EXPORT="$work/out" go test -count=1 -run '^TestQALargeDirExportImages$' ./userspace/ext4)
python3 "$here/check-large-dir-mutations-raw.py" "$work/out" >/dev/null

expect_fail() {
	label=$1
	dir=$2
	pattern=$3
	if python3 "$here/check-large-dir-mutations-raw.py" "$dir" >"$work/$label.log" 2>&1; then
		echo "negative control $label: checker accepted the mutated export" >&2
		exit 1
	fi
	grep -q "$pattern" "$work/$label.log" || {
		echo "negative control $label: wrong failure reason; expected $pattern" >&2
		cat "$work/$label.log" >&2
		exit 1
	}
	echo "negative $label: rejected as expected"
}

cp -R "$work/out" "$work/missing"
rm "$work/missing/clean/clean-leaf-d0.img"
expect_fail missing "$work/missing" "inventory"

cp -R "$work/out" "$work/depth"
sed -i.bak 's/^depth=0$/depth=1/' "$work/depth/clean/clean-leaf-d0.meta"
rm -f "$work/depth/clean/clean-leaf-d0.meta.bak"
expect_fail depth "$work/depth" "depth"

cp -R "$work/out" "$work/manifest"
cp "$work/manifest/crash/crash-old-precommit.manifest.tsv" "$work/manifest/crash/crash-new-checkpoint.manifest.tsv"
expect_fail manifest "$work/manifest" "manifest lacks new name"

cp -R "$work/out" "$work/feature"
python3 - "$work/feature/clean/clean-root-large-d2.img" <<'PY'
import struct, sys
path = sys.argv[1]
data = bytearray(open(path, "rb").read())
sb = 1024
incompat = struct.unpack_from("<I", data, sb + 0x60)[0]
struct.pack_into("<I", data, sb + 0x60, incompat & ~0x4000)
open(path, "wb").write(data)
PY
expect_fail feature "$work/feature" "large_dir"

cp -R "$work/out" "$work/extra"
cp "$work/extra/clean/clean-leaf-d0.img" "$work/extra/clean/extra-case.img"
expect_fail extra "$work/extra" "inventory"

echo "PASS check-large-dir-mutations-negative (5 negative controls rejected)"
