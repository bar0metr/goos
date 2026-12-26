#!/usr/bin/env python3
"""Independent raw-byte checker for the M8c sparse_super2 fixture set.

Reads uncompressed images and the committed provenance, recomputes geometry,
feature bits, placement, backup copies, superblock/descriptor/bitmap checksums,
lazy flags, bitmap accounting, guard blocks and journal features from bytes.
It does not use GoOS helpers and does not import the fixture report generator.

usage: check-sparse-super2-raw.py RAW_DIR TESTDATA_DIR
"""
import hashlib
import os
import re
import struct
import sys

NEW = [
    "sparse2-single", "sparse2-pair", "sparse2-zero", "sparse2-zero-gdt",
    "sparse2-one", "sparse2-one-gdt", "sparse2-two-diff", "sparse2-two-diff-gdt",
    "sparse2-both", "sparse2-both-gdt", "nonsparse", "nonsparse-gdt",
    "sparse2-flex", "sparse2-orphan",
]
EXISTING = ["sparse-super2", "sparse-super2-gdt", "uninit-32", "uninit-control", "uninit-nonflex"]
ALL = NEW + EXISTING
COLUMNS = [
    "name", "profile", "sparse_mode", "blocks", "bpg", "groups", "desc_size",
    "desc_blocks", "compat", "incompat", "ro_compat", "reserved_gdt_blocks",
    "backup_bgs_0", "backup_bgs_1", "copy_groups", "backup_physical_blocks",
    "reserved_spans", "group_flags", "journal_super_block", "journal_start",
    "journal_compat", "journal_incompat", "journal_ro_compat", "img_gz_sha256",
]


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


def test_root(a, b):
    while True:
        if a < b:
            return False
        if a == b:
            return True
        if a % b:
            return False
        a //= b


def csv(values):
    return ",".join(str(x) for x in values) if values else "-"


EXPS = {
    # --- new M8c fixtures ---
    "sparse2-single": dict(profile="csum", mode="sparse2", blocks=4000, bpg=4096, groups=1, desc=64, inodes=512, rsv=0, slots=(0, 0), copies=[], flags=[0]),
    "sparse2-pair": dict(profile="csum", mode="sparse2", blocks=3900, bpg=2048, groups=2, desc=64, inodes=1024, rsv=0, slots=(0, 1), copies=[1], flags=[0, 1]),
    "sparse2-zero": dict(profile="csum", mode="sparse2", blocks=7500, bpg=2048, groups=4, desc=64, inodes=1024, rsv=0, slots=(0, 0), copies=[], flags=[0, 3, 3, 1]),
    "sparse2-zero-gdt": dict(profile="gdt", mode="sparse2", blocks=7500, bpg=2048, groups=4, desc=32, inodes=1024, rsv=0, slots=(0, 0), copies=[], flags=[0, 3, 3, 1]),
    "sparse2-one": dict(profile="csum", mode="sparse2", blocks=4700, bpg=1024, groups=5, desc=64, inodes=1040, rsv=0, slots=(0, 1), copies=[1], flags=[0, 1, 1, 3, 1]),
    "sparse2-one-gdt": dict(profile="gdt", mode="sparse2", blocks=4700, bpg=1024, groups=5, desc=32, inodes=1040, rsv=0, slots=(0, 1), copies=[1], flags=[0, 1, 1, 3, 1]),
    "sparse2-two-diff": dict(profile="csum", mode="sparse2", blocks=10856, bpg=1024, groups=11, desc=64, inodes=1056, rsv=0, slots=(1, 10), copies=[1, 10], flags=[0, 1, 3, 3, 1, 3, 3, 3, 3, 3, 1]),
    "sparse2-two-diff-gdt": dict(profile="gdt", mode="sparse2", blocks=10856, bpg=1024, groups=11, desc=32, inodes=1056, rsv=0, slots=(1, 10), copies=[1, 10], flags=[0, 1, 3, 3, 1, 3, 3, 3, 3, 3, 1]),
    "sparse2-both": dict(profile="csum", mode="sparse2", blocks=11300, bpg=2048, groups=6, desc=64, inodes=2112, rsv=3, slots=(1, 5), copies=[1, 5], both=True, flags=[0, 1, 1, 3, 3, 1]),
    "sparse2-both-gdt": dict(profile="gdt", mode="sparse2", blocks=11300, bpg=2048, groups=6, desc=32, inodes=2112, rsv=3, slots=(1, 5), copies=[1, 5], both=True, flags=[0, 1, 1, 3, 3, 1]),
    "nonsparse": dict(profile="csum", mode="none", blocks=7300, bpg=2048, groups=4, desc=64, inodes=1024, rsv=0, slots=(0, 0), copies=[1, 2, 3], no_sparse=True, flags=[0, 1, 1, 1]),
    "nonsparse-gdt": dict(profile="gdt", mode="none", blocks=7300, bpg=2048, groups=4, desc=32, inodes=1024, rsv=0, slots=(0, 0), copies=[1, 2, 3], no_sparse=True, flags=[0, 1, 1, 1]),
    "sparse2-flex": dict(profile="csum", mode="sparse2", blocks=3996, bpg=512, groups=8, desc=64, inodes=8192, rsv=0, slots=(1, 7), copies=[1, 7], flex=True, flags=[0, 1, 1, 1, 3, 3, 3, 1]),
    "sparse2-orphan": dict(profile="gdt", mode="sparse2", blocks=7300, bpg=2048, groups=4, desc=64, inodes=2048, rsv=0, slots=(1, 3), copies=[1, 3], orphan=True, flags=[0, 1, 1, 1]),
    # --- reused fixtures (bytes untouched) ---
    "sparse-super2": dict(profile="csum", mode="sparse2", blocks=30000, bpg=4096, groups=8, desc=64, inodes=8192, rsv=0, slots=(1, 7), copies=[1, 7], flags=[0, 1, 1, 3, 3, 3, 3, 1]),
    "sparse-super2-gdt": dict(profile="gdt", mode="sparse2", blocks=30000, bpg=4096, groups=8, desc=32, inodes=8192, rsv=0, slots=(1, 7), copies=[1, 7], flags=[0, 1, 1, 3, 3, 3, 3, 1]),
    "uninit-32": dict(profile="gdt", mode="classic", blocks=30000, bpg=4096, groups=8, desc=32, inodes=8192, rsv=58, slots=(0, 0), copies=[1, 3, 5, 7], flags=[0, 1, 1, 1, 3, 1, 3, 1]),
    "uninit-control": dict(profile="csum", mode="classic", blocks=30000, bpg=4096, groups=8, desc=128, inodes=8192, rsv=234, slots=(0, 0), copies=[1, 3, 5, 7], flags=[0, 1, 1, 1, 3, 1, 3, 1]),
    "uninit-nonflex": dict(profile="gdt", mode="classic", blocks=30000, bpg=4096, groups=8, desc=32, inodes=8192, rsv=58, slots=(0, 0), copies=[1, 3, 5, 7], flags=[0, 1, 1, 1, 3, 1, 3, 1]),
}


def check(name, raw, exp):
    bs = 4096
    require(raw[:1024].strip(b"\0") == b"", f"{name}: primary boot area is not zero")
    require(len(raw) == exp["blocks"] * bs, f"{name}: raw size {len(raw)} != blocks*4096")
    sb = raw[1024:2048]
    require(u16(sb, 0x38) == 0xEF53, f"{name}: primary superblock magic")
    blocks = u32(sb, 0x04)
    bpg = u32(sb, 0x20)
    groups = (blocks + bpg - 1) // bpg
    desc_size = u16(sb, 0xFE) or 32
    desc_blocks = (groups * desc_size + bs - 1) // bs
    compat, incompat, ro = u32(sb, 0x5C), u32(sb, 0x60), u32(sb, 0x64)
    rsv = u16(sb, 0xCE)
    slots = (u32(sb, 0x24C), u32(sb, 0x250))
    inodes, ipg, inode_size = u32(sb, 0x00), u32(sb, 0x28), u16(sb, 0x58)
    for label, got, want in (
        ("blocks", blocks, exp["blocks"]), ("bpg", bpg, exp["bpg"]),
        ("groups", groups, exp["groups"]), ("desc size", desc_size, exp["desc"]),
        ("inodes", inodes, exp["inodes"]), ("reserved gdt", rsv, exp["rsv"]),
        ("backup slots", slots, exp["slots"]),
    ):
        require(got == want, f"{name}: {label} {got}, want {want}")
    require(desc_size >= 32 and desc_size <= 128 and desc_size % 16 == 0, f"{name}: bad desc size")
    require(inode_size == 256, f"{name}: inode size {inode_size}")
    sparse2, sparse = bool(compat & 0x200), bool(ro & 0x1)
    mode = "sparse2" if sparse2 else ("classic" if sparse else "none")
    require(mode == exp["mode"], f"{name}: sparse mode {mode}, want {exp['mode']}")
    require((ro & 0x400) != 0 if exp["profile"] == "csum" else (ro & 0x400) == 0,
            f"{name}: checksum profile mismatch ro_compat={ro:#x}")
    require((ro & 0x10) != 0 if exp["profile"] == "gdt" else (ro & 0x10) == 0,
            f"{name}: gdt_csum profile mismatch ro_compat={ro:#x}")
    if exp["profile"] == "csum":
        require(incompat & 0x80 != 0, f"{name}: 64bit bit missing on csum profile")
    elif not exp.get("orphan"):
        require(incompat & 0x80 == 0, f"{name}: unexpected 64bit bit on gdt profile")
    if exp.get("orphan"):
        require(compat & 0x1000 != 0, f"{name}: orphan_file compat bit missing")
        require(incompat & 0x80 != 0, f"{name}: orphan fixture lacks 64bit")
    else:
        require(compat & 0x1000 == 0, f"{name}: unexpected orphan_file compat bit")
    if sparse2:
        require(0 <= slots[0] < groups and 0 <= slots[1] < groups,
                f"{name}: sparse_super2 slots out of range {slots}")
        copies = sorted(set(x for x in slots if x != 0))
    elif sparse:
        copies = [g for g in range(1, groups)
                  if g == 1 or ((g & 1) and (test_root(g, 3) or test_root(g, 5) or test_root(g, 7)))]
    else:
        copies = list(range(1, groups))
    require(copies == exp["copies"], f"{name}: copy groups {copies}, want {exp['copies']}")
    if exp.get("both"):
        require(sparse and sparse2, f"{name}: both sparse bits not set")
    if exp.get("no_sparse"):
        require(not sparse and not sparse2, f"{name}: nonsparse fixture has sparse bits")
    seed = crc32c(0xFFFFFFFF, sb[0x68:0x78])
    if exp["profile"] == "csum":
        require(crc32c(0xFFFFFFFF, sb[:0x3FC]) == u32(sb, 0x3FC), f"{name}: primary superblock checksum")
    gdt = raw[bs:bs + desc_blocks * bs]
    # Primary group descriptor checksums (CRC32C low 16 or CRC16).
    for g in range(groups):
        d = bytearray(gdt[g * desc_size:(g + 1) * desc_size])
        stored = u16(d, 0x1E)
        if exp["profile"] == "csum":
            d[0x1E:0x20] = b"\0\0"
            calc = crc32c(seed, struct.pack("<I", g) + bytes(d)) & 0xFFFF
        else:
            c = crc16(0xFFFF, sb[0x68:0x78])
            c = crc16(c, struct.pack("<I", g))
            c = crc16(c, bytes(d[:0x1E]))
            calc = crc16(c, bytes(d[0x20:]))
        require(stored == calc, f"{name}: descriptor {g} checksum {stored:#x}, want {calc:#x}")
    # Superblock and descriptor copies at every physical location the rule
    # predicts (primary group 0 plus the derived copy groups).
    allcopy = [0] + copies
    for g in allcopy:
        start = g * bpg
        end = start + 1 + desc_blocks + rsv
        require(end <= min(blocks, (g + 1) * bpg), f"{name}: reserved span group {g} overflows the group")
        if g == 0:
            continue
        off = start * bs
        bsb = raw[off:off + 1024]
        require(u16(bsb, 0x38) == 0xEF53, f"{name}: backup superblock missing in group {g}")
        require(u16(bsb, 0x5A) == g, f"{name}: backup group {g} s_block_group_nr={u16(bsb, 0x5A)}")
        require((u32(bsb, 0x5C), u32(bsb, 0x60), u32(bsb, 0x64)) == (compat, incompat, ro),
                f"{name}: backup group {g} feature bits differ from primary")
        require((u32(bsb, 0x24C), u32(bsb, 0x250)) == slots, f"{name}: backup group {g} sparse slots differ")
        require((u32(bsb, 0x04), u32(bsb, 0x20), u16(bsb, 0xFE) or 32, u16(bsb, 0xCE)) ==
                (blocks, bpg, desc_size, rsv), f"{name}: backup group {g} geometry differs")
        require(bsb[0x68:0x78] == sb[0x68:0x78], f"{name}: backup group {g} UUID differs")
        if exp["profile"] == "csum":
            require(crc32c(0xFFFFFFFF, bsb[:0x3FC]) == u32(bsb, 0x3FC),
                    f"{name}: backup group {g} superblock checksum")
        require(raw[(start + 1) * bs:(start + 1 + desc_blocks) * bs] == gdt,
                f"{name}: backup group {g} descriptor copy differs from primary")
        guard = raw[(start + 1 + desc_blocks) * bs:(start + 1 + desc_blocks + rsv) * bs]
        require(guard == b"\0" * (rsv * bs), f"{name}: backup group {g} reserved GDT guard blocks not zero")
    for g in range(1, groups):
        if g not in copies:
            off = g * bpg * bs
            require(u16(raw, off + 0x38) != 0xEF53, f"{name}: unexpected backup superblock in non-copy group {g}")
            require(raw[off + bs:off + 2 * bs] != gdt, f"{name}: unexpected descriptor copy in non-copy group {g}")
    total_free_b = total_free_i = 0
    lazy_block = []
    lazy_inode = []
    itables = {}
    for g in range(groups):
        d = gdt[g * desc_size:(g + 1) * desc_size]
        flags = u16(d, 0x12)
        fb = u16(d, 0x0C) | ((u16(d, 0x2C) if desc_size >= 64 else 0) << 16)
        fi = u16(d, 0x0E) | ((u16(d, 0x2E) if desc_size >= 64 else 0) << 16)
        itu = u16(d, 0x1C) | ((u16(d, 0x32) if desc_size >= 64 else 0) << 16)
        bb = u32(d, 0) | ((u32(d, 0x20) if desc_size >= 64 else 0) << 32)
        ib = u32(d, 4) | ((u32(d, 0x24) if desc_size >= 64 else 0) << 32)
        it = u32(d, 8) | ((u32(d, 0x28) if desc_size >= 64 else 0) << 32)
        itables[g] = it
        gblocks = min(bpg, blocks - g * bpg)
        total_free_b += fb
        total_free_i += fi
        require(g == 0 or flags & 1, f"{name}: group {g} lacks INODE_UNINIT in a fresh lazy image")
        if g == 0:
            require(flags & 3 == 0, f"{name}: group0 has lazy flags")
        if g in copies:
            require(flags & 2 == 0, f"{name}: backup group {g} is BLOCK_UNINIT")
        if flags & 2:
            lazy_block.append(g)
            require(g != 0 and g not in copies and g != groups - 1,
                    f"{name}: invalid BLOCK_UNINIT group {g}")
            require(flags & 1, f"{name}: BLOCK_UNINIT group {g} without INODE_UNINIT")
            require(fb <= gblocks, f"{name}: BLOCK_UNINIT group {g} free_blocks {fb} > {gblocks}")
        else:
            bm = raw[bb * bs:(bb + 1) * bs]
            freebits = sum(1 for i in range(gblocks) if not (bm[i // 8] >> (i % 8)) & 1)
            require(freebits == fb, f"{name}: group {g} block bitmap free {freebits} != descriptor {fb}")
            if exp["profile"] == "csum":
                s = u16(d, 0x18) | (u16(d, 0x38) << 16)
                calc = crc32c(seed, bm[:bpg // 8])
                require(s == calc, f"{name}: group {g} block bitmap checksum {s:#x}, want {calc:#x}")
            pad = sum(1 for i in range(gblocks, bpg) if (bm[i // 8] >> (i % 8)) & 1)
            require(pad == bpg - gblocks, f"{name}: group {g} block bitmap padding bits wrong")
            # Every primary/backup superblock, descriptor and guard block
            # inside this group must be marked allocated.
            if g == 0 or g in copies:
                for rel in range(1 + desc_blocks + rsv):
                    require((bm[rel // 8] >> (rel % 8)) & 1,
                            f"{name}: group {g} reserved block {g * bpg + rel} not marked used")
        if flags & 1:
            lazy_inode.append(g)
            require(fi == ipg, f"{name}: INODE_UNINIT group {g} free_inodes {fi} != {ipg}")
            require(itu == ipg, f"{name}: INODE_UNINIT group {g} itable_unused {itu} != {ipg}")
        else:
            ibm = raw[ib * bs:(ib + 1) * bs]
            freebits = sum(1 for i in range(ipg) if not (ibm[i // 8] >> (i % 8)) & 1)
            require(freebits == fi, f"{name}: group {g} inode bitmap free {freebits} != descriptor {fi}")
            if exp["profile"] == "csum":
                s = u16(d, 0x1A) | (u16(d, 0x3A) << 16)
                calc = crc32c(seed, ibm[:ipg // 8])
                require(s == calc, f"{name}: group {g} inode bitmap checksum {s:#x}, want {calc:#x}")
    # BLOCK_UNINIT groups carry no materialized bitmap: free_blocks must equal
    # group size minus every descriptor-located metadata block and the span.
    for g in lazy_block:
        d = gdt[g * desc_size:(g + 1) * desc_size]
        fb = u16(d, 0x0C) | ((u16(d, 0x2C) if desc_size >= 64 else 0) << 16)
        gblocks = min(bpg, blocks - g * bpg)
        meta = 0
        itblks = (ipg * inode_size + bs - 1) // bs
        for h in range(groups):
            dh = gdt[h * desc_size:(h + 1) * desc_size]
            bb = u32(dh, 0) | ((u32(dh, 0x20) if desc_size >= 64 else 0) << 32)
            ib = u32(dh, 4) | ((u32(dh, 0x24) if desc_size >= 64 else 0) << 32)
            it = u32(dh, 8) | ((u32(dh, 0x28) if desc_size >= 64 else 0) << 32)
            for b, length in ((bb, 1), (ib, 1), (it, itblks)):
                if g * bpg <= b and b + length <= (g + 1) * bpg:
                    meta += length
        span = (1 + desc_blocks + rsv) if (g == 0 or g in copies) else 0
        require(fb == gblocks - meta - span,
                f"{name}: BLOCK_UNINIT group {g} free_blocks {fb} != {gblocks}-{meta}-{span}")
    require(total_free_b == u32(sb, 0x0C), f"{name}: superblock free blocks {u32(sb, 0x0C)} != sum {total_free_b}")
    require(total_free_i == u32(sb, 0x10), f"{name}: superblock free inodes {u32(sb, 0x10)} != sum {total_free_i}")
    # Raw journal feature record: journal inode 8 is extent mapped; read its
    # first extent to locate the JBD2 superblock.
    it = itables[0]
    ino = raw[it * bs + 7 * inode_size:it * bs + 8 * inode_size]
    ib8 = ino[40:100]
    require(u16(ib8, 0) == 0xF30A, f"{name}: journal inode not extent mapped")
    require(u16(ib8, 6) == 0, f"{name}: journal inode extent depth != 0")
    ee_block, _, ee_hi, ee_lo = struct.unpack_from("<IHHI", ib8, 12)
    require(ee_block == 0, f"{name}: journal first extent logical block {ee_block}")
    jblk = ee_lo | (ee_hi << 32)
    jsb = raw[jblk * bs:jblk * bs + 1024]
    require(jsb[:4] == bytes.fromhex("c03b3998"), f"{name}: journal superblock magic at block {jblk}")
    require(be32(jsb, 0x0C) == bs, f"{name}: journal blocksize {be32(jsb, 0x0C)}")
    require(be32(jsb, 0x1C) == 0, f"{name}: journal s_start {be32(jsb, 0x1C)} is not clean")
    require(be32(jsb, 0x28) == 0, f"{name}: journal incompat {be32(jsb, 0x28):#x} is not the pinned checksum-free profile")
    if "flags" in exp:
        require(flags == exp["flags"][-1], f"{name}: last group flags")
        got_flags = [u16(gdt[g * desc_size:(g + 1) * desc_size], 0x12) for g in range(groups)]
        require(got_flags == exp["flags"], f"{name}: group flags {got_flags}, want {exp['flags']}")
    if exp.get("flex"):
        # Small bpg geometry: a foreign group's inode table has spilled into
        # the backup group 1 while its reserved superblock/GDT stay intact.
        it7 = itables[7]
        require(512 <= it7 < 512 + 64 and it7 >= 514,
                f"{name}: group7 inode table block {it7} is not foreign flex metadata inside backup group1")
        foreign = [h for h in range(groups) if h != 1 and 512 <= itables[h] < 1024]
        require(foreign, f"{name}: no foreign flex metadata inside backup group1")
    if exp.get("both"):
        require(rsv > 0, f"{name}: both-sparse fixture lacks reserved GDT guard blocks")
        require(3 not in copies, f"{name}: classic-only group3 unexpectedly has a copy under sparse2 precedence")
    return dict(copies=copies, lazy_block=lazy_block, lazy_inode=lazy_inode, jblk=jblk,
                compat=compat, incompat=incompat, ro=ro, desc_size=desc_size, desc_blocks=desc_blocks,
                rsv=rsv, slots=slots, flags=[u16(gdt[g * desc_size:(g + 1) * desc_size], 0x12) for g in range(groups)],
                free_b=total_free_b, free_i=total_free_i)


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def read_provenance(testdata, facts_rows):
    sums = {}
    for line in open(os.path.join(testdata, "SHA256SUMS"), encoding="utf-8"):
        m = re.match(r"^([0-9a-f]{64})  (\S+\.img\.gz)$", line.rstrip("\n"))
        if m:
            sums[m.group(2)] = m.group(1)
    tsv_path = os.path.join(testdata, "sparse-super2-fixtures.tsv")
    txt_path = os.path.join(testdata, "sparse-super2-fixtures.txt")
    require(os.path.exists(tsv_path) and os.path.exists(txt_path), "missing sparse-super2-fixtures.{tsv,txt} provenance")
    rows = {}
    for line in open(tsv_path, encoding="utf-8"):
        line = line.rstrip("\n")
        if not line:
            continue
        cols = line.split("\t")
        require(len(cols) == len(COLUMNS), f"provenance tsv row has {len(cols)} columns, want {len(COLUMNS)}")
        rows[cols[0]] = dict(zip(COLUMNS, cols))
    require(sorted(rows) == sorted(ALL), f"provenance tsv names {sorted(rows)} != fixture set")
    txt = open(txt_path, encoding="utf-8").read()
    for name in ALL:
        row = rows[name]
        fa = facts_rows[name]
        gzname = name + ".img.gz"
        digest = sha256_file(os.path.join(testdata, gzname))
        require(sums.get(gzname) == digest, f"SHA256SUMS mismatch for {gzname}")
        require(row["img_gz_sha256"] == digest, f"provenance tsv hash mismatch for {name}")
        require(("%s sha256: %s" % (gzname, digest)) in txt, f"provenance txt hash mismatch for {name}")
        expected_cols = {
            "name": name, "profile": fa["profile"], "sparse_mode": fa["mode"],
            "blocks": str(fa["blocks"]), "bpg": str(fa["bpg"]), "groups": str(fa["groups"]),
            "desc_size": str(fa["desc_size"]), "desc_blocks": str(fa["desc_blocks"]),
            "compat": hex(fa["compat"]), "incompat": hex(fa["incompat"]), "ro_compat": hex(fa["ro"]),
            "reserved_gdt_blocks": str(fa["rsv"]), "backup_bgs_0": str(fa["slots"][0]),
            "backup_bgs_1": str(fa["slots"][1]), "copy_groups": csv(fa["copies"]),
            "backup_physical_blocks": csv([g * fa["bpg"] for g in fa["copies"]]),
            "reserved_spans": csv("%d:%d-%d" % (g, g * fa["bpg"], g * fa["bpg"] + 1 + fa["desc_blocks"] + fa["rsv"]) for g in [0] + fa["copies"]),
            "group_flags": csv("%d:%d" % (g, fl) for g, fl in enumerate(fa["flags"])),
            "journal_super_block": str(fa["jblk"]), "journal_start": "0",
            "journal_compat": "0x0", "journal_incompat": "0x0", "journal_ro_compat": "0x0",
        }
        for key, want in expected_cols.items():
            require(row[key] == want,
                    f"provenance tsv {name} {key}={row[key]!r}, raw bytes say {want!r}")
        # The txt must state the independently derived placement and summary.
        for needle in (
            "fixture %s: compat=%s incompat=%s ro-compat=%s sparse-mode=%s reserved-gdt-blocks=%d backup-bgs=[%d,%d] copy-groups=%s backup-physical-blocks=%s" % (
                name, hex(fa["compat"]), hex(fa["incompat"]), hex(fa["ro"]), fa["mode"], fa["rsv"],
                fa["slots"][0], fa["slots"][1], csv(fa["copies"]), csv([g * fa["bpg"] for g in fa["copies"]])),
        ):
            require(needle in txt, f"provenance txt lacks raw-derived record for {name}")
    return sums, rows


def main():
    if len(sys.argv) != 3:
        raise SystemExit("usage: check-sparse-super2-raw.py RAW_DIR TESTDATA_DIR")
    rawdir, testdata = sys.argv[1], sys.argv[2]
    facts_rows = {}
    for name in ALL:
        path = os.path.join(rawdir, name + ".img")
        require(os.path.exists(path), f"missing raw image {path}")
        raw = open(path, "rb").read()
        exp = EXPS[name]
        try:
            fa = check(name, raw, exp)
        except Fail as e:
            raise SystemExit("check-sparse-super2-raw: FAIL " + str(e))
        facts_rows[name] = dict(fa, mode=exp["mode"], blocks=exp["blocks"], bpg=exp["bpg"],
                                groups=exp["groups"], profile=exp["profile"])
        print("raw-ok %s: profile=%s mode=%s blocks=%d bpg=%d groups=%d desc=%d copies=%s lazy-block=%s lazy-inode=%s reserved-gdt=%d slots=[%d,%d]" % (
            name, exp["profile"], exp["mode"], exp["blocks"], exp["bpg"], exp["groups"], exp["desc"],
            csv(fa["copies"]), csv(fa["lazy_block"]), csv(fa["lazy_inode"]), exp["rsv"], fa["slots"][0], fa["slots"][1]))
        del raw
    try:
        read_provenance(testdata, facts_rows)
    except Fail as e:
        raise SystemExit("check-sparse-super2-raw: FAIL provenance: " + str(e))
    print("raw-ok provenance: SHA256SUMS, sparse-super2-fixtures.tsv and .txt agree with raw bytes for %d fixtures" % len(ALL))


if __name__ == "__main__":
    main()
