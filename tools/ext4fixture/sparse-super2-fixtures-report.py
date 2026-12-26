#!/usr/bin/env python3
"""Builds sparse-super2-fixtures.tsv/.txt from raw M8c fixture bytes.

Run by make-sparse-super2-fixtures.sh after the pinned container build.
It reads only the committed/just-built .img.gz files plus the container's
recorded versions and commands; it never decides pass/fail of the images.
The independent checker (check-sparse-super2-raw.py) recomputes every fact
from raw bytes and does not import this module.
"""
import argparse
import gzip
import hashlib
import os
import struct
import sys

NEW = [
    "sparse2-single", "sparse2-pair",
    "sparse2-zero", "sparse2-zero-gdt",
    "sparse2-one", "sparse2-one-gdt",
    "sparse2-two-diff", "sparse2-two-diff-gdt",
    "sparse2-both", "sparse2-both-gdt",
    "nonsparse", "nonsparse-gdt",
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


def u16(b, o):
    return struct.unpack_from("<H", b, o)[0]


def u32(b, o):
    return struct.unpack_from("<I", b, o)[0]


def be32(b, o):
    return struct.unpack_from(">I", b, o)[0]


def test_root(a, b):
    while True:
        if a < b:
            return False
        if a == b:
            return True
        if a % b:
            return False
        a //= b


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def facts(raw):
    bs = 4096
    sb = raw[1024:2048]
    blocks = u32(sb, 0x04)
    bpg = u32(sb, 0x20)
    groups = (blocks + bpg - 1) // bpg
    desc_size = u16(sb, 0xFE) or 32
    desc_blocks = (groups * desc_size + bs - 1) // bs
    compat = u32(sb, 0x5C)
    incompat = u32(sb, 0x60)
    ro = u32(sb, 0x64)
    rsv = u16(sb, 0xCE)
    slots = (u32(sb, 0x24C), u32(sb, 0x250))
    inodes = u32(sb, 0x00)
    ipg = u32(sb, 0x28)
    inode_size = u16(sb, 0x58)
    if compat & 0x200:
        mode = "sparse2"
        copies = sorted(set(x for x in slots if x != 0))
    elif ro & 0x1:
        mode = "classic"
        copies = [g for g in range(1, groups)
                  if g == 1 or ((g & 1) and (test_root(g, 3) or test_root(g, 5) or test_root(g, 7)))]
    else:
        mode = "none"
        copies = list(range(1, groups))
    profile = "csum" if (ro & 0x400) else "gdt"
    gdt = raw[bs:bs + desc_blocks * bs]
    flags = [u16(gdt[g * desc_size:(g + 1) * desc_size], 0x12) for g in range(groups)]
    # journal inode 8 -> first logical extent
    d0 = gdt[:desc_size]
    itable = u32(d0, 8) | ((u32(d0, 0x28) if desc_size >= 64 else 0) << 32)
    ino = raw[itable * bs + 7 * inode_size:itable * bs + 8 * inode_size]
    ib = ino[40:100]
    magic = u16(ib, 0)
    if magic == 0xF30A and u16(ib, 6) == 0:
        _, _, hi, lo = struct.unpack_from("<IHHI", ib, 12)
        jblk = lo | (hi << 32)
    else:
        raise SystemExit("journal inode 8 is not a depth-0 extent tree (magic %#x)" % magic)
    jsb = raw[jblk * bs:jblk * bs + 64]
    if jsb[:4] != bytes.fromhex("c03b3998"):
        raise SystemExit("journal superblock missing at block %d" % jblk)
    return {
        "profile": profile, "sparse_mode": mode, "blocks": blocks, "bpg": bpg,
        "groups": groups, "desc_size": desc_size, "desc_blocks": desc_blocks,
        "compat": compat, "incompat": incompat, "ro_compat": ro,
        "reserved_gdt_blocks": rsv, "backup_bgs_0": slots[0], "backup_bgs_1": slots[1],
        "copy_groups": copies,
        "backup_physical_blocks": [g * bpg for g in copies],
        "reserved_spans": [(g, g * bpg, g * bpg + 1 + desc_blocks + rsv) for g in [0] + copies],
        "group_flags": flags, "journal_super_block": jblk, "journal_start": be32(jsb, 0x1C),
        "journal_compat": be32(jsb, 0x24), "journal_incompat": be32(jsb, 0x28),
        "journal_ro_compat": be32(jsb, 0x2C), "inodes": inodes, "ipg": ipg,
        "inode_size": inode_size, "blocksize": bs,
    }


def csv(values):
    return ",".join(str(x) for x in values) if values else "-"


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--built", required=True, help="container output directory with new images and command/version files")
    ap.add_argument("--dest", required=True, help="userspace/ext4/testdata (source of reused fixtures and existing provenance)")
    ap.add_argument("--out", default=None, help="output directory for tsv/txt (default: --built)")
    args = ap.parse_args()
    out = args.out or args.built
    os.makedirs(out, exist_ok=True)
    versions = open(os.path.join(args.built, "sparse-super2-versions.txt"), encoding="utf-8").read().rstrip("\n")
    commands = {}
    with open(os.path.join(args.built, "sparse-super2-commands.txt"), encoding="utf-8") as f:
        for line in f:
            line = line.rstrip("\n")
            if not line:
                continue
            name, _, cmd = line.partition("\t")
            commands[name] = cmd
    for path in ("uninit-control-fixtures.txt", "uninit-fixtures.txt"):
        p = os.path.join(args.dest, path)
        if not os.path.exists(p):
            continue
        for line in open(p, encoding="utf-8"):
            line = line.rstrip("\n")
            prefix = "generation-command "
            if line.startswith(prefix) and ": " in line:
                name, _, cmd = line[len(prefix):].partition(": ")
                commands.setdefault(name, cmd)

    tsv_rows = []
    txt = [versions]
    txt.append("provenance-columns: " + " ".join(COLUMNS))
    txt.append("fixture-set: new=" + " ".join(NEW) + "; reused-untouched=" + " ".join(EXISTING))
    for name in ALL:
        if name in NEW:
            gz = os.path.join(args.built, name + ".img.gz")
            origin = "new (built by sparse-super2-fixtures-build.sh)"
        else:
            gz = os.path.join(args.dest, name + ".img.gz")
            origin = "reused committed fixture (bytes untouched)"
        if not os.path.exists(gz):
            raise SystemExit("missing fixture image: " + gz)
        digest = sha256_file(gz)
        with gzip.open(gz, "rb") as f:
            raw = f.read()
        fa = facts(raw)
        del raw
        row = [
            name, fa["profile"], fa["sparse_mode"], fa["blocks"], fa["bpg"],
            fa["groups"], fa["desc_size"], fa["desc_blocks"],
            hex(fa["compat"]), hex(fa["incompat"]), hex(fa["ro_compat"]),
            fa["reserved_gdt_blocks"], fa["backup_bgs_0"], fa["backup_bgs_1"],
            csv(fa["copy_groups"]), csv(fa["backup_physical_blocks"]),
            csv("%d:%d-%d" % s for s in fa["reserved_spans"]),
            csv("%d:%d" % (g, fl) for g, fl in enumerate(fa["group_flags"])),
            fa["journal_super_block"], fa["journal_start"],
            hex(fa["journal_compat"]), hex(fa["journal_incompat"]),
            hex(fa["journal_ro_compat"]), digest,
        ]
        tsv_rows.append("\t".join(str(x) for x in row))
        cmd = commands.get(name, "unknown (no recorded generation command)")
        baks = ",".join("%d:block=%d,gdt=%d..%d" % (g, g * fa["bpg"], g * fa["bpg"] + 1,
                                                   g * fa["bpg"] + fa["desc_blocks"])
                        for g in fa["copy_groups"]) or "-"
        txt.append("generation-command %s: %s" % (name, cmd))
        txt.append("fixture %s: origin=%s image=%s.img.gz sha256=%s blocksize=%d blocks=%d first-data-block=0 bpg=%d groups=%d inodes=%d inodes-per-group=%d inode-size=%d desc-size=%d desc-blocks=%d" % (
            name, origin, name, digest, fa["blocksize"], fa["blocks"], fa["bpg"], fa["groups"],
            fa["inodes"], fa["ipg"], fa["inode_size"], fa["desc_size"], fa["desc_blocks"]))
        txt.append("fixture %s: compat=%s incompat=%s ro-compat=%s sparse-mode=%s reserved-gdt-blocks=%d backup-bgs=[%d,%d] copy-groups=%s backup-physical-blocks=%s" % (
            name, hex(fa["compat"]), hex(fa["incompat"]), hex(fa["ro_compat"]), fa["sparse_mode"],
            fa["reserved_gdt_blocks"], fa["backup_bgs_0"], fa["backup_bgs_1"],
            csv(fa["copy_groups"]), csv(fa["backup_physical_blocks"])))
        txt.append("fixture %s: reserved-spans=%s group-flags=%s" % (
            name, csv("%d:%d-%d" % s for s in fa["reserved_spans"]),
            csv("%d:%d" % (g, fl) for g, fl in enumerate(fa["group_flags"]))))
        txt.append("fixture %s: descriptor-primary-block=1 width-bytes=%d desc-size=%d desc-blocks=%d descriptor-backup-locations=%s" % (
            name, fa["desc_blocks"] * fa["blocksize"], fa["desc_size"], fa["desc_blocks"], baks))
        txt.append("fixture %s: journal-super-block=%d journal-start=%d journal-features=compat=%s,incompat=%s,ro-compat=%s orphan-file=%s" % (
            name, fa["journal_super_block"], fa["journal_start"], hex(fa["journal_compat"]),
            hex(fa["journal_incompat"]), hex(fa["journal_ro_compat"]),
            "yes" if (fa["compat"] & 0x1000) else "no"))
        txt.append("%s.img.gz sha256: %s" % (name, digest))
    with open(os.path.join(out, "sparse-super2-fixtures.tsv"), "w", encoding="utf-8") as f:
        f.write("\n".join(tsv_rows) + "\n")
    with open(os.path.join(out, "sparse-super2-fixtures.txt"), "w", encoding="utf-8") as f:
        f.write("\n".join(txt) + "\n")
    print("sparse-super2 fixtures report: %d fixtures" % len(ALL))


if __name__ == "__main__":
    main()
