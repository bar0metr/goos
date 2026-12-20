package ext4

// QA export tests for the independent pinned e2fsprogs checker
// (tools/ext4fixture/check-xattr-mutations.sh). Both tests skip unless
// GOOS_EXT4_XATTR_EXPORT names an output directory; the checker requires the
// resulting nonzero counts and fails if the tests were skipped or renamed.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func qaXattrExportPaths(t testing.TB, fs *FS) []string {
	t.Helper()
	var paths []string
	var walk func(dir *Inode, prefix string)
	walk = func(dir *Inode, prefix string) {
		var entries []DirEntry
		if _, err := fs.ReadDir(dir, 0, func(entry *DirEntry) bool {
			entries = append(entries, *entry)
			return true
		}); err != nil {
			t.Fatalf("readdir %q: %v", prefix, err)
		}
		for index := range entries {
			entry := &entries[index]
			name := string(entry.Name())
			if prefix == "" && name == "lost+found" {
				continue
			}
			child := prefix + "/" + name
			inode, err := fs.Inode(entry.Inode)
			if err != nil {
				t.Fatalf("inode %s: %v", child, err)
			}
			paths = append(paths, child)
			if inode.IsDir() {
				walk(inode, child)
			}
		}
	}
	root, err := fs.Root()
	if err != nil {
		t.Fatal(err)
	}
	walk(root, "")
	sort.Strings(paths)
	return paths
}

// qaXattrDiskName is the name e2fsprogs debugfs prints for a raw entry.
func qaXattrDiskName(index uint8, suffix string) string {
	switch index {
	case 1:
		return "user." + suffix
	case 2:
		return "system.posix_acl_access"
	case 3:
		return "system.posix_acl_default"
	case 4:
		return "trusted." + suffix
	case 6:
		return "security." + suffix
	case 7:
		return "system." + suffix
	case 8:
		return "system.richacl"
	case 10:
		return "gnu." + suffix
	default:
		return fmt.Sprintf("index-%d.%s", index, suffix)
	}
}

func qaXattrEncodeValue(value []byte) string {
	if len(value) <= 64 {
		return "hex:" + hex.EncodeToString(value)
	}
	sum := sha256.Sum256(value)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// qaXattrManifest renders the raw on-disk xattr/tree state in a TSV the
// checker compares against debugfs ea_list/ea_get/stat and dumpe2fs.
func qaXattrManifest(t testing.TB, data []byte, paths []string) string {
	t.Helper()
	var out strings.Builder
	blocks := map[uint64]bool{}
	for _, path := range paths {
		number := qaRawInodeForPath(t, data, path)
		inode := qaRawInodeAt(t, data, number)
		offset := qaRawInodeOffset(t, data, number)
		size := le32(data, offset+4)
		entries := append(append([]qaRawEntry(nil), inode.body...), inode.block...)
		sort.Slice(entries, func(a, b int) bool {
			if entries[a].index != entries[b].index {
				return entries[a].index < entries[b].index
			}
			return entries[a].suffix < entries[b].suffix
		})
		fmt.Fprintf(&out, "inode\t%s\t%d\t%d\t%d\t%d\n", path, inode.fileACL, inode.blocks512, size, len(entries))
		for _, entry := range entries {
			fmt.Fprintf(&out, "attr\t%s\t%s\t%d\t%s\n", path, qaXattrDiskName(entry.index, entry.suffix), len(entry.value), qaXattrEncodeValue(entry.value))
		}
		if inode.fileACL != 0 {
			blocks[inode.fileACL] = true
		}
	}
	var numbers []uint64
	for block := range blocks {
		numbers = append(numbers, block)
	}
	sort.Slice(numbers, func(a, b int) bool { return numbers[a] < numbers[b] })
	for _, block := range numbers {
		magic, refs, count, hash, checksum, _ := qaRawBlockHeader(t, data, block)
		fmt.Fprintf(&out, "block\t%d\t%08x\t%08x\t%08x\t%08x\t%08x\n", block, magic, refs, count, hash, checksum)
	}
	fmt.Fprintf(&out, "freeblocks\t%d\n", qaRawFreeBlocks(t, data))
	fmt.Fprintf(&out, "freeinodes\t%d\n", qaRawFreeInodes(t, data))
	return out.String()
}

func qaWriteExportImage(t testing.TB, dir, name string, data []byte, tree, xattrs string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".img"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".tree.tsv"), []byte(tree), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".xattr.tsv"), []byte(xattrs), 0o644); err != nil {
		t.Fatal(err)
	}
}

func qaExportScenario(t *testing.T, fixtureName string, mutate func(t *testing.T, fs *FS)) *scratchDevice {
	t.Helper()
	fs, device := scratch(t, fixtureName)
	mutate(t, fs)
	if err := fs.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	return device
}

// TestExportXattrMutatedImages writes clean, independently checkable images
// after inline, external, shared-COW, unknown-only and remove mutations.
func TestExportXattrMutatedImages(t *testing.T) {
	out := os.Getenv("GOOS_EXT4_XATTR_EXPORT")
	if out == "" {
		t.Skip("GOOS_EXT4_XATTR_EXPORT not set")
	}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	scenarios := []struct {
		name    string
		fixture string
		mutate  func(t *testing.T, fs *FS)
	}{
		{
			name: "mixed-mutated", fixture: "xattr-mixed",
			mutate: func(t *testing.T, fs *FS) {
				inode := resolve(t, fs, "/mixed")
				must(fs.XattrSet(inode, qaName(t, "user.large"), bytes.Repeat([]byte{'Z'}, 600), 0))
				must(fs.XattrSet(inode, qaName(t, "user.new"), []byte("new-value"), 0))
				must(fs.XattrRemove(inode, qaName(t, "user.binary")))
				must(fs.XattrRemove(inode, qaName(t, "user.empty")))
				must(fs.XattrSet(inode, qaName(t, "trusted.added"), []byte("trustedv"), 0))
				external := resolve(t, fs, "/external")
				must(fs.XattrRemove(external, qaName(t, "user.external")))
				must(fs.XattrSet(external, qaName(t, "user.small"), []byte("s"), 0))
				must(fs.XattrSet(resolve(t, fs, "/dir"), qaName(t, "user.added"), []byte("added"), 0))
			},
		},
		{
			name: "mixed-inline", fixture: "xattr-mixed",
			mutate: func(t *testing.T, fs *FS) {
				plain := resolve(t, fs, "/plain")
				must(fs.XattrSet(plain, qaName(t, "user.small"), []byte("small"), 0))
				must(fs.XattrSet(plain, qaName(t, "user.empty"), nil, 0))
			},
		},
		{
			name: "mixed-unknown-only", fixture: "xattr-mixed",
			mutate: func(t *testing.T, fs *FS) {
				inode := resolve(t, fs, "/mixed")
				for _, full := range []string{
					"user.inline", "user.binary", "user.large",
					"trusted.trusted1", "security.goostest", "system.goostest",
					"system.posix_acl_access",
				} {
					must(fs.XattrRemove(inode, qaName(t, full)))
				}
			},
		},
		{
			name: "shared-cow", fixture: "xattr-shared",
			mutate: func(t *testing.T, fs *FS) {
				must(fs.XattrSet(resolve(t, fs, "/share-a"), qaName(t, "user.shared"), bytes.Repeat([]byte{'Q'}, 700), 0))
			},
		},
		{
			name: "shared-released", fixture: "xattr-shared",
			mutate: func(t *testing.T, fs *FS) {
				for _, path := range []string{"/share-a", "/share-b"} {
					for _, full := range []string{"user.shared", "user.shared2"} {
						must(fs.XattrRemove(resolve(t, fs, path), qaName(t, full)))
					}
				}
			},
		},
	}
	dir := filepath.Join(out, "clean")
	for _, scenario := range scenarios {
		settledDevice, err := settled(scenarioRunner(t, scenario.fixture, scenario.mutate))
		if err != nil {
			t.Fatalf("%s: settle: %v", scenario.name, err)
		}
		device, ok := settledDevice.(*scratchDevice)
		if !ok {
			t.Fatalf("%s: settled returned unexpected device", scenario.name)
		}
		checkVolume(t, device)
		ro := mount(t, device)
		tree := volumeManifest(t, ro)
		paths := qaXattrExportPaths(t, ro)
		xa := qaXattrManifest(t, device.data, paths)
		qaWriteExportImage(t, dir, scenario.name, device.data, tree, xa)
	}
	if len(scenarios) < 4 {
		t.Fatal("too few clean export scenarios")
	}
}

func scenarioRunner(t *testing.T, fixtureName string, mutate func(t *testing.T, fs *FS)) *scratchDevice {
	t.Helper()
	return qaExportScenario(t, fixtureName, mutate)
}

func qaXattrCrashOps(t *testing.T) []crashOp {
	in := func(fs *FS, path string) *Inode { return resolve(t, fs, path) }
	set := func(path, name string, value []byte) func(fs *FS) error {
		return func(fs *FS) error { return fs.XattrSet(in(fs, path), qaName(t, name), value, 0) }
	}
	remove := func(path, name string) func(fs *FS) error {
		return func(fs *FS) error { return fs.XattrRemove(in(fs, path), qaName(t, name)) }
	}
	sync := func(fs *FS) error { return fs.Sync() }
	return []crashOp{
		{name: "cow-shared", run: set("/share-a", "user.shared", bytes.Repeat([]byte{'Q'}, 700))},
		{name: "add-extra", run: set("/share-a", "user.extra", []byte("cow-extra-0123456789abcdefghij"))},
		{name: "sync", run: sync},
		{name: "remove-extra", run: remove("/share-a", "user.extra")},
		{name: "remove-shared2-a", run: remove("/share-a", "user.shared2")},
		{name: "set-plain", run: set("/plain", "user.plain", []byte("plain-value"))},
		{name: "sync", run: sync},
		{name: "remove-shared2-b", run: remove("/share-b", "user.shared2")},
		{name: "remove-shared-b", run: remove("/share-b", "user.shared")},
		{name: "remove-shared-a", run: remove("/share-a", "user.shared")},
		{name: "remove-plain", run: remove("/plain", "user.plain")},
	}
}

func qaExportXattrCrashMode(t *testing.T, dir, prefix string, syncEvery int) int {
	t.Helper()
	device := newCrashDevice(fixture(t, "xattr-shared").data)
	fs := ok(mountScratch(device, testClock()))
	ops := qaXattrCrashOps(t)
	ends := []int{len(device.events)}
	synced := []int{len(device.events)}
	for index, op := range ops {
		if err := op.run(fs); err != nil {
			t.Fatalf("%s: %v", op.name, err)
		}
		ends = append(ends, len(device.events))
		synced = append(synced, -1)
		if syncEvery > 0 && (index+1)%syncEvery == 0 {
			if err := fs.Sync(); err != nil {
				t.Fatal(err)
			}
			synced[index+1] = len(device.events)
		} else if op.name == "sync" {
			synced[index+1] = len(device.events)
		}
	}
	if err := fs.Unmount(); err != nil {
		t.Fatal(err)
	}
	seenPoints := map[int]bool{}
	var candidates []int
	add := func(point int) {
		if point >= 0 && point <= len(device.events) && !seenPoints[point] {
			seenPoints[point] = true
			candidates = append(candidates, point)
		}
	}
	for index := 1; index < len(ends); index++ {
		for delta := 0; delta <= 3; delta++ {
			add(ends[index] - delta)
			if synced[index] >= 0 {
				add(synced[index] - delta)
			}
		}
	}
	sort.Ints(candidates)
	random := rand.New(rand.NewSource(99))
	exported := 0
	seenStates := map[string]bool{}
	for _, point := range candidates {
		if exported >= 8 {
			break
		}
		image := device.imageAt(point, random)
		recovered, reopened := recoverAt(t, append([]byte(nil), image...))
		txns := reopened.Recovery().Transactions
		var tree string
		var paths []string
		if txns > 0 {
			tree = volumeManifest(t, reopened)
			paths = qaXattrExportPaths(t, reopened)
		}
		if err := reopened.Unmount(); err != nil {
			t.Fatalf("%s cut %d: unmount after recovery: %v", prefix, point, err)
		}
		if txns == 0 {
			continue
		}
		if err := verifyVolume(recovered); err != nil {
			t.Fatalf("%s cut %d: verifyVolume after recovery: %v", prefix, point, err)
		}
		xa := qaXattrManifest(t, recovered.data, paths)
		signature := tree + "\x00" + xa
		if seenStates[signature] {
			continue
		}
		seenStates[signature] = true
		name := fmt.Sprintf("%s-%02d", prefix, exported)
		qaWriteExportImage(t, dir, name, image, tree, xa)
		// The clean image produced by GoOS production recovery + unmount of
		// the same cut lets the checker prove GoOS's torn-primary recovery
		// independently of e2fsck's backup-superblock path.
		if err := os.WriteFile(filepath.Join(dir, name+".recovered"), recovered.data, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s cut %d: %d replayed transactions, exported %s (+ recovered image)", prefix, point, txns, name)
		exported++
	}
	return exported
}

// TestExportXattrCrashImages writes deterministic dirty cut images with the
// recovered GoOS manifest, for sync-each and batched xattr workloads.
func TestExportXattrCrashImages(t *testing.T) {
	out := os.Getenv("GOOS_EXT4_XATTR_EXPORT")
	if out == "" {
		t.Skip("GOOS_EXT4_XATTR_EXPORT not set")
	}
	dir := filepath.Join(out, "crash")
	total := 0
	for _, mode := range []struct {
		prefix    string
		syncEvery int
	}{
		{"sync", 1},
		{"batch", 0},
	} {
		n := qaExportXattrCrashMode(t, dir, mode.prefix, mode.syncEvery)
		if n < 3 {
			t.Fatalf("%s: exported only %d crash cuts, want at least 3", mode.prefix, n)
		}
		t.Logf("%s: exported %d crash cuts", mode.prefix, n)
		total += n
	}
	if total < 6 {
		t.Fatalf("exported only %d crash cuts", total)
	}
}
