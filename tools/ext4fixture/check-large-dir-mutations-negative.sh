#!/bin/sh
# Negative controls for check-large-dir-mutations-raw.py: missing inventory,
# wrong meta depth, old manifest for a committed cut, feature-bit mismatch,
# extra image, truncated image, substituted precommit phase, inconsistent
# target metadata, missing durability fence evidence, a pre-fence cut
# relabelled durable, and a lost commit block. It runs the export once and
# mutates disposable copies only.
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
	rm -rf "$dir"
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

cp -R "$work/out" "$work/truncated"
python3 - "$work/truncated/crash/crash-new-committed.img" <<'PY'
import sys
path = sys.argv[1]
data = open(path, "rb").read()
open(path, "wb").write(data[:len(data) // 2])
PY
expect_fail truncated "$work/truncated" "truncated"

cp -R "$work/out" "$work/phase"
cp "$work/phase/crash/crash-old-precommit.img" "$work/phase/crash/crash-new-committed.img"
expect_fail phase "$work/phase" "raw phase precommit"

cp -R "$work/out" "$work/metadata"
sed -i.bak 's/^target_seq=.*/target_seq=999/' "$work/metadata/crash/crash-new-committed.meta"
rm -f "$work/metadata/crash/crash-new-committed.meta.bak"
expect_fail metadata "$work/metadata" "target sequence"

cp -R "$work/out" "$work/durability"
sed -i.bak '/^second_flush_event=/d' "$work/durability/crash/crash-new-committed.meta"
rm -f "$work/durability/crash/crash-new-committed.meta.bak"
expect_fail durability "$work/durability" "missing durability evidence"

cp -R "$work/out" "$work/prefence"
python3 - "$work/prefence/crash/crash-new-committed.meta" <<'PY'
import sys
path = sys.argv[1]
lines = open(path, encoding="utf-8").read().splitlines()
values = dict(line.split("=", 1) for line in lines if "=" in line)
landed = values["commit_landed_event"]
with open(path, "w", encoding="utf-8") as out:
    for line in lines:
        if line.startswith("cut_event="):
            line = "cut_event=" + landed
        out.write(line + "\n")
PY
expect_fail prefence "$work/prefence" "pre-fence"

cp -R "$work/out" "$work/lostcommit"
python3 - "$work/lostcommit/crash/crash-new-committed.img" "$work/lostcommit/crash/crash-new-committed.meta" <<'PY'
import sys
path, meta = sys.argv[1], sys.argv[2]
values = dict(line.strip().split("=", 1) for line in open(meta, encoding="utf-8") if "=" in line)
commit = int(values["commit_block"])
data = bytearray(open(path, "rb").read())
bs = 1024 << int.from_bytes(data[1024 + 0x18:1024 + 0x1C], "little")
off = commit * bs
data[off:off + 12] = b"\0" * 12
open(path, "wb").write(data)
PY
expect_fail lostcommit "$work/lostcommit" "raw phase precommit"

echo "PASS check-large-dir-mutations-negative (11 negative controls rejected)"
