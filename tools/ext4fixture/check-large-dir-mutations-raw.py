#!/usr/bin/env python3
"""Independent raw checker for GOOS_EXT4_LARGE_DIR_EXPORT.

Validates sanitized geometry, the clean HTree corpus and, for each crash
image, the raw journal transaction, its descriptor tags and metadata copies,
the home-block checkpoint prefix and the resulting HTree structural
transition. Crash phase and durability evidence are derived from the raw
journal/home bytes and checked against the declared event/fence metadata;
the sidecar state label is never trusted on its own. Pinned e2fsck/debugfs
replay and manifest equality are performed afterwards by the shell checker.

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
_CRASH_COMMON = dict(large_dir=1, metadata_csum=1, root_limit=507, node_limit=510, leaf_limit=4084,
                     old_depth=1, old_root_count=507, new_depth=2, new_root_count=1)
CRASH = {
    "crash-old-precommit": dict(_CRASH_COMMON, state="old", phase="precommit", depth=1, root_count=507),
    "crash-new-committed": dict(_CRASH_COMMON, state="new", phase="durable-committed", depth=2, root_count=1),
    "crash-new-checkpoint": dict(_CRASH_COMMON, state="new", phase="partial-checkpoint", depth=2, root_count=1),
}
CRASH_REQUIRED = (
    "state", "phase", "large_dir", "metadata_csum", "dir_inode", "depth",
    "root_count", "root_limit", "node_limit", "leaf_limit", "name",
    "target_seq", "journal_super_block", "descriptor_count", "descriptor_blocks",
    "metadata_count", "metadata_blocks", "commit_block", "window_start",
    "window_end", "first_flush_event", "commit_event", "second_flush_event",
    "commit_landed_event", "durable_cut_event", "first_home_event", "cut_event",
    "home_blocks_landed",
)
INCOMPAT_LARGE_DIR = 0x4000
INCOMPAT_CSUM_SEED = 0x2000
INCOMPAT_RECOVER = 0x4
INCOMPAT_64BIT = 0x80
RO_COMPAT_METADATA_CSUM = 0x400
RO_COMPAT_GDT_CSUM = 0x10
JBD2_MAGIC = 0xC03B3998
JBD2_DESCRIPTOR = 1
JBD2_COMMIT = 2
JBD2_REVOKE = 5
JBD2_FLAG_ESCAPE = 0x1
JBD2_FLAG_SAME_UUID = 0x2
JBD2_FLAG_LAST_TAG = 0x8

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


def u32be(data, off):
    return struct.unpack_from(">I", data, off)[0]


def u16be(data, off):
    return struct.unpack_from(">H", data, off)[0]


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


def need_int(meta, key, label):
    if key not in meta:
        fail("%s: missing metadata field %s" % (label, key))
    try:
        return int(meta[key], 10)
    except (TypeError, ValueError):
        fail("%s: invalid integer metadata %s=%r" % (label, key, meta.get(key)))


def block_list(text, label, key):
    if text == "":
        fail("%s: empty %s" % (label, key))
    result = []
    for part in text.split(","):
        try:
            value = int(part, 10)
        except ValueError:
            fail("%s: invalid block list %s=%r" % (label, key, text))
        result.append(value)
    return result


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
    def __init__(self, path, data=None, label=None):
        self.path = label or path
        self.data = open(path, "rb").read() if data is None else bytes(data)
        if len(self.data) < 2048:
            fail("%s: truncated image: %d bytes, no ext4 superblock" % (self.path, len(self.data)))
        self.sb = self.data[1024:2048]
        if u16(self.sb, 0x38) != 0xEF53:
            fail(self.path + ": not an ext4 superblock")
        log = u32(self.sb, 0x18)
        if log > 6:
            fail("%s: invalid superblock block-size log %d" % (self.path, log))
        self.bs = 1024 << log
        if self.bs not in (1024, 2048, 4096):
            fail("%s: unsupported block size %d" % (self.path, self.bs))
        self.inodes = u32(self.sb, 0x0)
        self.first_data = u32(self.sb, 0x14)
        self.ipg = u32(self.sb, 0x28)
        self.inode_size = u16(self.sb, 0x58) or 128
        self.incompat = u32(self.sb, 0x60)
        self.ro_compat = u32(self.sb, 0x64)
        self.desc_size = u16(self.sb, 0xFE) or (64 if self.incompat & INCOMPAT_64BIT else 32)
        self.blocks = u32(self.sb, 0x4)
        if self.incompat & INCOMPAT_64BIT:
            self.blocks |= u32(self.sb, 0x150) << 32
        if self.blocks == 0 or self.ipg == 0 or self.inodes == 0:
            fail("%s: inconsistent superblock geometry blocks=%d inodes=%d ipg=%d" %
                 (self.path, self.blocks, self.inodes, self.ipg))
        if self.inode_size < 128 or self.inode_size > self.bs or self.inode_size & (self.inode_size - 1):
            fail("%s: inconsistent inode size %d" % (self.path, self.inode_size))
        if self.desc_size < 32 or self.desc_size > self.bs or self.desc_size & (self.desc_size - 1):
            fail("%s: inconsistent descriptor size %d" % (self.path, self.desc_size))
        need = self.blocks * self.bs
        if len(self.data) % self.bs:
            fail("%s: truncated or misaligned image: %d bytes not a multiple of block size %d" %
                 (self.path, len(self.data), self.bs))
        if len(self.data) < need:
            fail("%s: truncated image: %d bytes, superblock geometry requires %d" %
                 (self.path, len(self.data), need))
        if len(self.data) > need:
            fail("%s: inconsistent image geometry: %d bytes, superblock says %d blocks * %d" %
                 (self.path, len(self.data), self.blocks, self.bs))
        self.uuid = self.sb[0x68:0x78]
        self.seed = crc32c(0xFFFFFFFF, self.uuid)
        if self.incompat & INCOMPAT_CSUM_SEED:
            self.seed = u32(self.sb, 0x270)
        self.metadata_csum = bool(self.ro_compat & RO_COMPAT_METADATA_CSUM)
        self.large_dir = bool(self.incompat & INCOMPAT_LARGE_DIR)
        self.gdt = (self.first_data + 1) * self.bs

    def inode_raw(self, ino):
        if not (1 <= ino <= self.inodes):
            fail("%s: inode %d outside the inode count %d" % (self.path, ino, self.inodes))
        group = (ino - 1) // self.ipg
        index = (ino - 1) % self.ipg
        desc = self.gdt + group * self.desc_size
        if desc < 0 or desc + self.desc_size > len(self.data):
            fail("%s: truncated image: group %d descriptor outside image" % (self.path, group))
        table = u32(self.data, desc + 8)
        if self.desc_size >= 64:
            table |= u32(self.data, desc + 0x28) << 32
        off = table * self.bs + index * self.inode_size
        if table == 0 or index >= self.ipg or off < 0 or off + self.inode_size > len(self.data):
            fail("%s: truncated image: inode %d outside image or invalid inode table" % (self.path, ino))
        return self.data[off:off + self.inode_size]

    def extent_map(self, root_area):
        mapping = {}

        def parse(node, depth_expected=None, seen=None):
            if len(node) < 12 or u16(node, 0) != 0xF30A:
                fail(self.path + ": bad extent magic")
            depth = u16(node, 6)
            entries = u16(node, 2)
            if depth_expected is not None and depth != depth_expected:
                fail(self.path + ": inconsistent extent depth")
            if depth > 5 or entries > (len(node) - 12) // 12:
                fail("%s: inconsistent extent node depth=%d entries=%d" % (self.path, depth, entries))
            if seen is None:
                seen = set()
            if depth == 0:
                for i in range(entries):
                    off = 12 + 12 * i
                    logical = u32(node, off)
                    length = u16(node, off + 4) & 0x7FFF
                    phys = u32(node, off + 8) | (u16(node, off + 6) << 32)
                    if length == 0 or phys + length > self.blocks:
                        fail("%s: inconsistent extent mapping logical=%d length=%d phys=%d" %
                             (self.path, logical, length, phys))
                    for j in range(length):
                        if logical + j in mapping:
                            fail("%s: duplicate extent mapping logical=%d" % (self.path, logical + j))
                        mapping[logical + j] = phys + j
            else:
                for i in range(entries):
                    off = 12 + 12 * i
                    child = u32(node, off + 4) | (u16(node, off + 8) << 32)
                    if child == 0 or child >= self.blocks or child in seen:
                        fail("%s: inconsistent extent child %d" % (self.path, child))
                    seen.add(child)
                    parse(self.block(child), depth - 1, seen)

        parse(root_area)
        return mapping

    def block(self, phys):
        if phys < 0 or phys >= self.blocks:
            fail("%s: block %d outside superblock geometry (%d blocks)" % (self.path, phys, self.blocks))
        off = phys * self.bs
        block = self.data[off:off + self.bs]
        if len(block) != self.bs:
            fail("%s: truncated image: block %d outside file" % (self.path, phys))
        return block


def check_features(img, expected, label):
    if img.metadata_csum != bool(expected["metadata_csum"]):
        fail("%s: metadata_csum=%d, want %d" % (label, img.metadata_csum, expected["metadata_csum"]))
    if img.large_dir != bool(expected["large_dir"]):
        fail("%s: large_dir=%d, want %d" % (label, img.large_dir, expected["large_dir"]))
    if not img.metadata_csum and (img.ro_compat & RO_COMPAT_GDT_CSUM) == 0:
        fail(label + ": no checksum profile")


def check_tree(img, dir_inode, depth, root_count, root_limit, node_limit, leaf_limit, label):
    raw = img.inode_raw(dir_inode)
    size = u32(raw, 4) | (u32(raw, 0x6C) << 32)
    flags = u32(raw, 0x20)
    generation = u32(raw, 0x64)
    if size % img.bs != 0 or size == 0:
        fail("%s: directory size %d not block aligned" % (label, size))
    if not (flags & 0x1000) or not (flags & 0x80000):
        fail("%s: directory lacks INDEX/EXTENTS flags (%#x)" % (label, flags))
    mapping = img.extent_map(raw[0x28:0x68])
    nblocks = size // img.bs
    if len([b for b in mapping if b < nblocks]) != nblocks:
        fail("%s: directory blocks %d not fully mapped" % (label, nblocks))
    seed = crc32c(crc32c(img.seed, struct.pack("<I", dir_inode)), struct.pack("<I", generation))
    root = img.block(mapping[0])
    if root[8:9] != b"." or root[20:22] != b"..":
        fail(label + ": root lacks dot entries")
    if u32(root, 0x18) != 0 or root[0x1D] != 8 or root[0x1F] != 0:
        fail(label + ": bad root info")
    version = root[0x1C]
    if version > 5:
        fail("%s: unsupported hash version %d" % (label, version))
    raw_depth = root[0x1E]
    computed_root = (img.bs - 0x20 - (8 if img.metadata_csum else 0)) // 8
    computed_node = (img.bs - 8 - (8 if img.metadata_csum else 0)) // 8
    computed_leaf = img.bs - (12 if img.metadata_csum else 0)
    if raw_depth != depth:
        fail("%s: depth %d, want %d" % (label, raw_depth, depth))
    if raw_depth > 1 and not img.large_dir:
        fail(label + ": depth > 1 without large_dir")
    if computed_root != root_limit or computed_node != node_limit or computed_leaf != leaf_limit:
        fail("%s: limit formula mismatch root=%d node=%d leaf=%d" % (label, computed_root, computed_node, computed_leaf))
    leaves = []
    seen_blocks = set()
    seen_names = set()

    def check_leaf(logical):
        block = img.block(mapping[logical])
        if logical in seen_blocks:
            fail("%s: duplicate leaf block %d" % (label, logical))
        seen_blocks.add(logical)
        if img.metadata_csum:
            tail = img.bs - 12
            if block[tail:tail + 4] != b"\0\0\0\0" or u16(block, tail + 4) != 12 or block[tail + 6] != 0 or block[tail + 7] != 0xDE:
                fail("%s: leaf %d has bad checksum tail" % (label, logical))
            if crc32c(seed, block[:tail]) != u32(block, tail + 8):
                fail("%s: leaf %d checksum mismatch" % (label, logical))
        off = 0
        count = 0
        while off < leaf_limit:
            if off + 8 > leaf_limit:
                fail("%s: leaf %d truncated header" % (label, logical))
            rec = u16(block, off + 4)
            name_len = block[off + 6]
            if rec < 8 or rec % 4 or off + rec > leaf_limit:
                fail("%s: leaf %d bad rec_len %d at %d" % (label, logical, rec, off))
            if u32(block, off) != 0:
                if name_len == 0 or name_len > 255 or off + 8 + name_len > leaf_limit:
                    fail("%s: leaf %d bad name_len" % (label, logical))
                name = bytes(block[off + 8:off + 8 + name_len])
                if b"\0" in name or b"/" in name:
                    fail("%s: leaf %d bad name" % (label, logical))
                if name in seen_names:
                    fail("%s: duplicate name %r" % (label, name))
                seen_names.add(name)
                count += 1
            off += rec
        leaves.append(logical)
        return count

    def walk(logical, level):
        block = img.block(mapping[logical])
        if logical in seen_blocks:
            fail("%s: index block %d referenced twice" % (label, logical))
        seen_blocks.add(logical)
        offset = 0x20 if level == 0 else 8
        limit = u16(block, offset)
        count = u16(block, offset + 2)
        want_limit = root_limit if level == 0 else node_limit
        if limit != want_limit or count == 0 or count > limit:
            fail("%s: block %d level %d limit/count %d/%d" % (label, logical, level, limit, count))
        if img.metadata_csum:
            tail = offset + 8 * limit
            crc = crc32c(seed, block[:offset + 8 * count])
            crc = crc32c(crc, block[tail:tail + 4])
            crc = crc32c_zeros(crc, 4)
            if crc != u32(block, tail + 4):
                fail("%s: index block %d checksum mismatch" % (label, logical))
        if level == 0 and count != root_count:
            fail("%s: root count %d, want %d" % (label, count, root_count))
        if level > 0:
            if u32(block, 0) != 0 or u16(block, 4) != img.bs or block[6] != 0 or block[7] != 0:
                fail("%s: block %d is not an index node" % (label, logical))
        blocks = []
        previous = None
        for j in range(count):
            h = 0 if j == 0 else u32(block, offset + 8 * j)
            child = u32(block, offset + 8 * j + 4)
            if j >= 2 and h < previous:
                fail("%s: hashes out of order in block %d" % (label, logical))
            if j >= 1:
                previous = h
            if child == 0 or child >= nblocks:
                fail("%s: block %d child %d outside directory" % (label, logical, child))
            blocks.append(child)
        if level < raw_depth:
            for child in blocks:
                walk(child, level + 1)
        else:
            for child in blocks:
                check_leaf(child)

    walk(0, 0)
    if len(leaves) == 0 or len(seen_names) < 2:
        fail(label + ": empty synthetic tree")
    return seen_names


def check_clean(path, expected, meta):
    img = Image(path)
    check_features(img, expected, path)
    if meta.get("metadata_csum") != str(expected["metadata_csum"]) or meta.get("large_dir") != str(expected["large_dir"]):
        fail(path + ": meta feature flags disagree")
    for key in ("large_dir", "metadata_csum", "dir_inode", "depth", "root_count", "root_limit", "node_limit", "leaf_limit", "name"):
        if key not in meta:
            fail("%s: missing metadata field %s" % (path, key))
    if need_int(meta, "depth", path) != expected["depth"]:
        fail("%s: meta depth %s, want %d" % (path, meta.get("depth"), expected["depth"]))
    for key in ("root_limit", "node_limit", "leaf_limit"):
        if need_int(meta, key, path) != expected[key]:
            fail("%s: meta %s=%s, raw %d" % (path, key, meta.get(key), expected[key]))
    names = check_tree(img, need_int(meta, "dir_inode", path), expected["depth"], expected["root_count"],
                       expected["root_limit"], expected["node_limit"], expected["leaf_limit"], path)
    print("%s: raw HTree clean: depth=%d root=%d names=%d" %
          (os.path.basename(path), expected["depth"], expected["root_count"], len(names)))


class Journal:
    def __init__(self, img):
        self.img = img
        ino = u32(img.sb, 0xE0)
        if ino == 0:
            fail(img.path + ": no journal inode")
        raw = img.inode_raw(ino)
        if u16(raw, 0) & 0xF000 != 0x8000:
            fail(img.path + ": journal inode is not a regular file")
        if not (u32(raw, 0x20) & 0x80000):
            fail(img.path + ": journal inode lacks extents")
        inode_size = u32(raw, 4) | (u32(raw, 0x6C) << 32)
        jmap = img.extent_map(raw[0x28:0x68])
        if 0 not in jmap:
            fail(img.path + ": journal superblock is not mapped")
        self.super_block = jmap[0]
        js = img.block(self.super_block)
        if u32be(js, 0) != JBD2_MAGIC or u32be(js, 4) not in (3, 4):
            fail(img.path + ": bad journal superblock header")
        if u32be(js, 4) != 4:
            fail(img.path + ": unsupported journal superblock version")
        if u32be(js, 0xC) != img.bs:
            fail(img.path + ": journal block size differs from filesystem geometry")
        self.first = u32be(js, 0x14)
        self.maxlen = u32be(js, 0x10)
        self.sequence = u32be(js, 0x18)
        self.start = u32be(js, 0x1C)
        self.compat = u32be(js, 0x24)
        self.incompat = u32be(js, 0x28)
        self.ro_compat = u32be(js, 0x2C)
        errno = u32be(js, 0x20)
        if errno != 0:
            fail(img.path + ": journal recorded an abort")
        if self.compat != 0 or self.ro_compat != 0:
            fail(img.path + ": unsupported journal compat/read-only features")
        if self.incompat & ~(0x1 | 0x2 | 0x8 | 0x10):
            fail("%s: unsupported journal incompat features %#x" % (img.path, self.incompat))
        if self.incompat & 0x8 and self.incompat & 0x10:
            fail(img.path + ": journal claims both checksum v2 and v3")
        self.csum = 3 if self.incompat & 0x10 else (2 if self.incompat & 0x8 else 0)
        if self.csum:
            if js[0x50] != 4:
                fail(img.path + ": unknown journal checksum algorithm")
            crc = crc32c(0xFFFFFFFF, js[:0xFC])
            crc = crc32c_zeros(crc, 4)
            crc = crc32c(crc, js[0x100:1024])
            if crc != u32be(js, 0xFC):
                fail(img.path + ": journal superblock checksum mismatch")
            self.seed = crc32c(0xFFFFFFFF, js[0x30:0x40])
        else:
            self.seed = 0
        if self.first == 0 or self.first >= self.maxlen or self.maxlen * img.bs > inode_size:
            fail(img.path + ": inconsistent journal geometry")
        if self.start != 0 and (self.start < self.first or self.start >= self.maxlen):
            fail(img.path + ": journal start outside its geometry")
        self.is64 = bool(self.incompat & 0x2)
        if self.csum == 3:
            self.tag_bytes = 16
        elif self.csum == 2 and self.is64:
            self.tag_bytes = 14
        elif self.csum == 2:
            self.tag_bytes = 10
        elif self.is64:
            self.tag_bytes = 12
        else:
            self.tag_bytes = 8
        self.tail_bytes = 4 if self.csum else 0
        for pos in range(self.first, self.maxlen):
            if pos not in jmap:
                fail("%s: inconsistent journal geometry: log block %d is not mapped" % (img.path, pos))
            if jmap[pos] >= img.blocks:
                fail("%s: journal log block %d maps outside the filesystem" % (img.path, pos))
        self.jmap = jmap

    def block(self, pos):
        if pos not in self.jmap:
            fail(self.img.path + ": journal block outside mapped log")
        return self.img.block(self.jmap[pos])

    def next(self, pos):
        pos += 1
        return self.first if pos >= self.maxlen else pos

    def _checksum(self, block, zero_offset):
        crc = crc32c(self.seed, block[:zero_offset])
        crc = crc32c_zeros(crc, 4)
        crc = crc32c(crc, block[zero_offset + 4:])
        return crc

    def tail_ok(self, block):
        if self.csum == 0:
            return True
        offset = len(block) - self.tail_bytes
        return self._checksum(block, offset) == u32be(block, offset)

    def commit_ok(self, block):
        if self.csum == 0:
            return True
        return self._checksum(block, 0x10) == u32be(block, 0x10)

    def tag_ok(self, seq, checksum, raw_copy):
        if self.csum == 0:
            return True
        crc = crc32c(self.seed, struct.pack(">I", seq))
        crc = crc32c(crc, raw_copy)
        if self.csum == 3:
            return crc == checksum
        return (crc & 0xFFFF) == checksum

    def decode_tags(self, block):
        off = 12
        tags = []
        last = False
        limit = len(block) - self.tail_bytes
        while off + self.tag_bytes <= limit:
            if self.csum == 3:
                low = u32be(block, off)
                flags = u32be(block, off + 4)
                high = u32be(block, off + 8)
                checksum = u32be(block, off + 12)
                blockno = low | (high << 32)
            elif self.csum == 2:
                low = u32be(block, off)
                checksum = u16be(block, off + 4)
                flags = u16be(block, off + 6)
                high = u32be(block, off + 8) if self.is64 else 0
                blockno = low | (high << 32)
            else:
                blockno = u32be(block, off)
                flags = u16be(block, off + 6)
                high = (u32be(block, off + 8) << 32) if self.is64 else 0
                blockno |= high
                checksum = 0
            tags.append((blockno, flags, checksum))
            off += self.tag_bytes
            if not (flags & JBD2_FLAG_SAME_UUID):
                off += 16
            if off > limit:
                fail(self.img.path + ": truncated journal descriptor tag")
            if flags & JBD2_FLAG_LAST_TAG:
                last = True
                break
        if not last or not tags:
            fail(self.img.path + ": journal descriptor has no last tag")
        return tags

    def scan(self):
        if self.start == 0:
            return []
        transactions = []
        current = None
        pos = self.start
        seq = self.sequence
        steps = 0
        size = self.maxlen - self.first
        journal_blocks = set(self.jmap.values())
        while steps < size:
            block = self.block(pos)
            if u32be(block, 0) != JBD2_MAGIC or u32be(block, 8) != seq:
                break
            typ = u32be(block, 4)
            if typ == JBD2_DESCRIPTOR:
                if not self.tail_ok(block):
                    break
                if current is None:
                    current = {"seq": seq, "descriptors": [], "copies": [], "commit": None, "revokes": 0}
                tags = self.decode_tags(block)
                current["descriptors"].append((self.jmap[pos], tags))
                pos = self.next(pos)
                steps += 1
                for blockno, flags, checksum in tags:
                    if blockno >= self.img.blocks or blockno in journal_blocks:
                        fail("%s: journal tag targets illegal block %d" % (self.img.path, blockno))
                    if steps >= size:
                        fail(self.img.path + ": truncated journal transaction copies")
                    copy = self.block(pos)
                    if not self.tag_ok(seq, checksum, copy):
                        fail("%s: journal tag checksum mismatch for block %d sequence %d" %
                             (self.img.path, blockno, seq))
                    current["copies"].append((blockno, flags, copy))
                    pos = self.next(pos)
                    steps += 1
                continue
            if typ == JBD2_REVOKE:
                if not self.tail_ok(block):
                    break
                if current is None:
                    current = {"seq": seq, "descriptors": [], "copies": [], "commit": None, "revokes": 0}
                current["revokes"] += 1
                pos = self.next(pos)
                steps += 1
                continue
            if typ == JBD2_COMMIT:
                if not self.commit_ok(block):
                    break
                if current is None:
                    current = {"seq": seq, "descriptors": [], "copies": [], "commit": None, "revokes": 0}
                if not current["descriptors"]:
                    fail("%s: journal commit sequence %d has no descriptor" % (self.img.path, seq))
                current["commit"] = self.jmap[pos]
                transactions.append(current)
                current = None
                pos = self.next(pos)
                steps += 1
                seq += 1
                continue
            break
        if current is not None and current["descriptors"]:
            transactions.append(current)
        return transactions


def check_crash(path, expected, meta):
    img = Image(path)
    for key in CRASH_REQUIRED:
        if key not in meta:
            fail("%s: missing durability evidence: %s" % (path, key))
    check_features(img, expected, path)
    if meta.get("state") != expected["state"]:
        fail("%s: meta state %r, want %r" % (path, meta.get("state"), expected["state"]))
    if meta.get("phase") != expected["phase"]:
        fail("%s: meta phase %r, want %r" % (path, meta.get("phase"), expected["phase"]))
    if not (img.incompat & INCOMPAT_RECOVER):
        fail(path + ": raw crash cut lacks needs_recovery")
    if (u16(img.sb, 0x3A) & 0x1) != 0:
        fail(path + ": raw dirty cut still has the clean state bit")
    if need_int(meta, "depth", path) != expected["depth"] or need_int(meta, "root_count", path) != expected["root_count"]:
        fail("%s: meta depth/root %s/%s, want %d/%d" %
             (path, meta.get("depth"), meta.get("root_count"), expected["depth"], expected["root_count"]))
    for key in ("root_limit", "node_limit", "leaf_limit"):
        if need_int(meta, key, path) != expected[key]:
            fail("%s: meta %s=%s, want %d" % (path, key, meta.get(key), expected[key]))
    journal = Journal(img)
    if journal.start == 0:
        fail(path + ": active target journal is missing (raw s_start=0)")
    if need_int(meta, "journal_super_block", path) != journal.super_block:
        fail("%s: journal super block metadata disagrees with raw %d" % (path, journal.super_block))
    transactions = journal.scan()
    if not transactions:
        fail(path + ": raw journal has no target transaction descriptors")
    target = transactions[-1]
    target_seq = need_int(meta, "target_seq", path)
    if target["seq"] != target_seq:
        fail("%s: target sequence %d in meta, raw target journal sequence %d" % (path, target_seq, target["seq"]))
    raw_desc = [d[0] for d in target["descriptors"]]
    if need_int(meta, "descriptor_count", path) != len(raw_desc):
        fail("%s: target sequence descriptor count %d, meta %s" % (path, len(raw_desc), meta.get("descriptor_count")))
    if block_list(meta.get("descriptor_blocks", ""), path, "descriptor_blocks") != raw_desc:
        fail("%s: target sequence descriptor blocks %r, meta %r" % (path, raw_desc, meta.get("descriptor_blocks")))
    copy_map = {}
    raw_meta_blocks = []
    for blockno, flags, rawcopy in target["copies"]:
        if blockno in copy_map:
            fail("%s: target sequence copies block %d more than once" % (path, blockno))
        data = bytearray(rawcopy)
        if flags & JBD2_FLAG_ESCAPE:
            data[0:4] = struct.pack(">I", JBD2_MAGIC)
        copy_map[blockno] = bytes(data)
        raw_meta_blocks.append(blockno)
    if need_int(meta, "metadata_count", path) != len(raw_meta_blocks):
        fail("%s: target sequence metadata count %d, meta %s" % (path, len(raw_meta_blocks), meta.get("metadata_count")))
    if block_list(meta.get("metadata_blocks", ""), path, "metadata_blocks") != raw_meta_blocks:
        fail("%s: target sequence metadata blocks %r, meta %r" % (path, raw_meta_blocks, meta.get("metadata_blocks")))
    committed = target["commit"] is not None
    if committed and target["commit"] != need_int(meta, "commit_block", path):
        fail("%s: target sequence commit block %d, meta %s" % (path, target["commit"], meta.get("commit_block")))
    landed = 0
    for blockno in raw_meta_blocks:
        if img.block(blockno) == copy_map[blockno]:
            landed += 1
    total = len(raw_meta_blocks)
    if landed != need_int(meta, "home_blocks_landed", path):
        fail("%s: raw home checkpoint landed=%d, meta %s" % (path, landed, meta.get("home_blocks_landed")))
    if not committed:
        raw_state = "old"
        raw_phase = "precommit" if landed == 0 else "uncommitted-home-changed"
    else:
        raw_state = "new"
        if landed == 0:
            raw_phase = "durable-committed"
        elif landed < total:
            raw_phase = "partial-checkpoint"
        else:
            raw_phase = "checkpointed"
    if raw_phase != expected["phase"]:
        fail("%s: raw phase %s, want %s (target seq=%d committed=%s landed=%d/%d)" %
             (path, raw_phase, expected["phase"], target["seq"], committed, landed, total))
    if raw_state != expected["state"]:
        fail("%s: raw state %s, want %s (target seq=%d committed=%s landed=%d/%d)" %
             (path, raw_state, expected["state"], target["seq"], committed, landed, total))
    keys = ("window_start", "window_end", "first_flush_event", "commit_event", "second_flush_event",
            "commit_landed_event", "durable_cut_event", "first_home_event", "cut_event")
    ev = {key: need_int(meta, key, path) for key in keys}
    if not (ev["window_start"] < ev["first_flush_event"] < ev["commit_event"] < ev["second_flush_event"] < ev["window_end"]):
        fail("%s: inconsistent commit fence order in metadata: %r" % (path, ev))
    if ev["commit_landed_event"] != ev["commit_event"] + 1:
        fail("%s: inconsistent commit_landed_event: %r" % (path, ev))
    if ev["durable_cut_event"] != ev["second_flush_event"] + 1:
        fail("%s: inconsistent durability evidence: durable_cut_event=%d, second_flush_event=%d" %
             (path, ev["durable_cut_event"], ev["second_flush_event"]))
    if ev["first_home_event"] != ev["durable_cut_event"]:
        fail("%s: inconsistent checkpoint evidence: first_home_event=%d, durable_cut_event=%d" %
             (path, ev["first_home_event"], ev["durable_cut_event"]))
    if ev["window_end"] != ev["first_home_event"] + total:
        fail("%s: inconsistent checkpoint window: end=%d first_home=%d metadata=%d" %
             (path, ev["window_end"], ev["first_home_event"], total))
    cut = ev["cut_event"]
    if expected["phase"] in ("durable-committed", "partial-checkpoint") and cut < ev["durable_cut_event"]:
        fail("%s: pre-fence cut_event %d is not proven durable after the second flush at %d" %
             (path, cut, ev["durable_cut_event"]))
    if expected["phase"] == "precommit":
        if cut != ev["commit_event"]:
            fail("%s: precommit cut_event %d is not the commit-block event %d" % (path, cut, ev["commit_event"]))
    elif expected["phase"] == "durable-committed":
        if cut != ev["durable_cut_event"] or cut != ev["first_home_event"]:
            fail("%s: durable cut_event %d is not the post-second-fence cut %d" %
                 (path, cut, ev["durable_cut_event"]))
    elif expected["phase"] == "partial-checkpoint":
        if not (ev["first_home_event"] < cut < ev["window_end"]):
            fail("%s: partial-checkpoint cut_event %d is outside (%d,%d)" %
                 (path, cut, ev["first_home_event"], ev["window_end"]))
    dir_inode = need_int(meta, "dir_inode", path)
    new_name = meta.get("name", "").encode("utf-8", "surrogateescape")
    if not new_name:
        fail(path + ": meta lacks name")
    if landed == 0:
        old_names = check_tree(img, dir_inode, expected["old_depth"], expected["old_root_count"],
                               expected["root_limit"], expected["node_limit"], expected["leaf_limit"], path + " raw home old tree")
        if new_name in old_names:
            fail("%s: raw old home tree already contains new name %s" % (path, new_name.decode("utf-8", "replace")))
    if committed:
        overlay = bytearray(img.data)
        for blockno in raw_meta_blocks:
            overlay[blockno * img.bs:(blockno + 1) * img.bs] = copy_map[blockno]
        new_img = Image(path, data=overlay, label=path + " committed-view")
        check_features(new_img, expected, new_img.path)
        new_names = check_tree(new_img, dir_inode, expected["new_depth"], expected["new_root_count"],
                               expected["root_limit"], expected["node_limit"], expected["leaf_limit"], new_img.path)
        if new_name not in new_names:
            fail("%s: committed-view HTree lacks new name %s" % (path, new_name.decode("utf-8", "replace")))
    print("%s: raw crash phase=%s state=%s depth=%d root=%d target_seq=%d descriptors=%d metadata=%d landed=%d/%d" %
          (os.path.basename(path), raw_phase, raw_state, expected["depth"], expected["root_count"],
           target["seq"], len(raw_desc), total, landed, total))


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
