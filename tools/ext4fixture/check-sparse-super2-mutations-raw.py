#!/usr/bin/env python3
"""Independent raw/metadata/manifest checker for GOOS_EXT4_SPARSE_EXPORT.

Checks the fixed M8c export inventory (six clean/deterministic crash-cut
images, each with .manifest.tsv and .meta) from raw bytes and the exported
metadata. Pinned e2fsck/debugfs replay and tree checks are performed by
check-sparse-super2-mutations.sh afterwards.

usage: check-sparse-super2-mutations-raw.py EXPORT_DIR TESTDATA_DIR
"""
import gzip
import hashlib
import os
import re
import struct
import sys

CASES = {
    "clean-sparse-csum": ("clean", "csum"),
    "clean-sparse-gdt": ("clean", "gdt"),
    "old-sparse-csum": ("incomplete", "csum"),
    "old-sparse-gdt": ("incomplete", "gdt"),
    "committed-sparse-csum": ("committed", "csum"),
    "committed-sparse-gdt": ("committed", "gdt"),
}
BASE_MANIFEST = (
    "dir\t./dir\n"
    "file\t./dir/child.txt\t14\t9e190a76bf88563e1e97198580fd6e04ff56a150fa797e72f920a5a1b6e35b39\n"
    "file\t./keep.txt\t17\t9c5397f546285679818416432350dc79f23d98ac77324b96443c4751b6392903\n"
)
CLEAN_MANIFEST = BASE_MANIFEST + (
    "dir\t./qa-sparse-clean\n"
    "file\t./qa-sparse-clean/payload\t28\ta0022c9387261c63a791bed0ea070b7d40415e4e51b3a213add40150e1127340\n"
)
CRASH_MANIFEST = BASE_MANIFEST + (
    "dir\t./qa-sparse-crash\n"
    "file\t./qa-sparse-crash/payload\t28\tfbf9322a4760c31521774b7ee46099a695e9be73cdb69d2fdbbfc269b8654178\n"
)
CLEAN_PAYLOAD = ("/qa-sparse-clean/payload", 28, "a0022c9387261c63a791bed0ea070b7d40415e4e51b3a213add40150e1127340")
CRASH_PAYLOAD = ("/qa-sparse-crash/payload", 28, "fbf9322a4760c31521774b7ee46099a695e9be73cdb69d2fdbbfc269b8654178")
ALL_KEYS = {"case", "kind", "profile", "descriptor_size", "backup_bgs", "sb_post_free_blocks", "sb_post_free_inodes"}
CLEAN_KEYS = {"journal_super_block", "payload_path", "payload_size", "payload_sha256"}
DIRTY_KEYS = {
    "target_seq", "target_blocks", "descriptor_physical", "descriptor_sha256",
    "commit_physical", "commit_sha256", "journal_super_block", "journal_start",
    "window_start", "window_end", "first_flush_index", "commit_index",
    "second_flush_index", "first_home_index", "cut_index", "sb_pre_free_blocks",
    "sb_pre_free_inodes", "payload_path", "payload_size", "payload_sha256",
}


class Fail(Exception):
    pass


def require(cond, msg):
    if not cond:
        raise Fail(msg)


def u16(b, o):
    return struct.unpack_from("<H", b, o)[0]


def u32(b, o):
    return struct.unpack_from("<I", b, o)[0]


def be32(b, o):
    return struct.unpack_from(">I", b, o)[0]


def crc32c(crc, data):
    for x in data:
        crc ^= x
        for _ in range(8):
            crc = (crc >> 1) ^ (0x82F63B78 if crc & 1 else 0)
    return crc & 0xFFFFFFFF


def crc16(crc, data):
    for x in data:
        crc ^= x
        for _ in range(8):
            crc = (crc >> 1) ^ (0xA001 if crc & 1 else 0)
    return crc & 0xFFFF


def sha_bytes(data):
    return hashlib.sha256(data).hexdigest()


def parse_meta(path, name):
    seen = {}
    with open(path, encoding="utf-8") as f:
        for lineno, line in enumerate(f, 1):
            line = line.rstrip("\n")
            if not line:
                continue
            key, sep, value = line.partition("=")
            require(sep == "=", f"{name}: meta line {lineno} is not key=value")
            require(key not in seen, f"{name}: meta key {key} appears more than once")
            seen[key] = value
    return seen


def need_int(meta, key, name):
    val = meta.get(key)
    require(val is not None and re.fullmatch(r"[0-9]+", val), f"{name}: meta {key} is not a non-negative integer: {val!r}")
    return int(val)


def need_hex64(meta, key, name):
    val = meta.get(key, "")
    require(re.fullmatch(r"[0-9a-f]{64}", val), f"{name}: meta {key} is not a 64-hex sha256: {val!r}")
    return val


def check_profile(name, kind, profile, raw, meta):
    sb = raw[1024:2048]
    require(u16(sb, 0x38) == 0xEF53, f"profile mismatch: {name}: primary superblock magic")
    log_block_size = u32(sb, 0x18)
    require((1024 << log_block_size) == 4096,
            f"profile mismatch: {name}: s_log_block_size={log_block_size} does not describe 4 KiB blocks")
    blocks = u32(sb, 0x04)
    bpg = u32(sb, 0x20)
    groups = (blocks + bpg - 1) // bpg
    inodes = u32(sb, 0x00)
    ipg = u32(sb, 0x28)
    desc_size = u16(sb, 0xFE) or 32
    compat, incompat, ro = u32(sb, 0x5C), u32(sb, 0x60), u32(sb, 0x64)
    want_desc = 64 if profile == "csum" else 32
    require(desc_size == want_desc, f"profile mismatch: {name}: descriptor size {desc_size}, want {want_desc}")
    require(meta["descriptor_size"] == str(want_desc), f"{name}: meta descriptor_size={meta['descriptor_size']}, want {want_desc}")
    require((blocks, bpg, groups, inodes, ipg) == (30000, 4096, 8, 8192, 1024),
            f"profile mismatch: {name}: geometry blocks={blocks} bpg={bpg} groups={groups} inodes={inodes} ipg={ipg}")
    require(compat & 0x200 != 0, f"profile mismatch: {name}: sparse_super2 compat bit missing")
    require(ro & 0x1 == 0, f"profile mismatch: {name}: sparse_super classic unexpectedly set")
    if profile == "csum":
        require(ro & 0x400 != 0 and ro & 0x10 == 0, f"profile mismatch: {name}: metadata_csum bits ro={ro:#x}")
        require(incompat & 0x80 != 0, f"profile mismatch: {name}: 64bit missing on csum profile")
    else:
        require(ro & 0x10 != 0 and ro & 0x400 == 0, f"profile mismatch: {name}: GDT_CSUM bits ro={ro:#x}")
        require(incompat & 0x80 == 0, f"profile mismatch: {name}: 64bit unexpectedly set on gdt profile")
    require((u32(sb, 0x24C), u32(sb, 0x250)) == (1, 7),
            f"{name}: raw sparse_super2 slots ({u32(sb, 0x24C)},{u32(sb, 0x250)}) differ from [1,7]")
    want_b = meta.get("backup_bgs")
    require(want_b is not None, f"{name}: meta backup_bgs missing")
    require(want_b.replace(" ", "") == "1,7", f"{name}: meta backup_bgs={want_b} does not match raw sparse_super2 slots 1,7")
    if profile == "csum":
        require(crc32c(0xFFFFFFFF, sb[:0x3FC]) == u32(sb, 0x3FC),
                f"{name}: primary superblock checksum mismatch")
    # Primary descriptor checksums must stay valid after GoOS mutations.
    gdt = raw[4096:8192]
    seed = crc32c(0xFFFFFFFF, sb[0x68:0x78])
    for g in range(8):
        d = bytearray(gdt[g * desc_size:(g + 1) * desc_size])
        stored = u16(d, 0x1E)
        if profile == "csum":
            d[0x1E:0x20] = b"\0\0"
            calc = crc32c(seed, struct.pack("<I", g) + bytes(d)) & 0xFFFF
        else:
            c = crc16(0xFFFF, sb[0x68:0x78])
            c = crc16(c, struct.pack("<I", g))
            c = crc16(c, bytes(d[:0x1E]))
            calc = crc16(c, bytes(d[0x20:]))
        require(stored == calc, f"{name}: primary group descriptor {g} checksum {stored:#x}, want {calc:#x}")
    # Real backups at groups 1 and 7: identity, slots, checksums and old GDT
    # copy checksums. GoOS must not rewrite these copies.
    for g in (1, 7):
        off = g * bpg * 4096
        bsb = raw[off:off + 1024]
        require(u16(bsb, 0x38) == 0xEF53, f"{name}: backup superblock missing in group {g}")
        require(u16(bsb, 0x5A) == g, f"{name}: backup group {g} block_group_nr wrong")
        require((u32(bsb, 0x24C), u32(bsb, 0x250)) == (1, 7), f"{name}: backup group {g} slots wrong")
        # Compat and RO_COMPAT feature bits are exact. A creation-time backup
        # copy does not carry the primary's transient needs_recovery (0x4)
        # bit; it is valid for a clean primary to match exactly, and for a
        # dirty primary to match either the primary or the primary without
        # needs_recovery. Other incompat bits must match exactly.
        require(u32(bsb, 0x5C) == compat and u32(bsb, 0x64) == ro,
                f"{name}: backup group {g} compat/ro feature bits differ")
        bincompat = u32(bsb, 0x60)
        allowed_incompat = {incompat} if kind == "clean" else {incompat, incompat & ~0x4}
        require(bincompat in allowed_incompat,
                f"{name}: backup group {g} incompat bits {bincompat:#x} differ from primary {incompat:#x}")
        if profile == "csum":
            require(crc32c(0xFFFFFFFF, bsb[:0x3FC]) == u32(bsb, 0x3FC),
                    f"{name}: backup group {g} superblock checksum mismatch")
        bgdt = raw[(g * bpg + 1) * 4096:(g * bpg + 2) * 4096]
        for h in range(8):
            d = bytearray(bgdt[h * desc_size:(h + 1) * desc_size])
            stored = u16(d, 0x1E)
            if profile == "csum":
                d[0x1E:0x20] = b"\0\0"
                calc = crc32c(seed, struct.pack("<I", h) + bytes(d)) & 0xFFFF
            else:
                c = crc16(0xFFFF, sb[0x68:0x78])
                c = crc16(c, struct.pack("<I", h))
                c = crc16(c, bytes(d[:0x1E]))
                calc = crc16(c, bytes(d[0x20:]))
            require(stored == calc, f"{name}: backup group {g} descriptor {h} checksum mismatch")
    return dict(sb=sb, desc_size=desc_size, gdt=gdt, blocks=blocks, bpg=bpg)


def check_journal(name, kind, raw, meta, desc):
    jsb_block = need_int(meta, "journal_super_block", name)
    require(0 < jsb_block < desc["blocks"], f"{name}: journal_super_block {jsb_block} out of range")
    jsb = raw[jsb_block * 4096:jsb_block * 4096 + 1024]
    require(jsb[:4] == bytes.fromhex("c03b3998"), f"{name}: journal superblock magic missing at block {jsb_block}")
    require(be32(jsb, 4) == 4, f"{name}: journal superblock is not V2")
    require(be32(jsb, 0x0C) == 4096, f"{name}: journal blocksize {be32(jsb, 0x0C)}")
    start = be32(jsb, 0x1C)
    if kind == "clean":
        require(start == 0, f"{name}: clean raw image has dirty journal s_start={start}")
    else:
        want_start = need_int(meta, "journal_start", name)
        require(want_start != 0, f"{name}: meta journal_start is zero for dirty image")
        require(start == want_start, f"{name}: raw journal s_start={start}, meta journal_start={want_start}")
    return start


def main():
    if len(sys.argv) != 3:
        raise SystemExit("usage: check-sparse-super2-mutations-raw.py EXPORT_DIR TESTDATA_DIR")
    export_dir, testdata = sys.argv[1], sys.argv[2]
    parsed = {}
    for name, (kind, profile) in CASES.items():
        for ext in ("img", "manifest.tsv", "meta"):
            require(os.path.isfile(os.path.join(export_dir, name + "." + ext)), f"inventory missing: {name}.{ext}")
    for name, (kind, profile) in CASES.items():
        meta = parse_meta(os.path.join(export_dir, name + ".meta"), name)
        required = ALL_KEYS | (CLEAN_KEYS if kind == "clean" else DIRTY_KEYS)
        for key in sorted(required):
            require(key in meta, f"{name}: meta missing required key {key}")
        require(meta["case"] == name, f"{name}: meta case={meta['case']}")
        require(meta["kind"] == kind, f"{name}: meta kind={meta['kind']}, want {kind}")
        require(meta["profile"] == profile, f"{name}: meta profile={meta['profile']}, want {profile}")
        raw = open(os.path.join(export_dir, name + ".img"), "rb").read()
        require(len(raw) == 30000 * 4096, f"{name}: raw image size {len(raw)} != 30000*4096")
        desc = check_profile(name, kind, profile, raw, meta)
        sb = desc["sb"]
        incompat = u32(sb, 0x60)
        state = u16(sb, 0x3A)
        free_b = u32(sb, 0x0C)
        free_i = u32(sb, 0x10)
        if kind == "clean":
            require(incompat & 0x4 == 0, f"clean raw {name}: needs_recovery unexpectedly set")
            require(state & 0x1 != 0, f"clean raw {name}: valid state bit clear")
        else:
            require(incompat & 0x4 != 0, f"{kind} raw {name} lacks needs_recovery in the home superblock")
        journal_start = check_journal(name, kind, raw, meta, desc)
        # Backup region must stay byte-identical to the original fixture:
        # M8c does not maintain backup copies on ordinary GoOS writes.
        fixture = "sparse-super2" if profile == "csum" else "sparse-super2-gdt"
        with gzip.open(os.path.join(testdata, fixture + ".img.gz"), "rb") as f:
            original = f.read()
        for b in (4096, 4097, 28672, 28673):
            require(raw[b * 4096:(b + 1) * 4096] == original[b * 4096:(b + 1) * 4096],
                    f"{name}: backup block {b} no longer equals the original {fixture} fixture")
        manifest_path = os.path.join(export_dir, name + ".manifest.tsv")
        if kind == "clean":
            require(free_b == need_int(meta, "sb_post_free_blocks", name),
                    f"clean raw {name}: free blocks {free_b} != meta sb_post_free_blocks {meta['sb_post_free_blocks']}")
            require(free_i == need_int(meta, "sb_post_free_inodes", name),
                    f"clean raw {name}: free inodes {free_i} != meta sb_post_free_inodes {meta['sb_post_free_inodes']}")
            want_manifest = CLEAN_MANIFEST
            want_payload = CLEAN_PAYLOAD
        else:
            require(free_b == need_int(meta, "sb_pre_free_blocks", name),
                    f"{kind} raw {name}: free blocks {free_b} != meta sb_pre_free_blocks {meta['sb_pre_free_blocks']}")
            require(free_i == need_int(meta, "sb_pre_free_inodes", name),
                    f"{kind} raw {name}: free inodes {free_i} != meta sb_pre_free_inodes {meta['sb_pre_free_inodes']}")
            want_manifest = BASE_MANIFEST if kind == "incomplete" else CRASH_MANIFEST
            want_payload = CRASH_PAYLOAD
            seq = need_int(meta, "target_seq", name)
            require(seq > 0, f"{name}: target_seq is zero")
            dblock = need_int(meta, "descriptor_physical", name)
            cblock = need_int(meta, "commit_physical", name)
            require(0 <= dblock < 30000 and 0 <= cblock < 30000 and dblock != cblock,
                    f"{name}: descriptor/commit physical blocks invalid ({dblock},{cblock})")
            ds = need_hex64(meta, "descriptor_sha256", name)
            cs = need_hex64(meta, "commit_sha256", name)
            ddata = raw[dblock * 4096:(dblock + 1) * 4096]
            cdata = raw[cblock * 4096:(cblock + 1) * 4096]
            require(sha_bytes(ddata) == ds, f"{name}: descriptor block {dblock} sha256 differs from meta")
            require(ddata[:12] == bytes.fromhex("c03b3998") + struct.pack(">II", 1, seq),
                    f"{name}: descriptor block {dblock} has no target descriptor header for seq {seq}")
            want_commit = bytes.fromhex("c03b3998") + struct.pack(">II", 2, seq)
            got_commit = cdata[:12]
            if kind == "committed":
                require(got_commit == want_commit,
                        f"committed raw {name}: target commit block {cblock} has no valid commit header for seq {seq}")
                require(sha_bytes(cdata) == cs, f"{name}: target commit block {cblock} sha256 differs from meta")
            else:
                require(got_commit != want_commit,
                        f"incomplete raw {name}: target commit block {cblock} unexpectedly carries a valid commit header for seq {seq}")
            # Target transaction boundary model (same ordering as M8b export).
            vals = {}
            for key in ("window_start", "window_end", "first_flush_index", "commit_index",
                        "second_flush_index", "first_home_index", "cut_index"):
                vals[key] = need_int(meta, key, name)
            f1, ci, f2, fh = (vals["first_flush_index"], vals["commit_index"],
                              vals["second_flush_index"], vals["first_home_index"])
            require(ci == f1 + 1, f"{name}: commit_index {ci} != first_flush_index+1")
            require(f2 == ci + 1, f"{name}: second_flush_index {f2} != commit_index+1")
            require(fh == f2 + 1, f"{name}: first_home_index {fh} != second_flush_index+1")
            require(vals["window_start"] <= f1, f"{name}: window_start after first flush fence")
            require(fh <= vals["window_end"], f"{name}: first home write is outside the target window")
            if kind == "incomplete":
                require(vals["cut_index"] == ci, f"{name}: cut_index {vals['cut_index']} != commit_index {ci} for F1+1 cut")
            else:
                require(vals["cut_index"] == fh, f"{name}: cut_index {vals['cut_index']} != first_home_index {fh} for F2+1 cut")
            tb = meta.get("target_blocks", "")
            blocks = []
            for part in tb.split(","):
                require(re.fullmatch(r"[0-9]+", part), f"{name}: target_blocks contains non-numeric value {part!r}")
                blocks.append(int(part))
            require(blocks and blocks == sorted(set(blocks)), f"{name}: target_blocks must be non-empty sorted unique blocks")
            require(all(0 <= b < 30000 for b in blocks), f"{name}: target_blocks outside the volume")
            parsed.setdefault("dirty", {})[(profile, name)] = dict(raw=raw, seq=seq, dblock=dblock, cblock=cblock,
                                                                  target_blocks=blocks, manifest=manifest_path,
                                                                  kind=kind)
        payload_path, payload_size, payload_sha = want_payload
        require(meta["payload_path"] == payload_path, f"{name}: payload_path {meta['payload_path']!r}, want {payload_path!r}")
        require(need_int(meta, "payload_size", name) == payload_size, f"{name}: meta payload_size wrong")
        require(meta["payload_sha256"] == payload_sha, f"{name}: meta payload_sha256 wrong")
        got_manifest = open(manifest_path, encoding="utf-8").read()
        if got_manifest != want_manifest:
            kind_label = "clean" if kind == "clean" else ("crash new" if kind == "committed" else "baseline")
            raise Fail(f"exported manifest differs from the predeclared {kind_label} manifest for {name}")
        if kind == "clean":
            require(journal_start == 0, f"{name}: journal not clean after export")
    # Same-profile old and committed cuts must share the whole target home
    # boundary: only the durable commit block distinguishes the two cuts.
    for profile in ("csum", "gdt"):
        old = parsed["dirty"][(profile, "old-sparse-" + profile)]
        new = parsed["dirty"][(profile, "committed-sparse-" + profile)]
        require(old["seq"] == new["seq"] and old["dblock"] == new["dblock"] and old["cblock"] == new["cblock"],
                f"old/committed {profile} cuts disagree on target sequence or descriptor/commit physical blocks")
        require(old["target_blocks"] == new["target_blocks"],
                f"old/committed {profile} cuts disagree on target_blocks")
        for b in old["target_blocks"]:
            require(old["raw"][b * 4096:(b + 1) * 4096] == new["raw"][b * 4096:(b + 1) * 4096],
                    f"old/committed {profile} target home block {b} differs; committed cut must not apply home metadata")
        require(old["raw"] != new["raw"], f"old/committed {profile} raw images are byte-identical")
    for name, (kind, profile) in CASES.items():
        print(f"raw-ok {name}: kind={kind} profile={profile} manifest literal and raw metadata match")


if __name__ == "__main__":
    try:
        main()
    except Fail as e:
        raise SystemExit("check-sparse-super2-mutations-raw: FAIL " + str(e))
