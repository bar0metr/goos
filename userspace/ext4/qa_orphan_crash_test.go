package ext4

import (
	"math/rand"
	"sort"
	"testing"
)

type qaOrphanOp struct {
	name string
	run  func(fs *FS) error
}

type qaOrphanCrashRun struct {
	device    *crashDevice
	names     []string
	manifests []string
	ends      []int
	synced    []int
}

func (run *qaOrphanCrashRun) allowed(point int) map[string]bool {
	done := 0
	for done+1 < len(run.ends) && run.ends[done+1] <= point {
		done++
	}
	floor := 0
	for k := 0; k <= done; k++ {
		if run.synced[k] >= 0 && run.synced[k] <= point {
			floor = k
		}
	}
	last := done + 1
	if last >= len(run.manifests) {
		last = len(run.manifests) - 1
	}
	result := map[string]bool{}
	for k := floor; k <= last; k++ {
		result[run.manifests[k]] = true
	}
	return result
}

func qaOrphanRecord(t *testing.T, syncEvery int) *qaOrphanCrashRun {
	t.Helper()
	device := newCrashDevice(fixture(t, "orphan-clean").data)
	fs, err := mountScratch(device, testClock())
	if err != nil {
		t.Fatal(err)
	}
	run := &qaOrphanCrashRun{device: device}
	run.manifests = append(run.manifests, volumeManifest(t, fs))
	run.ends = append(run.ends, len(device.events))
	run.synced = append(run.synced, len(device.events))
	var held, second *Inode
	ops := []qaOrphanOp{
		{name: "create-large", run: func(fs *FS) error {
			_, err := fs.Create(root(t, fs), []byte("large.bin"), ModeRegular|0o644, 0, 0)
			return err
		}},
		{name: "write-large", run: func(fs *FS) error {
			number, _, err := fs.Lookup(root(t, fs), []byte("large.bin"))
			if err != nil {
				return err
			}
			inode, err := fs.Inode(number)
			if err != nil {
				return err
			}
			payload := make([]byte, 64<<10)
			for index := range payload {
				payload[index] = byte(index%251 + 1)
			}
			_, err = fs.WriteFile(inode, 0, payload)
			return err
		}},
		{name: "create-held", run: func(fs *FS) error {
			var err error
			held, err = fs.Create(root(t, fs), []byte("held.bin"), ModeRegular|0o644, 0, 0)
			return err
		}},
		{name: "write-held", run: func(fs *FS) error {
			_, err := fs.WriteFile(held, 0, []byte("held before unlink\n"))
			return err
		}},
		{name: "pin-unlink-held", run: func(fs *FS) error {
			if err := fs.Pin(held); err != nil {
				return err
			}
			return fs.Unlink(root(t, fs), []byte("held.bin"))
		}},
		{name: "write-held-unlinked", run: func(fs *FS) error {
			current, err := fs.HeldInode(held.Number)
			if err != nil {
				return err
			}
			_, err = fs.WriteFile(current, 0, []byte("changed after unlink"))
			return err
		}},
		{name: "create-second", run: func(fs *FS) error {
			var err error
			second, err = fs.Create(root(t, fs), []byte("second.bin"), ModeRegular|0o644, 0, 0)
			return err
		}},
		{name: "write-second", run: func(fs *FS) error {
			_, err := fs.WriteFile(second, 0, []byte("second payload\n"))
			return err
		}},
		{name: "pin-unlink-second", run: func(fs *FS) error {
			if err := fs.Pin(second); err != nil {
				return err
			}
			return fs.Unlink(root(t, fs), []byte("second.bin"))
		}},
		{name: "truncate-large", run: func(fs *FS) error {
			number, _, err := fs.Lookup(root(t, fs), []byte("large.bin"))
			if err != nil {
				return err
			}
			inode, err := fs.Inode(number)
			if err != nil {
				return err
			}
			return fs.Truncate(inode, 32<<10)
		}},
		{name: "unpin-held", run: func(fs *FS) error {
			current, err := fs.HeldInode(held.Number)
			if err != nil {
				return err
			}
			return fs.Unpin(current)
		}},
		{name: "unpin-second", run: func(fs *FS) error {
			current, err := fs.HeldInode(second.Number)
			if err != nil {
				return err
			}
			return fs.Unpin(current)
		}},
	}
	for index, op := range ops {
		if err := op.run(fs); err != nil {
			t.Fatalf("op %s: %v", op.name, err)
		}
		run.names = append(run.names, op.name)
		run.manifests = append(run.manifests, volumeManifest(t, fs))
		run.ends = append(run.ends, len(device.events))
		run.synced = append(run.synced, -1)
		if syncEvery > 0 && (index+1)%syncEvery == 0 {
			if err := fs.Sync(); err != nil {
				t.Fatalf("sync after %s: %v", op.name, err)
			}
			run.synced[index+1] = len(device.events)
		}
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	return run
}

// qaOrphanCutPoints selects cuts around every relevant durable boundary,
// including literal writes to the orphan file blocks, and asserts that those
// boundaries were actually exercised by the workload.
func qaOrphanCutPoints(t *testing.T, run *qaOrphanCrashRun, limit int, seed int64) []int {
	t.Helper()
	base := fixture(t, "orphan-clean").data
	baseState := qaOrphanStateAt(t, base)
	orphanBlocks := map[uint64]bool{}
	for _, physical := range baseState.blocks {
		orphanBlocks[physical] = true
	}
	classes := run.device.classify()
	seen := map[int]bool{}
	points := make([]int, 0, limit+16)
	add := func(point int) {
		if point < 0 || point >= len(classes) || seen[point] {
			return
		}
		seen[point] = true
		points = append(points, point)
	}
	slotWrites := 0
	commitSeen := false
	flushSeen := false
	homeOrSuperSeen := false
	for index := 0; index < len(classes); index++ {
		if index < len(run.device.events) && !run.device.events[index].flush {
			block := run.device.events[index].offset / run.device.blockSize
			if orphanBlocks[block] {
				slotWrites++
				add(index)
				add(index + 1)
			}
		}
		switch classes[index] {
		case classCommit:
			commitSeen = true
			add(index)
			add(index + 1)
		case classFlush:
			flushSeen = true
			add(index)
			add(index + 1)
		case classHome, classSuper:
			homeOrSuperSeen = true
			add(index)
			add(index + 1)
		case classDescriptor, classCopy, classLogSuper:
			add(index)
			add(index + 1)
		}
	}
	for _, at := range []int{0, len(classes) - 1} {
		if at >= 0 && at < len(classes) {
			add(at)
		}
	}
	if slotWrites == 0 || !commitSeen || !flushSeen || !homeOrSuperSeen {
		t.Fatalf("workload boundary coverage missing: slotWrites=%d commit=%v flush=%v homeOrSuper=%v",
			slotWrites, commitSeen, flushSeen, homeOrSuperSeen)
	}
	sort.Ints(points)
	random := rand.New(rand.NewSource(seed))
	for len(points) < limit && len(classes) > 0 {
		add(random.Intn(len(classes)))
		sort.Ints(points)
	}
	if len(points) > limit {
		// Keep both ends and spread the selected cuts over the whole run.
		selected := make([]int, limit)
		for index := range selected {
			selected[index] = points[index*(len(points)-1)/(limit-1)]
		}
		points = selected
	}
	return points
}

func qaOrphanPowerCuts(t *testing.T, syncEvery, limit int, seed int64) {
	t.Helper()
	run := qaOrphanRecord(t, syncEvery)
	points := qaOrphanCutPoints(t, run, limit, seed)
	t.Logf("orphan power cuts: syncEvery=%d events=%d points=%d", syncEvery, len(run.device.events), len(points))
	for _, point := range points {
		image := run.device.imageAt(point, rand.New(rand.NewSource(int64(1000+point))))
		roDev := &scratchDevice{data: append([]byte(nil), image...)}
		if ro, err := Mount(roDev, Options{}); err == nil {
			if err := ro.Unmount(); err != nil {
				t.Fatalf("cut %d clean RO unmount: %v", point, err)
			}
		}
		qaMustNoWrites(t, roDev, "cut read-only mount")

		recoveredDev := &scratchDevice{data: append([]byte(nil), image...)}
		recovered, err := mountScratch(recoveredDev, testClock())
		if err != nil {
			t.Fatalf("cut %d: recovery: %v", point, err)
		}
		manifest := volumeManifest(t, recovered)
		if !run.allowed(point)[manifest] {
			t.Fatalf("cut %d recovered a tree outside the allowed committed window:\n%s", point, manifest)
		}
		if len(recovered.orphans) != 0 || recovered.sb.LastOrphan != 0 {
			t.Fatalf("cut %d left orphans %v head %d", point, recovered.orphans, recovered.sb.LastOrphan)
		}
		state := qaOrphanStateAt(t, recoveredDev.data)
		if len(state.slots) != 0 {
			t.Fatalf("cut %d left %d orphan file slots after recovery", point, len(state.slots))
		}
		_, _, ro, _, last, _ := qaOrphanFeatureBits(recoveredDev.data)
		if ro&qaOrphanROPresent == 0 || last != 0 {
			t.Fatalf("cut %d mounted recovery state: ro=%#x last=%d", point, ro, last)
		}
		if err := recovered.Unmount(); err != nil {
			t.Fatalf("cut %d: unmount: %v", point, err)
		}
		compat, incompat, ro, stateBits, last, inode := qaOrphanFeatureBits(recoveredDev.data)
		if compat&qaOrphanCompatFile == 0 || inode == 0 || ro&qaOrphanROPresent != 0 ||
			incompat&0x4 != 0 || stateBits&0x1 == 0 || last != 0 {
			t.Fatalf("cut %d clean unmount state: compat=%#x incompat=%#x ro=%#x state=%#x last=%d",
				point, compat, incompat, ro, stateBits, last)
		}
		if state := qaOrphanStateAt(t, recoveredDev.data); len(state.slots) != 0 {
			t.Fatalf("cut %d clean unmount left %d orphan slots", point, len(state.slots))
		}
		checkVolume(t, recoveredDev)
	}
}

func TestQAOrphanPowerCuts(t *testing.T) {
	qaOrphanPowerCuts(t, 1, 60, 31)
}

func TestQAOrphanBatchedCuts(t *testing.T) {
	qaOrphanPowerCuts(t, 5, 48, 37)
}

func TestQAOrphanReplayInterrupt(t *testing.T) {
	run := qaOrphanRecord(t, 1)
	index := -1
	for at, name := range run.names {
		if name == "pin-unlink-held" {
			index = at
			break
		}
	}
	if index < 0 {
		t.Fatal("workload lacks pin-unlink-held")
	}
	point := run.synced[index+1]
	if point < 0 {
		point = run.ends[index+1]
	}
	image := run.device.imageAt(point, rand.New(rand.NewSource(41)))
	firstDev := &scratchDevice{data: append([]byte(nil), image...)}
	first, err := mountScratch(firstDev, testClock())
	if err != nil {
		t.Fatalf("initial orphan recovery: %v", err)
	}
	if first.Status().Recovery.Orphans == 0 {
		t.Fatal("selected cut did not require orphan cleanup")
	}
	want := volumeManifest(t, first)
	if err := first.Unmount(); err != nil {
		t.Fatal(err)
	}
	random := rand.New(rand.NewSource(43))
	current := image
	for attempt := 0; attempt < 8; attempt++ {
		replaying := newCrashDevice(append([]byte(nil), current...))
		if _, err := mountScratch(replaying, testClock()); err != nil {
			t.Fatalf("replay attempt %d: %v", attempt, err)
		}
		if len(replaying.events) == 0 {
			t.Fatalf("replay attempt %d recorded no events", attempt)
		}
		current = replaying.imageAt(random.Intn(len(replaying.events)+1), random)
	}
	finalDev := &scratchDevice{data: append([]byte(nil), current...)}
	final, err := mountScratch(finalDev, testClock())
	if err != nil {
		t.Fatalf("recovery after interrupted replays: %v", err)
	}
	if got := volumeManifest(t, final); got != want {
		t.Fatalf("interrupted replay changed recovered tree:\n%s\nwant:\n%s", got, want)
	}
	if err := final.Unmount(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, finalDev)
	roDev := &scratchDevice{data: append([]byte(nil), finalDev.data...)}
	ro, err := Mount(roDev, Options{})
	if err != nil {
		t.Fatalf("read-only repeated recovery: %v", err)
	}
	if err := ro.Unmount(); err != nil {
		t.Fatal(err)
	}
	qaMustNoWrites(t, roDev, "repeated read-only recovery")
	againDev := &scratchDevice{data: append([]byte(nil), finalDev.data...)}
	again, err := mountScratch(againDev, testClock())
	if err != nil {
		t.Fatalf("repeated writable recovery: %v", err)
	}
	if again.Status().Recovery.Orphans != 0 || again.Status().Recovery.Transactions != 0 {
		t.Fatalf("second recovery repeated work: %+v", again.Status().Recovery)
	}
	if err := again.Unmount(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, againDev)
}
