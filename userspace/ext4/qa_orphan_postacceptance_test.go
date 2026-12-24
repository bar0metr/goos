package ext4

import (
	"bytes"
	"testing"
)

// qaReviewResealInode recomputes an ordinary inode checksum after a test
// changes i_dtime directly. base supplies the inode metadata and checksum seed;
// data is the image being edited.
func qaReviewResealInode(t testing.TB, base, data []byte, number uint32) {
	t.Helper()
	dev := &scratchDevice{data: append([]byte(nil), base...)}
	fs, err := Mount(dev, Options{})
	if err != nil {
		t.Fatalf("base read-only mount for inode %d reseal: %v", number, err)
	}
	inode, err := fs.Inode(number)
	if err != nil {
		t.Fatalf("base inode %d: %v", number, err)
	}
	raw := qaRawInodeBytes(t, data, number)
	crc, high := fs.inodeChecksum(inode, raw)
	putLE16(raw[inodeChecksumLo:], uint16(crc))
	if high {
		putLE16(raw[inodeChecksumHi:], uint16(crc>>16))
	}
	if err := fs.Unmount(); err != nil {
		t.Fatalf("base read-only unmount: %v", err)
	}
}

// qaReviewClassicHead writes a classic chain edge and reseals every checksum
// the change touches. head's i_dtime becomes next; next is zero for the end.
func qaReviewClassicHead(t testing.TB, base, data []byte, head, next uint32) {
	t.Helper()
	raw := qaRawInodeBytes(t, data, head)
	putLE32(raw[0x14:], next)
	qaReviewResealInode(t, base, data, head)
	putLE32(data[superblockOffset+0xE8:], head)
	qaResealSuperblockData(data)
}

func qaReviewExpectCleanCorrupt(t testing.TB, data []byte, what string) {
	t.Helper()
	before := append([]byte(nil), data...)
	dev := &scratchDevice{data: data}
	_, err := Mount(dev, Options{Writable: true, Clock: testClock()})
	if kind := KindOf(err); kind != KindCorrupt {
		t.Fatalf("%s: mount error kind %v (%v), want corrupt", what, kind, err)
	}
	qaMustNoWrites(t, dev, what)
	if !bytes.Equal(dev.data, before) {
		t.Fatalf("%s: rejected clean mount changed the image", what)
	}
}

// TestQAOrphanSelfReferenceRejected covers the orphan file inode appearing as
// a cleanup target. Linux v6.12 rejects it in ext4_orphan_get through
// __ext4_iget; e2fsck tolerates and normalizes a linked regular inode. GoOS
// fail-closed validation rejects this special inode before cleanup.
func TestQAOrphanSelfReferenceRejected(t *testing.T) {
	base := fixture(t, "orphan-clean").data
	state := qaOrphanStateAt(t, base)
	self := state.inode

	t.Run("orphan-file-slot", func(t *testing.T) {
		snapshot := append([]byte(nil), base...)
		block, index := qaOrphanEmptySlot(t, state)
		qaOrphanWriteSlot(t, snapshot, block, index, self)
		qaReviewExpectCleanCorrupt(t, snapshot, "self reference in orphan slot")
	})

	t.Run("classic-head", func(t *testing.T) {
		snapshot := append([]byte(nil), base...)
		qaReviewClassicHead(t, base, snapshot, self, 0)
		qaReviewExpectCleanCorrupt(t, snapshot, "self reference at classic head")
	})

	t.Run("classic-next", func(t *testing.T) {
		snapshot := append([]byte(nil), base...)
		keep := qaRawInodeForPath(t, base, "/keep.txt")
		qaReviewClassicHead(t, base, snapshot, keep, self)
		qaReviewExpectCleanCorrupt(t, snapshot, "self reference after classic head")
	})
}

// TestQAOrphanReplayBeforeReferenceValidation accounts for a legitimate
// journal commit that repairs the home orphan block before validation. The
// zero-write checks above apply to clean snapshots; a dirty snapshot must
// replay its committed log first and only then validate and clean orphans.
func TestQAOrphanReplayBeforeReferenceValidation(t *testing.T) {
	fs, device, _, victim, held := qaOrphanReferenceSetup(t)
	snapshot := append([]byte(nil), device.data...)
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	state := qaOrphanStateAt(t, snapshot)
	slot, ok := qaOrphanSlotFor(state.slots, held.Number)
	if !ok {
		t.Fatalf("dirty snapshot lacks held orphan %d: %s", held.Number, qaOrphanSlotSummary(state))
	}
	victimBefore := append([]byte(nil), qaRawReadPath(t, snapshot, "/victim")...)
	// Break only the home copy. The committed journal block has the valid
	// checksum and must repair this before orphan validation runs.
	blockSize, _, _, _, _ := qaGeometry(t, snapshot)
	physical := state.blocks[slot.block]
	snapshot[int(physical)*blockSize+blockSize-1] ^= 0x5a

	dev := &scratchDevice{data: snapshot}
	recovered, err := Mount(dev, Options{Writable: true, Clock: testClock()})
	if err != nil {
		t.Fatalf("replay before validation: %v", err)
	}
	if replay := recovered.Recovery(); replay.Transactions == 0 || replay.Orphans != 1 {
		t.Fatalf("dirty recovery did not replay then clean: %+v", replay)
	}
	if _, err := recovered.HeldInode(held.Number); err == nil {
		t.Fatal("dirty recovery left the held orphan alive")
	}
	victimNow := resolve(t, recovered, "/victim")
	if victimNow.Number != victim.Number {
		t.Fatalf("dirty recovery changed victim inode %d to %d", victim.Number, victimNow.Number)
	}
	if got := string(readAll(t, recovered, victimNow)); got != string(victimBefore) {
		t.Fatalf("dirty recovery changed victim content: %q", got)
	}
	if err := recovered.Unmount(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, dev)
}
