package ext4

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
)

// xattrManifest extends the tree manifest with each visited inode's
// attributes and the on-disk placement (block, sector count, ctime). It
// distinguishes every committed state a cut may recover.
func xattrManifest(t testing.TB, fs *FS) string {
	t.Helper()
	var lines []string
	var walk func(dir *Inode, path string)
	walk = func(dir *Inode, path string) {
		var entries []DirEntry
		if _, err := fs.ReadDir(dir, 0, func(entry *DirEntry) bool {
			entries = append(entries, *entry)
			return true
		}); err != nil {
			t.Fatalf("readdir %s: %v", path, err)
		}
		for index := range entries {
			entry := &entries[index]
			child := path + "/" + string(entry.Name())
			inode, err := fs.Inode(entry.Inode)
			if err != nil {
				t.Fatalf("inode %d at %s: %v", entry.Inode, child, err)
			}
			names, err := fs.XattrList(inode)
			if err != nil {
				t.Fatalf("list attributes %s: %v", child, err)
			}
			var attrs []string
			for _, name := range names {
				value, err := fs.XattrGet(inode, name)
				if err != nil {
					t.Fatalf("get attribute %s %d/%x: %v", child, name.Index, name.Suffix, err)
				}
				attrs = append(attrs, fmt.Sprintf("%d:%s=%s", name.Index,
					hex.EncodeToString(name.Suffix), hex.EncodeToString(value)))
			}
			lines = append(lines, fmt.Sprintf("attr\t%s\t%d\t%d\t%d.%d\t%s", child,
				inode.FileACL, inode.Blocks512, inode.Change.Seconds, inode.Change.Nanos,
				strings.Join(attrs, ",")))
			if inode.IsDir() {
				walk(inode, child)
			}
		}
	}
	walk(root(t, fs), ".")
	sort.Strings(lines)
	return volumeManifest(t, fs) + strings.Join(lines, "\n") + "\n"
}

// xattrCrashBase builds a clean image with a three-owner shared external
// attribute block; the workload then exercises the full lifecycle on it.
func xattrCrashBase(t testing.TB) []byte {
	t.Helper()
	fs, device := scratch(t, "canonical")
	if err := fs.Unlink(root(t, fs), []byte("sparse")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"xa", "share-a", "share-b", "share-c"} {
		xattrNewFile(t, fs, name)
	}
	a := lookupInode(t, fs, root(t, fs), "share-a")
	if err := fs.XattrSet(a, xattrMustName(t, "user.shared"), bytes.Repeat([]byte{'s'}, 300), 0); err != nil {
		t.Fatal(err)
	}
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	a = lookupInode(t, fs, root(t, fs), "share-a")
	b := lookupInode(t, fs, root(t, fs), "share-b")
	c := lookupInode(t, fs, root(t, fs), "share-c")
	xattrShareBlock(t, fs, a, b, c)
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	checkVolume(t, device)
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	return append([]byte(nil), device.data...)
}

func xattrCrashWorkload(t testing.TB) []crashOp {
	t.Helper()
	set := func(path string, name string, value []byte, flags XattrFlags) crashOp {
		return crashOp{name: "set " + name + " on " + path, run: func(fs *FS) error {
			return fs.XattrSet(resolve(t, fs, path), xattrMustName(t, name), value, flags)
		}}
	}
	remove := func(path string, name string) crashOp {
		return crashOp{name: "remove " + name + " from " + path, run: func(fs *FS) error {
			return fs.XattrRemove(resolve(t, fs, path), xattrMustName(t, name))
		}}
	}
	return []crashOp{
		set("/xa", "user.one", []byte("0123456789"), 0),
		set("/xa", "user.one", []byte("replace-inline-20"), 0),
		set("/xa", "user.big", bytes.Repeat([]byte{'b'}, 300), 0),
		set("/xa", "user.one", bytes.Repeat([]byte{'o'}, 69), 0),
		remove("/xa", "user.big"),
		set("/xa", "user.one", []byte("back-inline"), 0),
		set("/xa", "system.posix_acl_access", []byte{1, 0, 0, 0, 0xff, 0xff, 0xff, 0xff}, 0),
		set("/xa", "trusted.label", []byte("opaque"), 0),
		remove("/xa", "user.one"),
		remove("/xa", "system.posix_acl_access"),
		remove("/xa", "trusted.label"),
		set("/xa", "user.last", []byte("last"), 0),
		remove("/xa", "user.last"),
		remove("/share-c", "user.shared"),
		set("/share-a", "user.shared", bytes.Repeat([]byte{'n'}, 300), 0),
		set("/share-b", "user.shared", bytes.Repeat([]byte{'q'}, 310), 0),
		remove("/share-b", "user.shared"),
		remove("/share-a", "user.shared"),
		set("/share-a", "user.inline", []byte("final"), 0),
		remove("/share-a", "user.inline"),
	}
}

// xattrManifestDiff summarizes how two manifests differ without printing
// the whole tree.
func xattrManifestDiff(want, got string) string {
	counts := map[string]int{}
	for _, line := range strings.Split(want, "\n") {
		counts[line]++
	}
	var added []string
	for _, line := range strings.Split(got, "\n") {
		if counts[line] > 0 {
			counts[line]--
			continue
		}
		if len(added) < 6 {
			added = append(added, "+ "+line)
		}
	}
	seen := map[string]int{}
	for _, line := range strings.Split(got, "\n") {
		seen[line]++
	}
	var removed []string
	for _, line := range strings.Split(want, "\n") {
		if seen[line] > 0 {
			seen[line]--
			continue
		}
		if len(removed) < 6 {
			removed = append(removed, "- "+line)
		}
	}
	return strings.Join(append(added, removed...), "\n")
}

func recordXattrCrashRun(t *testing.T, syncEvery int) *crashRun {
	t.Helper()
	run := &crashRun{device: newCrashDevice(xattrCrashBase(t)), ops: xattrCrashWorkload(t)}
	fs := ok(mountScratch(run.device, testClock()))
	run.manifests = append(run.manifests, xattrManifest(t, fs))
	run.ends = append(run.ends, len(run.device.events))
	run.synced = append(run.synced, len(run.device.events))
	for index, op := range run.ops {
		if err := op.run(fs); err != nil {
			t.Fatalf("%s: %v", op.name, err)
		}
		run.manifests = append(run.manifests, xattrManifest(t, fs))
		run.ends = append(run.ends, len(run.device.events))
		synced := -1
		if syncEvery > 0 && (index+1)%syncEvery == 0 {
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			synced = len(run.device.events)
		}
		run.synced = append(run.synced, synced)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	return run
}

// xattrCrashPoints picks every operation boundary, first/middle/last event
// of each protocol class, and a fixed deterministic random fill. It is
// bounded so the unit gate stays cheap; each chosen cut is recovered twice.
func xattrCrashPoints(run *crashRun, limit int) []int {
	total := len(run.device.events)
	seen := map[int]bool{}
	var points []int
	add := func(point int) {
		if point < 0 || point > total || seen[point] {
			return
		}
		seen[point] = true
		points = append(points, point)
	}
	add(0)
	add(total)
	for _, end := range run.ends {
		add(end - 1)
		add(end)
	}
	classes := run.device.classify()
	byClass := map[string][]int{}
	for index, class := range classes {
		byClass[class] = append(byClass[class], index)
	}
	for _, class := range eventClasses {
		list := byClass[class]
		if len(list) == 0 {
			continue
		}
		for _, at := range []int{0, len(list) / 2, len(list) - 1} {
			add(list[at])
			add(list[at] + 1)
		}
	}
	random := rand.New(rand.NewSource(29))
	for len(points) < limit && total > 0 {
		add(random.Intn(total + 1))
	}
	sort.Ints(points)
	return points
}

// TestXattrCrashCuts cuts power around every operation and journal
// boundary of the live and shared attribute workload, once with a sync after
// each operation and once batched. Every cut must recover to a recorded
// committed state (at or after the last completed sync), pass the extended
// volume checker, and recover identically with no further replay when
// mounted again from its clean image.
func TestXattrCrashCuts(t *testing.T) {
	for _, tc := range []struct {
		name      string
		syncEvery int
		seed      int64
	}{
		{"sync-each", 1, 11},
		{"batched", 4, 13},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := recordXattrCrashRun(t, tc.syncEvery)
			if len(run.device.events) == 0 {
				t.Fatal("crash workload recorded no events")
			}
			counts := map[string]int{}
			for _, class := range run.device.classify() {
				counts[class]++
			}
			var summary []string
			for _, class := range eventClasses {
				summary = append(summary, fmt.Sprintf("%s=%d", class, counts[class]))
			}
			for _, required := range []string{classFlush, classDescriptor, classCopy,
				classRevoke, classCommit, classHome, classSuper, classLogSuper} {
				if counts[required] == 0 {
					t.Fatalf("crash workload has no %s event", required)
				}
			}
			points := xattrCrashPoints(run, 64)
			random := rand.New(rand.NewSource(tc.seed))
			t.Logf("%d events, %d operations, %d cuts; %s", len(run.device.events), len(run.ops), len(points),
				strings.Join(summary, " "))
			for _, point := range points {
				image := run.device.imageAt(point, random)
				device, fs := recoverAt(t, image)
				manifest := xattrManifest(t, fs)
				allowed := run.allowed(point)
				if !allowed[manifest] {
					var detail []string
					shown := map[string]bool{}
					for _, want := range run.manifests {
						if !allowed[want] || shown[want] {
							continue
						}
						shown[want] = true
						detail = append(detail, "diff to allowed prefix:\n"+xattrManifestDiff(want, manifest))
					}
					t.Fatalf("cut at event %d recovered a state no committed prefix has (ends=%v synced=%v):\n%s",
						point, run.ends, run.synced, strings.Join(detail, "\n"))
				}
				if err := fs.Sync(); err != nil {
					t.Fatalf("cut %d sync: %v", point, err)
				}
				if err := fs.Unmount(); err != nil {
					t.Fatalf("cut %d unmount: %v", point, err)
				}
				if err := verifyVolume(device); err != nil {
					t.Fatalf("cut at event %d: %v", point, err)
				}
				secondImage := append([]byte(nil), device.data...)
				second, again := recoverAt(t, secondImage)
				if again.Recovery().Transactions != 0 {
					t.Fatalf("cut %d: repeat recovery replayed %d transactions", point, again.Recovery().Transactions)
				}
				if got := xattrManifest(t, again); got != manifest {
					t.Fatalf("cut %d: repeat recovery changed state:\n%s\nwant:\n%s", point, got, manifest)
				}
				if err := again.Unmount(); err != nil {
					t.Fatalf("cut %d second unmount: %v", point, err)
				}
				if err := verifyVolume(second); err != nil {
					t.Fatalf("cut %d second check: %v", point, err)
				}
			}
		})
	}
}
