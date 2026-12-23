package ext4

import (
	"bytes"
	"testing"
)

func xattrReviewBlockHeaderHash(data []byte, offsets ...int) uint32 {
	hashes := make([]uint32, len(offsets))
	for index, offset := range offsets {
		hashes[index] = le32(data, offset+12)
	}
	return xattrBlockHash(hashes)
}

func xattrReviewLegacySignedHash(name []byte, value []byte) uint32 {
	var hash uint32
	for _, char := range name {
		hash = (hash << 5) ^ (hash >> 27) ^ uint32(int32(int8(char)))
	}
	for at := 0; at < len(value); at += 4 {
		word := uint32(value[at])
		if at+1 < len(value) {
			word |= uint32(value[at+1]) << 8
		}
		if at+2 < len(value) {
			word |= uint32(value[at+2]) << 16
		}
		if at+3 < len(value) {
			word |= uint32(value[at+3]) << 24
		}
		hash = (hash << 16) ^ (hash >> 16) ^ word
	}
	return hash
}

// xattrReviewExpectCorrupt checks every public read and mutation path, the
// volume checker, and the release/drop path against a damaged attribute
// structure with valid metadata checksums.
func xattrReviewExpectCorrupt(t *testing.T, device *scratchDevice) {
	t.Helper()
	if err := verifyVolume(device); err == nil {
		t.Fatal("verifyVolume accepted corrupt attributes")
	}
	ro, err := Mount(device, Options{})
	if err != nil {
		t.Fatalf("read-only mount of corrupt image: %v", err)
	}
	inode := resolve(t, ro, "/victim")
	if _, err := ro.XattrList(inode); KindOf(err) != KindCorrupt {
		t.Fatalf("XattrList: got %v, want corrupt", err)
	}
	for _, full := range []string{"user.big1", "user.dupe"} {
		if _, err := ro.XattrGet(inode, xattrMustName(t, full)); KindOf(err) != KindCorrupt {
			t.Fatalf("XattrGet(%s): got %v, want corrupt", full, err)
		}
	}
	if _, err := ro.Xattrs(inode); KindOf(err) != KindCorrupt {
		t.Fatalf("Xattrs: got %v, want corrupt", err)
	}

	rwDevice := &scratchDevice{data: append([]byte(nil), device.data...)}
	fs, err := mountScratch(rwDevice, testClock())
	if err != nil {
		t.Fatalf("writable mount of corrupt image: %v", err)
	}
	live := resolve(t, fs, "/victim")
	before := xattrReload(t, fs, live)
	saved := append([]byte(nil), rwDevice.data...)
	operations := []struct {
		name string
		run  func() error
	}{
		{"set new", func() error {
			return fs.XattrSet(live, xattrMustName(t, "user.other"), []byte("value"), 0)
		}},
		{"set same", func() error {
			return fs.XattrSet(live, xattrMustName(t, "user.big1"), bytes.Repeat([]byte{'a'}, 300), 0)
		}},
		{"set replace", func() error {
			return fs.XattrSet(live, xattrMustName(t, "user.big1"), []byte("replacement"), XattrReplace)
		}},
		{"set create", func() error {
			return fs.XattrSet(live, xattrMustName(t, "user.big2"), []byte("created"), XattrCreate)
		}},
		{"remove", func() error {
			return fs.XattrRemove(live, xattrMustName(t, "user.big1"))
		}},
	}
	for _, operation := range operations {
		if err := operation.run(); KindOf(err) != KindCorrupt {
			t.Fatalf("%s: got %v, want corrupt", operation.name, err)
		}
		if fs.Pending() {
			t.Fatalf("%s left pending state", operation.name)
		}
		if !bytes.Equal(rwDevice.data, saved) {
			t.Fatalf("%s wrote the device", operation.name)
		}
	}
	if err := fs.mutate(func() error {
		matched, err := fs.liveMatch(live)
		if err != nil {
			return err
		}
		if _, err := fs.reserve(xattrReserve, 0); err != nil {
			return err
		}
		return fs.dropXattrBlock(matched)
	}); KindOf(err) != KindCorrupt {
		t.Fatalf("dropXattrBlock: got %v, want corrupt", err)
	}
	if fs.Pending() || !bytes.Equal(rwDevice.data, saved) {
		t.Fatal("corrupt dropXattrBlock changed state")
	}
	if err := fs.Unlink(root(t, fs), []byte("victim")); KindOf(err) != KindCorrupt {
		t.Fatalf("Unlink: got %v, want corrupt", err)
	}
	if fs.Pending() || !bytes.Equal(rwDevice.data, saved) {
		t.Fatal("corrupt Unlink changed state")
	}
	if _, _, err := fs.Lookup(root(t, fs), []byte("victim")); err != nil {
		t.Fatalf("failed Unlink removed victim: %v", err)
	}
	after, err := fs.Inode(live.Number)
	if err != nil {
		t.Fatalf("reload victim: %v", err)
	}
	if after.Change != before.Change || after.FileACL != before.FileACL || after.Blocks512 != before.Blocks512 ||
		!bytes.Equal(after.raw, before.raw) {
		t.Fatal("failed corrupt mutation changed the inode")
	}
}

func TestXattrValidationCorruptFailsClosed(t *testing.T) {
	fixture := newXattrCorruptFixture(t)
	for _, tc := range []struct {
		name string
		edit func(*testing.T, *xattrCorruptFixture, *scratchDevice)
	}{
		{"unordered-external", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) {
				var first [20]byte
				copy(first[:], data[32:52])
				copy(data[32:52], data[52:72])
				copy(data[52:72], first[:])
				putLE32(data[0x0c:], xattrReviewBlockHeaderHash(data, 32, 52))
			})
		}},
		{"invalid-entry-hash", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) {
				bad := le32(data, 32+12) ^ 0x80000000
				if bad == 0 {
					bad = 1
				}
				putLE32(data[32+12:], bad)
				putLE32(data[0x0c:], xattrReviewBlockHeaderHash(data, 32, 52))
			})
		}},
		{"zero-entry-hash", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) {
				putLE32(data[32+12:], 0)
				putLE32(data[0x0c:], xattrReviewBlockHeaderHash(data, 32, 52))
			})
		}},
		{"mismatched-header-hash", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) {
				bad := xattrReviewBlockHeaderHash(data, 32, 52) + 1
				if bad == 0 {
					bad = 1
				}
				putLE32(data[0x0c:], bad)
			})
		}},
		{"nonzero-body-hash", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editInode(t, d, func(raw []byte) {
				putLE32(raw[f.bodyStart+4+12:], 0x12345678)
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			device := fixture.device()
			tc.edit(t, fixture, device)
			xattrReviewExpectCorrupt(t, device)
		})
	}
}

func TestXattrValidationZeroHeaderHashAccepted(t *testing.T) {
	fixture := newXattrCorruptFixture(t)
	device := fixture.device()
	fixture.editBlock(t, device, func(data []byte) { putLE32(data[0x0c:], 0) })
	if err := verifyVolume(device); err != nil {
		t.Fatalf("verifyVolume: %v", err)
	}
	ro, err := Mount(device, Options{})
	if err != nil {
		t.Fatal(err)
	}
	inode := resolve(t, ro, "/victim")
	names, err := ro.XattrList(inode)
	if err != nil || len(names) != 3 {
		t.Fatalf("XattrList: %+v %v", names, err)
	}
	big1 := bytes.Repeat([]byte{'a'}, 300)
	big2 := bytes.Repeat([]byte{'b'}, 400)
	if got, err := ro.XattrGet(inode, xattrMustName(t, "user.big1")); err != nil || !bytes.Equal(got, big1) {
		t.Fatalf("XattrGet big1: %d %v", len(got), err)
	}
	if got, err := ro.XattrGet(inode, xattrMustName(t, "user.big2")); err != nil || !bytes.Equal(got, big2) {
		t.Fatalf("XattrGet big2: %d %v", len(got), err)
	}
	if legacy, err := ro.Xattrs(inode); err != nil || len(legacy) != 3 {
		t.Fatalf("Xattrs: %d %v", len(legacy), err)
	}

	rwDevice := &scratchDevice{data: append([]byte(nil), device.data...)}
	fs, err := mountScratch(rwDevice, testClock())
	if err != nil {
		t.Fatal(err)
	}
	live := resolve(t, fs, "/victim")
	newValue := bytes.Repeat([]byte{'n'}, 320)
	if err := fs.XattrSet(live, xattrMustName(t, "user.big1"), newValue, 0); err != nil {
		t.Fatalf("set with zero h_hash: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	current := xattrReload(t, fs, live)
	if current.FileACL == 0 {
		t.Fatal("mutation dropped the external block")
	}
	blockData := xattrReadBlock(t, rwDevice, current.FileACL, int(fs.blockSize))
	raw := xattrParseRawArea(t, blockData[xattrBlockHeader:], blockData, xattrBlockHeader)
	hashes := make([]uint32, len(raw))
	for index := range raw {
		hashes[index] = xattrEntryHash(raw[index].suffix, raw[index].value)
		if raw[index].hash != hashes[index] {
			t.Fatalf("rewritten entry %d hash=%08x, want %08x", index, raw[index].hash, hashes[index])
		}
	}
	if got, want := le32(blockData, 0x0c), xattrBlockHash(hashes); got != want {
		t.Fatalf("rewritten header hash=%08x, want %08x", got, want)
	}
	if err := verifyVolume(rwDevice); err != nil {
		t.Fatalf("verifyVolume after mutation: %v", err)
	}
	checkVolume(t, rwDevice)
}

func TestXattrValidationSignedLegacyHashAccepted(t *testing.T) {
	fixture := newXattrCorruptFixture(t)
	device := fixture.device()
	fixture.editBlock(t, device, func(data []byte) {
		data[52+xattrEntryHeader] = 0x80
		suffix := append([]byte(nil), data[52+xattrEntryHeader:52+xattrEntryHeader+4]...)
		value := append([]byte(nil), data[3396:3796]...)
		signed := xattrReviewLegacySignedHash(suffix, value)
		if signed == xattrEntryHash(suffix, value) {
			t.Fatal("signed and unsigned legacy test hashes are equal")
		}
		putLE32(data[52+12:], signed)
		putLE32(data[0x0c:], xattrReviewBlockHeaderHash(data, 32, 52))
	})
	blockData := xattrReadBlock(t, device, fixture.block, fixture.blockSize)
	suffix := append([]byte(nil), blockData[52+xattrEntryHeader:52+xattrEntryHeader+4]...)
	value := append([]byte(nil), blockData[3396:3796]...)
	if got, want := xattrEntryHashSigned(suffix, value), xattrReviewLegacySignedHash(suffix, value); got != want {
		t.Fatalf("xattrEntryHashSigned=%08x, want %08x", got, want)
	}
	if got, want := le32(blockData, 52+12), xattrReviewLegacySignedHash(suffix, value); got != want {
		t.Fatalf("fixture stored signed hash=%08x, want %08x", got, want)
	}
	if err := verifyVolume(device); err != nil {
		t.Fatalf("verifyVolume rejected signed legacy hash: %v", err)
	}
	checkVolume(t, device)

	ro, err := Mount(&scratchDevice{data: append([]byte(nil), device.data...)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	roInode := resolve(t, ro, "/victim")
	names, err := ro.XattrList(roInode)
	if err != nil || len(names) != 3 {
		t.Fatalf("XattrList: %+v %v", names, err)
	}
	name := XattrName{Index: 1, Suffix: suffix}
	if got, err := ro.XattrGet(roInode, name); err != nil || !bytes.Equal(got, value) {
		t.Fatalf("XattrGet signed entry: %d %v", len(got), err)
	}
	if legacy, err := ro.Xattrs(roInode); err != nil || len(legacy) != 3 {
		t.Fatalf("Xattrs signed entry: %d %v", len(legacy), err)
	}

	rwDevice := &scratchDevice{data: append([]byte(nil), device.data...)}
	fs, err := mountScratch(rwDevice, testClock())
	if err != nil {
		t.Fatal(err)
	}
	live := resolve(t, fs, "/victim")
	newValue := bytes.Repeat([]byte{'n'}, 420)
	if err := fs.XattrSet(live, name, newValue, 0); err != nil {
		t.Fatalf("set on signed legacy block: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	current := xattrReload(t, fs, live)
	if current.FileACL == 0 {
		t.Fatal("mutation dropped the external block")
	}
	rewritten := xattrReadBlock(t, rwDevice, current.FileACL, int(fs.blockSize))
	raw := xattrParseRawArea(t, rewritten[xattrBlockHeader:], rewritten, xattrBlockHeader)
	if len(raw) != 2 || string(raw[0].suffix) != "big1" || !bytes.Equal(raw[1].suffix, suffix) ||
		!bytes.Equal(raw[1].value, newValue) {
		t.Fatalf("rewritten entries: %+v", raw)
	}
	unsigned := xattrEntryHash(raw[1].suffix, raw[1].value)
	signed := xattrEntryHashSigned(raw[1].suffix, raw[1].value)
	if unsigned == signed || raw[1].hash != unsigned {
		t.Fatalf("rewritten signed entry hash=%08x, want unsigned %08x (legacy %08x)", raw[1].hash, unsigned, signed)
	}
	hashes := []uint32{raw[0].hash, raw[1].hash}
	if got, want := le32(rewritten, 0x0c), xattrBlockHash(hashes); got != want {
		t.Fatalf("rewritten header hash=%08x, want %08x", got, want)
	}
	if fs.xattrBlockChecksum(current.FileACL, rewritten) != le32(rewritten, 0x10) {
		t.Fatal("rewritten block checksum mismatch")
	}
	if err := verifyVolume(rwDevice); err != nil {
		t.Fatalf("verifyVolume after mutation: %v", err)
	}
	checkVolume(t, rwDevice)
}

func TestXattrValidationUnalignedOffsetsAccepted(t *testing.T) {
	fixture := newXattrCorruptFixture(t)
	device := fixture.device()
	fixture.editBlock(t, device, func(data []byte) {
		copy(data[3395:3795], data[3396:3796])
		data[3795] = 0
		putLE16(data[52+2:], 3395)
	})
	bodyStart := fixture.bodyStart
	fixture.editInode(t, device, func(raw []byte) {
		base := raw[bodyStart+4:]
		copy(base[87:91], base[88:92])
		base[91] = 0
		putLE16(raw[bodyStart+4+2:], 87)
	})
	blockData := xattrReadBlock(t, device, fixture.block, fixture.blockSize)
	if got := int(le16(blockData, 52+2)); got != 3395 {
		t.Fatalf("fixture external value offset=%d, want 3395", got)
	}
	inodeRaw := xattrReadRaw(t, device, uint64(fixture.inodeOffset), fixture.inodeSize)
	if got := int(le16(inodeRaw, fixture.bodyStart+4+2)); got != 87 {
		t.Fatalf("fixture body value offset=%d, want 87", got)
	}
	if err := verifyVolume(device); err != nil {
		t.Fatalf("verifyVolume rejected unaligned offsets: %v", err)
	}
	checkVolume(t, device)

	ro, err := Mount(&scratchDevice{data: append([]byte(nil), device.data...)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	roInode := resolve(t, ro, "/victim")
	names, err := ro.XattrList(roInode)
	if err != nil || len(names) != 3 {
		t.Fatalf("XattrList: %+v %v", names, err)
	}
	for _, pair := range []struct {
		full  string
		value []byte
	}{
		{"user.dupe", []byte("body")},
		{"user.big1", bytes.Repeat([]byte{'a'}, 300)},
		{"user.big2", bytes.Repeat([]byte{'b'}, 400)},
	} {
		if got, err := ro.XattrGet(roInode, xattrMustName(t, pair.full)); err != nil || !bytes.Equal(got, pair.value) {
			t.Fatalf("XattrGet(%s): %d %v", pair.full, len(got), err)
		}
	}
	if legacy, err := ro.Xattrs(roInode); err != nil || len(legacy) != 3 {
		t.Fatalf("Xattrs: %d %v", len(legacy), err)
	}

	rwDevice := &scratchDevice{data: append([]byte(nil), device.data...)}
	fs, err := mountScratch(rwDevice, testClock())
	if err != nil {
		t.Fatal(err)
	}
	live := resolve(t, fs, "/victim")
	if err := fs.XattrSet(live, xattrMustName(t, "user.dupe"), []byte("BODY!"), 0); err != nil {
		t.Fatalf("set unaligned body entry: %v", err)
	}
	newBig2 := bytes.Repeat([]byte{'q'}, 400)
	if err := fs.XattrSet(live, xattrMustName(t, "user.big2"), newBig2, 0); err != nil {
		t.Fatalf("set unaligned external entry: %v", err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	current := xattrReload(t, fs, live)
	start := goodOldIsize + int(current.ExtraIsize)
	bodyRaw := xattrParseRawArea(t, current.raw[start+4:], current.raw[start+4:], 0)
	if len(bodyRaw) != 1 || string(bodyRaw[0].suffix) != "dupe" || !bytes.Equal(bodyRaw[0].value, []byte("BODY!")) {
		t.Fatalf("rewritten body: %+v", bodyRaw)
	}
	if current.FileACL == 0 {
		t.Fatal("mutation dropped the external block")
	}
	rewritten := xattrReadBlock(t, rwDevice, current.FileACL, int(fs.blockSize))
	raw := xattrParseRawArea(t, rewritten[xattrBlockHeader:], rewritten, xattrBlockHeader)
	if len(raw) != 2 || string(raw[0].suffix) != "big1" || string(raw[1].suffix) != "big2" ||
		!bytes.Equal(raw[1].value, newBig2) {
		t.Fatalf("rewritten block: %+v", raw)
	}
	if err := verifyVolume(rwDevice); err != nil {
		t.Fatalf("verifyVolume after repack: %v", err)
	}
	checkVolume(t, rwDevice)
}

func TestXattrValidationBodyUnsortedAccepted(t *testing.T) {
	fs, device := scratch(t, "canonical")
	inode := xattrNewFile(t, fs, "victim")
	for _, pair := range []struct {
		name  string
		value []byte
	}{
		{"user.bb", []byte("two")},
		{"user.a", []byte("one")},
	} {
		if err := fs.XattrSet(inode, xattrMustName(t, pair.name), pair.value, 0); err != nil {
			t.Fatalf("set %s: %v", pair.name, err)
		}
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	inode = xattrReload(t, fs, inode)
	if inode.FileACL != 0 {
		t.Fatal("body-only fixture has an external block")
	}
	inodeOffset := xattrInodeOffset(t, fs, inode)
	inodeSize := int(fs.sb.InodeSize)
	bodyStart := goodOldIsize + int(inode.ExtraIsize)
	body := inode.raw[bodyStart+4:]
	before := xattrParseRawArea(t, body, body, 0)
	if len(before) != 2 || string(before[0].suffix) != "a" || string(before[1].suffix) != "bb" {
		t.Fatalf("fixture body order before inversion: %+v", before)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	data := append([]byte(nil), device.data...)
	raw := data[inodeOffset : inodeOffset+inodeSize]
	inverted := raw[bodyStart+4 : bodyStart+44]
	var first [20]byte
	copy(first[:], inverted[:20])
	copy(inverted[:20], inverted[20:])
	copy(inverted[20:], first[:])
	if fs.sb.HasMetadataCsum() {
		crc, high := fs.inodeChecksum(inode, raw)
		putLE16(raw[inodeChecksumLo:], uint16(crc))
		if high {
			putLE16(raw[inodeChecksumHi:], uint16(crc>>16))
		}
	}

	roDevice := &scratchDevice{data: append([]byte(nil), data...)}
	if err := verifyVolume(roDevice); err != nil {
		t.Fatalf("verifyVolume rejected unsorted body: %v", err)
	}
	checkVolume(t, roDevice)
	ro, err := Mount(roDevice, Options{})
	if err != nil {
		t.Fatal(err)
	}
	roInode := resolve(t, ro, "/victim")
	names, err := ro.XattrList(roInode)
	if err != nil || len(names) != 2 || string(names[0].Suffix) != "a" || string(names[1].Suffix) != "bb" {
		t.Fatalf("XattrList unsorted body: %+v %v", names, err)
	}
	if got, err := ro.XattrGet(roInode, xattrMustName(t, "user.a")); err != nil || string(got) != "one" {
		t.Fatalf("XattrGet a: %q %v", got, err)
	}
	if got, err := ro.XattrGet(roInode, xattrMustName(t, "user.bb")); err != nil || string(got) != "two" {
		t.Fatalf("XattrGet bb: %q %v", got, err)
	}
	if legacy, err := ro.Xattrs(roInode); err != nil || len(legacy) != 2 {
		t.Fatalf("Xattrs unsorted body: %d %v", len(legacy), err)
	}

	rwDevice := &scratchDevice{data: append([]byte(nil), data...)}
	liveFS, err := mountScratch(rwDevice, testClock())
	if err != nil {
		t.Fatal(err)
	}
	live := resolve(t, liveFS, "/victim")
	if err := liveFS.XattrSet(live, xattrMustName(t, "user.a"), []byte("newer"), 0); err != nil {
		t.Fatalf("set on unsorted body: %v", err)
	}
	if err := liveFS.Sync(); err != nil {
		t.Fatal(err)
	}
	current := xattrReload(t, liveFS, live)
	start := goodOldIsize + int(current.ExtraIsize)
	rewritten := xattrParseRawArea(t, current.raw[start+4:], current.raw[start+4:], 0)
	if len(rewritten) != 2 || string(rewritten[0].suffix) != "a" || string(rewritten[1].suffix) != "bb" ||
		string(rewritten[0].value) != "newer" || string(rewritten[1].value) != "two" {
		t.Fatalf("rewritten canonical body: %+v", rewritten)
	}
	for index := range rewritten {
		if rewritten[index].hash != 0 {
			t.Fatalf("rewritten body entry %d hash nonzero", index)
		}
	}
	if err := verifyVolume(rwDevice); err != nil {
		t.Fatalf("verifyVolume after body repack: %v", err)
	}
	checkVolume(t, rwDevice)
}

func TestXattrValidationEAInodeHashSkipped(t *testing.T) {
	fixture := newXattrCorruptFixture(t)
	for _, tc := range []struct {
		name string
		edit func(*testing.T, *xattrCorruptFixture, *scratchDevice)
	}{
		{"external", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editBlock(t, d, func(data []byte) {
				putLE32(data[32+4:], 7)
				putLE32(data[32+12:], 0xdeadbeef)
				putLE32(data[0x0c:], xattrReviewBlockHeaderHash(data, 32, 52))
			})
		}},
		{"body", func(t *testing.T, f *xattrCorruptFixture, d *scratchDevice) {
			f.editInode(t, d, func(raw []byte) {
				putLE32(raw[f.bodyStart+4+4:], 7)
				putLE32(raw[f.bodyStart+4+12:], 0xdeadbeef)
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			device := fixture.device()
			tc.edit(t, fixture, device)
			if err := verifyVolume(device); err != nil {
				t.Fatalf("verifyVolume rejected ea_inode hash: %v", err)
			}
			checkVolume(t, device)
			ro, err := Mount(&scratchDevice{data: append([]byte(nil), device.data...)}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			inode := resolve(t, ro, "/victim")
			names, err := ro.XattrList(inode)
			if err != nil || len(names) != 3 {
				t.Fatalf("XattrList: %+v %v", names, err)
			}
			eaName := "user.dupe"
			if tc.name == "external" {
				eaName = "user.big1"
			}
			if _, err := ro.XattrGet(inode, xattrMustName(t, eaName)); KindOf(err) != KindUnsupported {
				t.Fatalf("XattrGet ea entry: got %v, want unsupported", err)
			}
			legacy, err := ro.Xattrs(inode)
			if err != nil || len(legacy) != 3 {
				t.Fatalf("Xattrs: %d %v", len(legacy), err)
			}
			found := false
			for index := range legacy {
				if string(legacy[index].Name) == eaName {
					found = legacy[index].InodeValue == 7 && len(legacy[index].Value) == 0
				}
			}
			if !found {
				t.Fatalf("Xattrs missing ea_inode entry %s: %+v", eaName, legacy)
			}
			rwDevice := &scratchDevice{data: append([]byte(nil), device.data...)}
			fs, err := mountScratch(rwDevice, testClock())
			if err != nil {
				t.Fatal(err)
			}
			live := resolve(t, fs, "/victim")
			saved := append([]byte(nil), rwDevice.data...)
			if err := fs.XattrSet(live, xattrMustName(t, "user.other"), []byte("value"), 0); KindOf(err) != KindUnsupported {
				t.Fatalf("XattrSet beside ea_inode: got %v, want unsupported", err)
			}
			if err := fs.XattrRemove(live, xattrMustName(t, eaName)); KindOf(err) != KindUnsupported {
				t.Fatalf("XattrRemove ea_inode: got %v, want unsupported", err)
			}
			if fs.Pending() || !bytes.Equal(rwDevice.data, saved) {
				t.Fatal("ea_inode mutation changed state")
			}
		})
	}
}

func TestXattrValidationPinnedFixturesAccepted(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		path    string
		count   int
	}{
		{"xattr-mixed", "/mixed", 9},
		{"xattr-shared", "/share-a", 2},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			device := &scratchDevice{data: append([]byte(nil), fixture(t, tc.fixture).data...)}
			if err := verifyVolume(device); err != nil {
				t.Fatalf("verifyVolume rejected pinned fixture: %v", err)
			}
			checkVolume(t, device)
			ro, err := Mount(&scratchDevice{data: append([]byte(nil), device.data...)}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			inode := resolve(t, ro, tc.path)
			names, err := ro.XattrList(inode)
			if err != nil || len(names) != tc.count {
				t.Fatalf("XattrList: %d names, %v, want %d", len(names), err, tc.count)
			}
			if tc.fixture == "xattr-mixed" {
				if _, err := ro.Xattrs(inode); KindOf(err) != KindUnsupported {
					t.Fatalf("Xattrs unknown-prefix fixture: got %v, want unsupported", err)
				}
				if got, err := ro.XattrGet(inode, xattrMustName(t, "user.inline")); err != nil || string(got) != "alpha" {
					t.Fatalf("XattrGet mixed user.inline: %q %v", got, err)
				}
			} else if legacy, err := ro.Xattrs(inode); err != nil || len(legacy) != tc.count {
				t.Fatalf("Xattrs: %d names, %v, want %d", len(legacy), err, tc.count)
			}
		})
	}
}
