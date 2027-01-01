#!/usr/bin/env python3
"""Independent raw checker for GOOS_EXT4_LARGE_DIR_EXPORT.

Validates the M8d export inventory from raw bytes and its meta/manifest
files. Pinned e2fsck/debugfs replay and tree equality are performed by
check-large-dir-mutations.sh afterwards.

usage: check-large-dir-mutations-raw.py EXPORT_DIR
"""
import os
import struct
import sys

CLEAN = {
    "clean-leaf-d0": dict(large_dir=0, metadata_csum=1, depth=0, root_count=4, root_limit=507, node_limit=510, leaf_limit=4084),
    "clean-node-d1": dict(large_dir=0, metadata_csum=1, depth=1, root_count=3, root_limit=507, node_limit=510, leaf_limit=4084),
    "clean-root-large-d2": dict(large_dir=1, metadata_csum=1, depth=2, root_count=1, root_limit=507, node_limit=510, leaf_limit=4084),
    "clean-crc16-d1": dict(large_dir=0, metadata_csum=0, depth=1, root_count=1, root_limit=508, node_limit=511, leaf_limit=4096),
    "clean-crc16-node-d1": dict(large_dir=0, metadata_csum=0, depth=1, root_count=3, root_limit=508, node_limit=511, leaf_limit=4096),
    "clean-crc16-large-d2": dict(large_dir=1, metadata_csum=0, depth=2, root_count=1, root_limit=508, node_limit=511, leaf_limit=4096),
}
CRASH = {
    "crash-old-precommit": dict(large_dir=1, metadata_csum=1, depth=1, root_count=507, root_limit=507),
    "crash-new-committed": dict(large_dir=1, metadata_csum=1, depth=2, root_count=1, root_limit=507),
    "crash-new-checkpoint": dict(large_dir=1, metadata_csum=1, depth=2, root_count=1, root_limit=507),
}
INCOMPAT_LARGE_DIR = 0x4000
INCOMPAT_CSUM_SEED = 0x2000
RO_COMPAT_METADATA_CSUM = 0x400
RO_COMPAT_GDT_CSUM = 0x10

_CRC_TABLE = []
for _i in range(256):
    _v = _i
    for _ in range(8):
        _v = (_v >> 1) ^ 0x82F63B78 if _v & 1 else _v >> 1
    _CRC_TABLE.append(_v)


def crc32c(crc, data):
    for b in data:
        crc = _CRC_TABLE[(crc ^ b) & 0xFF] ^ (crc >> 8)
    return crc & 0xFFFFFFFF


def crc32c_zeros(crc, count):
    for _ in range(count):
        crc = _CRC_TABLE[crc & 0xFF] ^ (crc >> 8)
    return crc & 0xFFFFFFFF


def u16(data, off):
    return struct.unpack_from("<H", data, off)[0]


def u32(data, off):
    return struct.unpack_from("<I", data, off)[0]


def fail(message):
    print("check-large-dir-raw: FAIL: " + message, file=sys.stderr)
    raise SystemExit(1)


def parse_meta(path):
    if not os.path.isfile(path):
        fail("missing meta " + path)
    meta = {}
    for line in open(path, encoding="utf-8"):
        line = line.strip()
        if not line:
            continue
        key, _, value = line.partition("=")
        meta[key] = value
    return meta


def check_manifest(path, name, present):
    if not os.path.isfile(path) or os.path.getsize(path) == 0:
        fail("missing/empty manifest " + path)
    needle = "./qatree/" + name
    found = False
    for line in open(path, encoding="utf-8", errors="surrogateescape"):
        fields = line.rstrip("\n").split("\t")
        if len(fields) >= 3 and fields[1] == needle:
            found = True
            break
    if present and not found:
        fail("%s: manifest lacks new name %s" % (path, name))
    if not present and found:
        fail("%s: old-state manifest contains %s" % (path, name))


class Image:
    def __init__(self, path):
        self.path = path
        self.data = open(path, "rb").read()
        self.sb = self.data[1024:2048]
        if len(self.sb) != 1024 or u16(self.sb, 0x38) != 0xEF53:
            fail(path + ": not an ext4 superblock")
        self.bs = 1024 << u32(self.sb, 0x18)
        self.inodes = u32(self.sb, 0x0)
        self.first_data = u32(self.sb, 0x14)
        self.ipg = u32(self.sb, 0x28)
        self.inode_size = u16(self.sb, 0x58) or 128
        self.incompat = u32(self.sb, 0x60)
        self.ro_compat = u32(self.sb, 0x64)
        self.desc_size = u16(self.sb, 0xFE) or (64 if self.incompat & 0x80 else 32)
        self.uuid = self.sb[0x68:0x78]
        self.seed = crc32c(0xFFFFFFFF, self.uuid)
        if self.incompat & INCOMPAT_CSUM_SEED:
            self.seed = u32(self.sb, 0x270)
        self.metadata_csum = bool(self.ro_compat & RO_COMPAT_METADATA_CSUM)
        self.large_dir = bool(self.incompat & INCOMPAT_LARGE_DIR)
        self.gdt = (self.first_data + 1) * self.bs

    def inode_raw(self, ino):
        group = (ino - 1) // self.ipg
        index = (ino - 1) % self.ipg
        desc = self.gdt + group * self.desc_size
        table = u32(self.data, desc + 8)
        if self.desc_size >= 64:
            table |= u32(self.data, desc + 0x28) << 32
        off = table * self.bs + index * self.inode_size
        raw = self.data[off:off + self.inode_size]
        if len(raw) != self.inode_size:
            fail("%s: inode %d outside image" % (self.path, ino))
        return raw

    def extent_map(self, root_area):
        mapping = {}

        def parse(node, depth_expected=None):
            if u16(node, 0) != 0xF30A:
                fail(self.path + ": bad extent magic")
            depth = u16(node, 6)
            entries = u16(node, 2)
            if depth_expected is not None and depth != depth_expected:
                fail(self.path + ": inconsistent extent depth")
            if depth == 0:
                for i in range(entries):
                    off = 12 + 12 * i
                    logical = u32(node, off)
                    length = u16(node, off + 4) & 0x7FFF
                    phys = u32(node, off + 8) | (u16(node, off + 6) << 32)
                    for j in range(length):
                        mapping[logical + j] = phys + j
            else:
                for i in range(entries):
                    off = 12 + 12 * i
                    child = u32(node, off + 4) | (u16(node, off + 8) << 32)
                    parse(self.block(child), depth - 1)

        parse(root_area)
        return mapping

    def block(self, phys):
        off = phys * self.bs
        block = self.data[off:off + self.bs]
        if len(block) != self.bs:
            fail(self.path + ": block %d outside image" % phys)
        return block


def check_clean(path, expected, meta):
    img = Image(path)
    if img.metadata_csum != bool(expected["metadata_csum"]):
        fail("%s: metadata_csum=%d, want %d" % (path, img.metadata_csum, expected["metadata_csum"]))
    if img.large_dir != bool(expected["large_dir"]):
        fail("%s: large_dir=%d, want %d" % (path, img.large_dir, expected["large_dir"]))
    if not img.metadata_csum and (img.ro_compat & RO_COMPAT_GDT_CSUM) == 0:
        fail(path + ": no checksum profile")
    if meta.get("metadata_csum") != str(expected["metadata_csum"]) or meta.get("large_dir") != str(expected["large_dir"]):
        fail(path + ": meta feature flags disagree")
    ino = int(meta["dir_inode"])
    raw = img.inode_raw(ino)
    size = u32(raw, 4) | (u32(raw, 0x6C) << 32)
    flags = u32(raw, 0x20)
    generation = u32(raw, 0x64)
    if size % img.bs != 0 or size == 0:
        fail("%s: directory size %d not block aligned" % (path, size))
    if not (flags & 0x1000) or not (flags & 0x80000):
        fail("%s: directory lacks INDEX/EXTENTS flags (%#x)" % (path, flags))
    mapping = img.extent_map(raw[0x28:0x28 + 60])
    nblocks = size // img.bs
    if len([b for b in mapping if b < nblocks]) != nblocks:
        fail("%s: directory blocks %d not fully mapped" % (path, nblocks))
    seed = crc32c(crc32c(img.seed, struct.pack("<I", ino)), struct.pack("<I", generation))
    root = img.block(mapping[0])
    if root[8:9] != b"." or root[20:22] != b"..":
        fail(path + ": root lacks dot entries")
    if u32(root, 0x18) != 0 or root[0x1D] != 8 or root[0x1F] != 0:
        fail(path + ": bad root info")
    version = root[0x1C]
    if version > 5:
        fail("%s: unsupported hash version %d" % (path, version))
    depth = root[0x1E]
    root_limit = (img.bs - 0x20 - (8 if img.metadata_csum else 0)) // 8
    node_limit = (img.bs - 8 - (8 if img.metadata_csum else 0)) // 8
    leaf_limit = img.bs - (12 if img.metadata_csum else 0)
    if depth != expected["depth"] or depth != int(meta["depth"]):
        fail("%s: depth %d, meta %s, want %d" % (path, depth, meta.get("depth"), expected["depth"]))
    if depth > 1 and not img.large_dir:
        fail(path + ": depth > 1 without large_dir")
    if root_limit != expected["root_limit"] or node_limit != expected["node_limit"] or leaf_limit != expected["leaf_limit"]:
        fail("%s: limit formula mismatch root=%d node=%d leaf=%d" % (path, root_limit, node_limit, leaf_limit))
    for key, value in (("root_limit", root_limit), ("node_limit", node_limit), ("leaf_limit", leaf_limit)):
        if int(meta[key]) != value:
            fail("%s: meta %s=%s, raw %d" % (path, key, meta.get(key), value))
    leaves = []
    seen_blocks = set()
    seen_names = set()

    def check_leaf(logical):
        block = img.block(mapping[logical])
        if logical in seen_blocks:
            fail("%s: duplicate leaf block %d" % (path, logical))
        seen_blocks.add(logical)
        limit = leaf_limit
        if img.metadata_csum:
            tail = img.bs - 12
            if block[tail:tail + 4] != b"\0\0\0\0" or u16(block, tail + 4) != 12 or block[tail + 6] != 0 or block[tail + 7] != 0xDE:
                fail("%s: leaf %d has bad checksum tail" % (path, logical))
            if crc32c(seed, block[:tail]) != u32(block, tail + 8):
                fail("%s: leaf %d checksum mismatch" % (path, logical))
        off = 0
        count = 0
        while off < limit:
            if off + 8 > limit:
                fail("%s: leaf %d truncated header" % (path, logical))
            rec = u16(block, off + 4)
            name_len = block[off + 6]
            if rec < 8 or rec % 4 or off + rec > limit:
                fail("%s: leaf %d bad rec_len %d at %d" % (path, logical, rec, off))
            if u32(block, off) != 0:
                if name_len == 0 or name_len > 255 or off + 8 + name_len > limit:
                    fail("%s: leaf %d bad name_len" % (path, logical))
                name = bytes(block[off + 8:off + 8 + name_len])
                if b"\0" in name or b"/" in name:
                    fail("%s: leaf %d bad name" % (path, logical))
                if name in seen_names:
                    fail("%s: duplicate name %r" % (path, name))
                seen_names.add(name)
                count += 1
            off += rec
        leaves.append(logical)
        return count

    def walk(logical, level):
        block = img.block(mapping[logical])
        if logical in seen_blocks:
            fail("%s: index block %d referenced twice" % (path, logical))
        seen_blocks.add(logical)
        offset = 0x20 if level == 0 else 8
        limit = u16(block, offset)
        count = u16(block, offset + 2)
        want_limit = root_limit if level == 0 else node_limit
        if limit != want_limit or count == 0 or count > limit:
            fail("%s: block %d level %d limit/count %d/%d" % (path, logical, level, limit, count))
        if img.metadata_csum:
            tail = offset + 8 * limit
            crc = crc32c(seed, block[:offset + 8 * count])
            crc = crc32c(crc, block[tail:tail + 4])
            crc = crc32c_zeros(crc, 4)
            if crc != u32(block, tail + 4):
                fail("%s: index block %d checksum mismatch" % (path, logical))
        if level == 0 and count != expected["root_count"]:
            fail("%s: root count %d, want %d" % (path, count, expected["root_count"]))
        if level > 0:
            if u32(block, 0) != 0 or u16(block, 4) != img.bs or block[6] != 0 or block[7] != 0:
                fail("%s: block %d is not an index node" % (path, logical))
        blocks = []
        previous = None
        for j in range(count):
            h = 0 if j == 0 else u32(block, offset + 8 * j)
            child = u32(block, offset + 8 * j + 4)
            if j >= 2 and h < previous:
                fail("%s: hashes out of order in block %d" % (path, logical))
            if j >= 1:
                previous = h
            if child == 0 or child >= nblocks:
                fail("%s: block %d child %d outside directory" % (path, logical, child))
            blocks.append(child)
        if level < depth:
            for child in blocks:
                walk(child, level + 1)
        else:
            for child in blocks:
                check_leaf(child)

    walk(0, 0)
    if len(leaves) == 0 or len(seen_names) < 2:
        fail(path + ": empty synthetic tree")
    print("%s: raw HTree clean: depth=%d root=%d nodes/leaves=%d names=%d" %
          (os.path.basename(path), depth, expected["root_count"], len(seen_blocks), len(seen_names)))


def check_crash(path, expected, meta):
    img = Image(path)
    if img.metadata_csum != bool(expected["metadata_csum"]) or img.large_dir != bool(expected["large_dir"]):
        fail(path + ": crash image feature flags disagree")
    if not (img.incompat & 0x4):
        fail(path + ": raw dirty cut lacks needs_recovery")
    if (u16(img.sb, 0x3A) & 0x1) != 0:
        fail(path + ": raw dirty cut still has the clean state bit")
    if meta.get("state") not in ("old", "new"):
        fail(path + ": crash meta state invalid")
    if int(meta["depth"]) != expected["depth"] or int(meta["root_count"]) != expected["root_count"]:
        fail("%s: crash meta depth/root %s/%s, want %d/%d" %
             (path, meta.get("depth"), meta.get("root_count"), expected["depth"], expected["root_count"]))
    print("%s: raw crash cut dirty profile ok (state=%s depth=%d root=%d)" %
          (os.path.basename(path), meta["state"], expected["depth"], expected["root_count"]))


def main():
    if len(sys.argv) != 2:
        fail("usage: check-large-dir-mutations-raw.py EXPORT_DIR")
    out = sys.argv[1]
    for sub, expected_set, checker in (("clean", CLEAN, "clean"), ("crash", CRASH, "crash")):
        directory = os.path.join(out, sub)
        if not os.path.isdir(directory):
            fail("missing " + directory)
        found = sorted(f[:-4] for f in os.listdir(directory) if f.endswith(".img"))
        if found != sorted(expected_set):
            fail("%s inventory %r, want %r" % (sub, found, sorted(expected_set)))
        for name in sorted(expected_set):
            meta = parse_meta(os.path.join(directory, name + ".meta"))
            img_path = os.path.join(directory, name + ".img")
            manifest_path = os.path.join(directory, name + ".manifest.tsv")
            new_name = meta.get("name", "")
            if not new_name:
                fail(name + ": meta lacks name")
            if checker == "clean":
                check_clean(img_path, expected_set[name], meta)
                check_manifest(manifest_path, new_name, True)
            else:
                check_crash(img_path, expected_set[name], meta)
                check_manifest(manifest_path, new_name, meta["state"] == "new")
    print("check-large-dir-raw: PASS (6 clean + 3 crash raw checks)")


if __name__ == "__main__":
    main()
