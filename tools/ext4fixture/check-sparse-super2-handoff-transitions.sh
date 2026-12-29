#!/bin/sh
# M8c handoff transitions: prove actual first-use/group transitions on the
# saved roundtrip images under build/ext4-sparse-super2-roundtrip
# (base -> linux1 -> goos1 -> linux2 -> goos2 -> dirty -> recover -> remount)
# for both profiles (d1=CRC32C, d2=GDT_CSUM, slots [1,10]).
#
# The script never modifies saved images. It verifies provenance hashes
# against stage logs/testdata, derived-copy equality, then:
#   * reads raw group descriptors on the host and checks baseline lazy groups
#     {2,3,5,6,7,8,9}, backup groups {1,10} never BLOCK_UNINIT and always
#     carrying a valid backup superblock identity, and real first-use
#     transitions: linux1 clears at least one lazy group, linux2 clears at
#     least one more, later GoOS stages never resurrect BLOCK_UNINIT;
#   * checks dirty raw cuts have needs_recovery and a live journal;
#   * runs pinned e2fsck -fn on every clean stage with Docker.
# usage: check-sparse-super2-handoff-transitions.sh [ROUNDTRIP_DIR]
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
if [ $# -gt 1 ]; then
	echo "usage: check-sparse-super2-handoff-transitions.sh [ROUNDTRIP_DIR]" >&2
	exit 2
fi
rt=${1:-$repo/build/ext4-sparse-super2-roundtrip}
[ -d "$rt" ] || { echo "check-sparse-super2-handoff-transitions: missing evidence: $rt" >&2; exit 1; }
for tool in docker python3 gzip tar shasum; do
	command -v "$tool" >/dev/null || { echo "check-sparse-super2-handoff-transitions: $tool not found" >&2; exit 1; }
done
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
STAGES="base linux1 goos1 linux2 goos2 recover remount"
for stage in $STAGES dirty; do
	for w in d1 d2; do
		[ -s "$rt/$stage/$w.img" ] || { echo "check-sparse-super2-handoff-transitions: missing evidence: $stage/$w.img" >&2; exit 1; }
	done
done
for w in d1 d2; do
	case "$w" in d1) gz=sparse2-two-diff.img.gz ;; d2) gz=sparse2-two-diff-gdt.img.gz ;; esac
	actual=$(shasum -a 256 "$rt/base/$w.img" | awk '{print $1}')
	recorded=$(gzip -dc "$repo/userspace/ext4/testdata/$gz" | shasum -a 256 | awk '{print $1}')
	[ "$actual" = "$recorded" ] || { echo "check-sparse-super2-handoff-transitions: base/$w.img sha256=$actual != gzip -dc $gz sha256=$recorded" >&2; exit 1; }
done
for stage in linux1 linux2; do
	for w in d1 d2; do
		actual=$(shasum -a 256 "$rt/$stage/$w.img" | awk '{print $1}')
		recorded=$(awk -v f="$w.img" '$1 == f && $2 == "sha256:" { print $3; exit }' "$rt/$stage/images.sha256")
		[ -n "$recorded" ] && [ "$actual" = "$recorded" ] || { echo "check-sparse-super2-handoff-transitions: $stage/$w.img does not match images.sha256" >&2; exit 1; }
	done
done
for stage in goos1 goos2 recover remount; do
	for w in d1 d2; do
		actual=$(shasum -a 256 "$rt/$stage/$w.img" | awk '{print $1}')
		recorded=$(awk -v f="$w.img" -v s="/$stage/" 'index($0, s) > 0 && ($2 == f || $2 ~ ("/" f "$")) { print $1; exit }' "$rt/sha256sums")
		[ -n "$recorded" ] && [ "$actual" = "$recorded" ] || { echo "check-sparse-super2-handoff-transitions: $stage/$w.img does not match roundtrip sha256sums" >&2; exit 1; }
	done
done
for w in d1 d2; do
	actual=$(shasum -a 256 "$rt/dirty/$w.img" | awk '{print $1}')
	recorded=$(awk -v f="$w.img" '$2 == f || $2 ~ ("/" f "$") { print $1; exit }' "$rt/dirty/raw.sha256")
	[ -n "$recorded" ] && [ "$actual" = "$recorded" ] || { echo "check-sparse-super2-handoff-transitions: dirty/$w.img does not match dirty/raw.sha256" >&2; exit 1; }
	cmp -s "$rt/dirty/$w.img" "$rt/dirty-run/$w.img" || { echo "check-sparse-super2-handoff-transitions: dirty/$w.img differs from dirty-run/$w.img" >&2; exit 1; }
	cmp -s "$rt/dirty/$w.img" "$rt/recover-in/$w.img" || { echo "check-sparse-super2-handoff-transitions: dirty/$w.img differs from recover-in/$w.img" >&2; exit 1; }
done
echo "check-sparse-super2-handoff-transitions: provenance hashes and dirty copy equality verified"

python3 - "$rt" <<'PY'
import os
import struct
import sys

rt = sys.argv[1]
stages = ["base", "linux1", "goos1", "linux2", "goos2", "dirty", "recover", "remount"]
bpg, blocks, groups = 1024, 10856, 11


def u16(b, o):
    return struct.unpack_from("<H", b, o)[0]


def u32(b, o):
    return struct.unpack_from("<I", b, o)[0]


def be32(b, o):
    return struct.unpack_from(">I", b, o)[0]


def load(stage, w):
    data = open(os.path.join(rt, stage, w + ".img"), "rb").read()
    size = blocks * 4096
    assert len(data) >= size, f"{stage}/{w}: truncated raw size {len(data)}, want at least {size}"
    # Linux stages keep the exact partition image; GoOS diskcompose returns a
    # 1 MiB aligned partition padded past the filesystem. Only trailing zero
    # padding is accepted; every transition check uses the filesystem prefix.
    tail = data[size:]
    assert not any(tail), f"{stage}/{w}: {len(tail)} nonzero trailing bytes after filesystem raw"
    raw = data[:size]
    sb = raw[1024:2048]
    desc_size = u16(sb, 0xFE) or 32
    gdt = raw[4096:8192]
    fl, free_b, free_i = [], [], []
    for g in range(groups):
        d = gdt[g * desc_size:(g + 1) * desc_size]
        flags = u16(d, 0x12)
        fb = u16(d, 0x0C) | ((u16(d, 0x2C) if desc_size >= 64 else 0) << 16)
        fi = u16(d, 0x0E) | ((u16(d, 0x2E) if desc_size >= 64 else 0) << 16)
        fl.append(flags)
        free_b.append(fb)
        free_i.append(fi)
    return dict(raw=raw, sb=sb, desc_size=desc_size, flags=fl, free_b=free_b, free_i=free_i,
                incompat=u32(sb, 0x60), state=u16(sb, 0x3A), total_free=u32(sb, 0x0C),
                slots=(u32(sb, 0x24C), u32(sb, 0x250)), blocks=u32(sb, 0x04), bpg=u32(sb, 0x20))


def lazy_groups(info):
    return sorted(g for g, fl in enumerate(info["flags"]) if fl & 2)


def check_backup(stage, w, info):
    assert info["slots"] == (1, 10), f"{stage}/{w}: slots {info['slots']}"
    assert (info["blocks"], info["bpg"]) == (blocks, bpg), f"{stage}/{w}: geometry changed"
    for g in (1, 10):
        off = g * bpg * 4096
        bsb = info["raw"][off:off + 1024]
        assert u16(bsb, 0x38) == 0xEF53, f"{stage}/{w}: backup magic missing in group {g}"
        assert u16(bsb, 0x5A) == g, f"{stage}/{w}: backup group {g} block_group_nr wrong"
        assert (u32(bsb, 0x24C), u32(bsb, 0x250)) == (1, 10), f"{stage}/{w}: backup group {g} slots changed"
        assert info["flags"][g] & 2 == 0, f"{stage}/{w}: backup group {g} became BLOCK_UNINIT"


data = {}
for stage in stages:
    for w in ("d1", "d2"):
        data[(stage, w)] = load(stage, w)
# Dirty cuts: raw needs_recovery set, live journal, not e2fsck-clean.
for w in ("d1", "d2"):
    info = data[("dirty", w)]
    assert info["incompat"] & 0x4, f"dirty/{w}: needs_recovery clear"
    # journal inode 8 first extent -> journal superblock big-endian s_start
    desc_size = info["desc_size"]
    d0 = info["raw"][4096:4096 + desc_size]
    itable = u32(d0, 8) | ((u32(d0, 0x28) if desc_size >= 64 else 0) << 32)
    ino = info["raw"][itable * 4096 + 7 * 256:itable * 4096 + 8 * 256]
    ib = ino[40:100]
    assert u16(ib, 0) == 0xF30A and u16(ib, 6) == 0
    _, _, hi, lo = struct.unpack_from("<IHHI", ib, 12)
    jsb = info["raw"][(lo | (hi << 32)) * 4096:(lo | (hi << 32)) * 4096 + 64]
    assert jsb[:4] == bytes.fromhex("c03b3998"), f"dirty/{w}: journal magic missing"
    assert be32(jsb, 0x1C) != 0, f"dirty/{w}: journal s_start zero"
print("transitions table (stage width: group flags):")
for stage in stages:
    for w in ("d1", "d2"):
        info = data[(stage, w)]
        label = "dirty" if stage == "dirty" else "clean"
        print("  %-8s %s %-5s flags=%s lazy=%s free_blocks_total=%d" % (
            stage, w, label, ",".join(map(str, info["flags"])), lazy_groups(info) or "-", info["total_free"]))
clean = [s for s in stages if s != "dirty"]
for w in ("d1", "d2"):
    base = data[("base", w)]
    for stage in clean:
        check_backup(stage, w, data[(stage, w)])
    assert lazy_groups(base) == [2, 3, 5, 6, 7, 8, 9], f"{w}: baseline lazy groups {lazy_groups(base)}"
    sets = {s: set(lazy_groups(data[(s, w)])) for s in clean}
    # Real lazy first-use: linux1 clears >=1 baseline lazy group, linux2 clears >=1 more.
    assert sets["linux1"] < sets["base"], f"{w}: linux1 did not clear a lazy group ({sets['base']} -> {sets['linux1']})"
    assert sets["linux2"] < sets["linux1"], f"{w}: linux2 did not clear another lazy group ({sets['linux1']} -> {sets['linux2']})"
    cleared_linux1 = sorted(sets["base"] - sets["linux1"])
    cleared_linux2 = sorted(sets["linux1"] - sets["linux2"])
    assert cleared_linux1, f"{w}: no lazy group first-used by linux1"
    # GoOS stages never resurrect BLOCK_UNINIT and never clear a group in the
    # wrong direction; recover/remount equal clean state.
    for prev, cur in (("linux1", "goos1"), ("goos1", "linux2"), ("linux2", "goos2"), ("goos2", "recover"), ("recover", "remount")):
        assert sets[cur] <= sets[prev], f"{w}: BLOCK_UNINIT resurrected between {prev} and {cur}: {sets[prev]} -> {sets[cur]}"
    assert sets["remount"] == sets["recover"], f"{w}: clean remount changed lazy groups {sets['recover']} -> {sets['remount']}"
    # Total free blocks decrease on the two Linux fill stages and never grow.
    totals = [data[(s, w)]["total_free"] for s in clean]
    for i in range(1, len(clean)):
        assert totals[i] <= totals[i - 1], f"{w}: free blocks grew from {clean[i-1]} to {clean[i]}: {totals[i-1]} -> {totals[i]}"
    assert data[("linux1", w)]["total_free"] < data[("base", w)]["total_free"], f"{w}: linux1 did not allocate blocks"
    assert data[("linux2", w)]["total_free"] < data[("linux1", w)]["total_free"], f"{w}: linux2 did not allocate more blocks"
    # Some group that lost BLOCK_UNINIT must have actually lost free blocks.
    prev, cur = data[("base", w)], data[("linux1", w)]
    assert any(cur["free_b"][g] < prev["free_b"][g] for g in cleared_linux1), f"{w}: cleared lazy groups lost no blocks"
    prev, cur = data[("linux1", w)], data[("linux2", w)]
    assert any(cur["free_b"][g] < prev["free_b"][g] for g in cleared_linux2), f"{w}: second cleared lazy groups lost no blocks"
    # Backup groups keep non-lazy flags and identity through all stages.
    for stage in clean:
        assert data[(stage, w)]["flags"][1] & 2 == 0 and data[(stage, w)]["flags"][10] & 2 == 0
        assert data[(stage, w)]["incompat"] & 0x4 == 0, f"{stage}/{w}: needs_recovery remains on clean stage"
        assert data[(stage, w)]["state"] & 0x1, f"{stage}/{w}: valid state clear"
    print("transitions-ok %s: baseline lazy %s; linux1 first-used %s; linux2 first-used %s; backup groups 1,10 intact; free blocks %s" % (
        w, sorted(sets["base"]), cleared_linux1, cleared_linux2, " -> ".join(map(str, totals))))
print("transitions-ok: raw group first-use transitions, backup identity and clean/dirty state verified for both profiles")
PY

# Independent pinned e2fsck -fn on every clean stage; dirty raw is deliberately
# not -fn clean (journal is live) and was checked above.
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-sparse2-transitions.XXXXXX")
trap 'rm -rf "$work"' EXIT
for stage in $STAGES; do
	mkdir -p "$work/$stage"
	cp "$rt/$stage/d1.img" "$work/$stage/d1.img"
	cp "$rt/$stage/d2.img" "$work/$stage/d2.img"
done
# shellcheck disable=SC2016
inner='
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs" >&2; exit 1; }
fail() { echo "check-sparse-super2-handoff-transitions: $*" >&2; exit 1; }
clean() {
	if ! e2fsck -fn "$1" >"$1.fsck" 2>&1 ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$1.fsck"; then
		echo "e2fsck -fn reported problems in $1:" >&2; cat "$1.fsck" >&2; fail "$1"
	fi
}
mkdir -p /w && cd /w && gzip -dc | tar xf -
for stage in "$@"; do
	for w in d1 d2; do
		clean "$stage/$w.img"
		echo "e2fsck-fn-clean $stage/$w.img"
	done
done
'
# shellcheck disable=SC2086
if ! tar -C "$work" -cf - . | gzip -c | docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
	sh -c "$inner" sh $STAGES >"$work/out.log" 2>&1; then
	cat "$work/out.log" >&2
	exit 1
fi
cat "$work/out.log"
echo "check-sparse-super2-handoff-transitions: PASS provenance, real lazy first-use transitions on both profiles, backup identity, dirty raw state and pinned e2fsck -fn on all clean stages"
