#!/bin/sh
# Host real-file-backed 10k/100k workload harness (tools/ext4dirbench).
# usage: run-large-dir-bench.sh [OUTPUT_DIR]
# Creates fresh empty explicit-feature images, then measures 10k and 100k
# names with 15-byte names (24-byte dirents, 170 per leaf) so the 100k
# workload crosses root growth 0->1 and an intermediate node split.
set -eu
repo=$(cd "$(dirname "$0")/../.." && pwd)
cd "$repo"
stamp=$(date -u +%Y%m%dT%H%M%SZ)
out=${1:-$repo/build/evidence/ext4dirbench-large-dir-$stamp}
[ ! -e "$out" ] || { echo "run-large-dir-bench: output $out already exists" >&2; exit 1; }
mkdir -p "$out/images"
echo "bench output: $out"
tools/ext4fixture/make-large-dir-bench-volumes.sh "$out/images"
go run ./tools/ext4dirbench \
	-image "$out/images/empty-10k.img" \
	-names 10000 -name-len 15 -rounds 5 \
	-ops create,lookup,enumerate,rename,rename-cross,delete \
	-cache as-listed -out "$out/10k"
go run ./tools/ext4dirbench \
	-image "$out/images/empty-100k.img" \
	-names 100000 -name-len 15 -rounds 5 \
	-ops create,lookup,enumerate,rename,rename-cross,delete \
	-cache as-listed -out "$out/100k"
echo "PASS run-large-dir-bench (host file-backed; 10k/100k reports under $out)"
