package ext4

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

type qaLdCrashRun struct {
	built        *qaLdBuiltTree
	device       *crashDevice
	dirNumber    uint32
	start        int
	commitEvent  int
	end          int
	oldNames     map[string]uint32
	newNames     map[string]uint32
	oldDepth     int
	newDepth     int
	commitBlock  uint64
	eventClasses []string
}

func qaLdRecoverNames(t *testing.T, image []byte, dirNumber uint32) (*FS, map[string]uint32) {
	t.Helper()
	device := &scratchDevice{data: image}
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("recovery mount: %v", err)
	}
	inode, err := fs.Inode(dirNumber)
	if err != nil {
		t.Fatalf("recovery inode %d: %v", dirNumber, err)
	}
	names := map[string]uint32{}
	if _, err := fs.ReadDir(inode, 0, func(entry *DirEntry) bool {
		names[string(entry.Name())] = entry.Inode
		return true
	}); err != nil {
		t.Fatalf("recovery ReadDir: %v", err)
	}
	return fs, names
}

func qaLdCheckRecovered(t *testing.T, run *qaLdCrashRun, image []byte, wantNew bool, label string) {
	t.Helper()
	fs, got := qaLdRecoverNames(t, image, run.dirNumber)
	want := run.oldNames
	wantDepth := run.oldDepth
	if wantNew {
		want = run.newNames
		wantDepth = run.newDepth
	}
	if len(got) != len(want) {
		t.Fatalf("%s: recovered %d names, want %d (new=%v)", label, len(got), len(want), wantNew)
	}
	for name, inode := range want {
		if got[name] != inode {
			t.Fatalf("%s: recovered %q inode %d, want %d", label, name, got[name], inode)
		}
	}
	for name := range got {
		if _, exists := want[name]; !exists {
			t.Fatalf("%s: recovered unexpected %q", label, name)
		}
	}
	inode, err := fs.Inode(run.dirNumber)
	if err != nil {
		t.Fatalf("%s: recovered dir inode: %v", label, err)
	}
	_, levels, _, _ := qaLdRootInfo(t, fs, inode)
	if levels != wantDepth {
		t.Fatalf("%s: recovered depth %d, want %d", label, levels, wantDepth)
	}
	if !wantNew {
		if _, _, err := fs.Lookup(inode, []byte(run.built.newName)); KindOf(err) != KindNotFound {
			t.Fatalf("%s: new name visible in old tree: %v", label, err)
		}
	} else if _, _, err := fs.Lookup(inode, []byte(run.built.newName)); err != nil {
		t.Fatalf("%s: new name missing in new tree: %v", label, err)
	}
	for _, name := range run.built.names {
		if _, _, err := fs.Lookup(inode, []byte(name)); err != nil {
			t.Fatalf("%s: lost old name %q: %v", label, name, err)
		}
	}
	if err := fs.Unmount(); err != nil {
		t.Fatalf("%s: recovery unmount: %v", label, err)
	}
}

func qaLdRecordCrashRun(t *testing.T, built *qaLdBuiltTree) *qaLdCrashRun {
	t.Helper()
	image := append([]byte(nil), built.data...)
	device := newCrashDevice(image)
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatalf("%s: crash mount: %v", built.key, err)
	}
	dir := built.dir(t, fs)
	if err := fs.Sync(); err != nil {
		t.Fatalf("%s: crash baseline sync: %v", built.key, err)
	}
	oldNames := qaLdReadNames(t, fs, dir)
	_, oldDepth, _, _ := qaLdRootInfo(t, fs, dir)
	start := len(device.events)
	created, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("%s: crash operation: %v", built.key, err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatalf("%s: crash operation sync: %v", built.key, err)
	}
	end := len(device.events)
	dir = ok(fs.Inode(dir.Number))
	newNames := map[string]uint32{}
	for name, inode := range oldNames {
		newNames[name] = inode
	}
	newNames[built.newName] = created.Number
	_, newDepth, _, _ := qaLdRootInfo(t, fs, dir)
	classes := device.classify()
	commit := -1
	var commitBlock uint64
	for i := start; i < end; i++ {
		if classes[i] == classCommit {
			commit = i
			commitBlock = device.events[i].offset / device.blockSize
			break
		}
	}
	if commit < 0 {
		t.Fatalf("%s: crash run has no journal commit event in [%d,%d)", built.key, start, end)
	}
	run := &qaLdCrashRun{
		built:        built,
		device:       device,
		dirNumber:    dir.Number,
		start:        start,
		commitEvent:  commit,
		end:          end,
		oldNames:     oldNames,
		newNames:     newNames,
		oldDepth:     oldDepth,
		newDepth:     newDepth,
		commitBlock:  commitBlock,
		eventClasses: classes,
	}
	return run
}

func (run *qaLdCrashRun) commitLanded(image []byte) bool {
	event := run.device.events[run.commitEvent]
	if event.flush || len(event.data) != int(run.device.blockSize) {
		return false
	}
	return bytes.Equal(image[event.offset:event.offset+uint64(len(event.data))], event.data)
}

func qaLdCheckAllCrashPoints(t *testing.T, run *qaLdCrashRun) {
	t.Helper()
	random := rand.New(rand.NewSource(int64(run.start*131 + run.commitEvent)))
	for point := run.start; point <= run.end; point++ {
		// Landed prefix: every write before the cut is fully durable. The
		// commit block itself decides old versus new.
		landed := run.device.landed(point)
		wantNew := point > run.commitEvent
		label := fmt.Sprintf("landed point %d/%d commit=%d", point, run.end, run.commitEvent)
		qaLdCheckRecovered(t, run, landed, wantNew, label)

		// Power-cut model: writes after the last flush may be absent or
		// torn at sector granularity. The recovered tree is new iff the
		// commit block itself is fully present.
		cut := run.device.imageAt(point, random)
		qaLdCheckRecovered(t, run, cut, run.commitLanded(cut), fmt.Sprintf("powercut point %d/%d", point, run.end))
	}
	// Representative full-volume checks on an old cut, a committed cut
	// before checkpoint completion, and the final state.
	mid := run.commitEvent + 1
	if mid > run.end {
		mid = run.end
	}
	for _, point := range []int{run.commitEvent, mid, run.end} {
		checkVolume(t, &scratchDevice{data: run.device.imageAt(point, rand.New(rand.NewSource(int64(point))))})
	}
}

func TestQALargeDirCrashCutsLeafSplit(t *testing.T) {
	built := qaLdBuilt(t, "split-leaf-d0", "many", false, qaLdLeafSplitPlan())
	run := qaLdRecordCrashRun(t, built)
	if run.oldDepth != 0 || run.newDepth != 0 {
		t.Fatalf("leaf split crash depths old=%d new=%d", run.oldDepth, run.newDepth)
	}
	qaLdCheckAllCrashPoints(t, run)
}

func TestQALargeDirCrashCutsNodeSplit(t *testing.T) {
	built := qaLdBuilt(t, "split-node-d1", "many", false, qaLdDepth1NodeSplitPlan(qaLdMetaNodeLimit))
	run := qaLdRecordCrashRun(t, built)
	if run.oldDepth != 1 || run.newDepth != 1 {
		t.Fatalf("node split crash depths old=%d new=%d", run.oldDepth, run.newDepth)
	}
	qaLdCheckAllCrashPoints(t, run)
}

func TestQALargeDirCrashCutsRootGrowth01(t *testing.T) {
	built := qaLdBuilt(t, "grow-depth0-root-full", "many", false, qaLdDepth0RootFullPlan(qaLdMetaRootLimit))
	run := qaLdRecordCrashRun(t, built)
	if run.oldDepth != 0 || run.newDepth != 1 {
		t.Fatalf("root growth 0->1 crash depths old=%d new=%d", run.oldDepth, run.newDepth)
	}
	qaLdCheckAllCrashPoints(t, run)
}

func TestQALargeDirCrashCutsRootGrowth12Cascade(t *testing.T) {
	built := qaLdBuilt(t, "grow-depth1-root-full-large", "many", true, qaLdDepth1RootFullPlan(qaLdMetaRootLimit, qaLdMetaNodeLimit))
	run := qaLdRecordCrashRun(t, built)
	if run.oldDepth != 1 || run.newDepth != 2 {
		t.Fatalf("root growth 1->2 crash depths old=%d new=%d", run.oldDepth, run.newDepth)
	}
	qaLdCheckAllCrashPoints(t, run)
}
