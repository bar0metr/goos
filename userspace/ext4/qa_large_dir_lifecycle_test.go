package ext4

import (
	"fmt"
	"reflect"
	"testing"
)

func qaLdReadSequence(t *testing.T, fs *FS, dir *Inode) []string {
	t.Helper()
	var names []string
	if _, err := fs.ReadDir(dir, 0, func(entry *DirEntry) bool {
		names = append(names, string(entry.Name()))
		return true
	}); err != nil {
		t.Fatalf("ReadDir sequence: %v", err)
	}
	return names
}

func qaLdPrefetchSequence(t *testing.T, fs *FS, dir *Inode) []string {
	t.Helper()
	var entries [MaxReaddirPrefetchEntries]DirEntry
	var inodes [MaxReaddirPrefetchEntries]Inode
	var names []string
	cursor := uint64(0)
	for pages := 0; ; pages++ {
		if pages > 100000 {
			t.Fatal("PrefetchDir cursor does not progress")
		}
		count, next, end, err := fs.PrefetchDir(fs.List(), dir, cursor, &entries, &inodes)
		if err != nil {
			t.Fatalf("PrefetchDir: %v", err)
		}
		for i := 0; i < count; i++ {
			names = append(names, string(entries[i].Name()))
		}
		if end {
			return names
		}
		if next <= cursor {
			t.Fatalf("PrefetchDir cursor went from %d to %d", cursor, next)
		}
		cursor = next
	}
}

func qaLdReadPaged(t *testing.T, fs *FS, dir *Inode, limit int) []string {
	t.Helper()
	var names []string
	cursor := uint64(0)
	for pages := 0; cursor < dir.Size; pages++ {
		if pages > 100000 {
			t.Fatal("ReadDir pagination does not progress")
		}
		taken := 0
		next, err := fs.ReadDir(dir, cursor, func(entry *DirEntry) bool {
			if taken == limit {
				return false
			}
			names = append(names, string(entry.Name()))
			taken++
			return true
		})
		if err != nil {
			t.Fatalf("ReadDir paged: %v", err)
		}
		if next <= cursor && next < dir.Size {
			t.Fatalf("ReadDir cursor went from %d to %d", cursor, next)
		}
		cursor = next
	}
	return names
}

func qaLdAssertSameNames(t *testing.T, what string, got []string, want map[string]uint32) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d names, want %d", what, len(got), len(want))
	}
	seen := make(map[string]bool, len(got))
	for _, name := range got {
		if seen[name] {
			t.Fatalf("%s: duplicate name %q", what, name)
		}
		if _, exists := want[name]; !exists {
			t.Fatalf("%s: unexpected name %q", what, name)
		}
		seen[name] = true
	}
}

func qaLdNameMap(t *testing.T, fs *FS, dir *Inode) map[string]uint32 {
	t.Helper()
	return qaLdReadNames(t, fs, dir)
}

func TestQALargeDirDeepCRUDAndPrefetch(t *testing.T) {
	built := qaLdBuilt(t, "cascade-d2-crud", "many", true, qaLdDepth2CascadePlan(qaLdMetaNodeLimit))
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	want := qaLdNameMap(t, fs, dir)
	if len(want) != len(built.names) {
		t.Fatalf("initial names %d, want %d", len(want), len(built.names))
	}
	qaLdLookupAll(t, fs, dir, built.names, want)
	dirInode := ok(fs.Inode(dir.Number))
	beforeSeq := qaLdReadSequence(t, fs, dir)
	beforePrefetch := qaLdPrefetchSequence(t, fs, dir)
	if !reflect.DeepEqual(beforeSeq, beforePrefetch) {
		t.Fatalf("initial ReadDir and PrefetchDir order differ")
	}
	qaLdAssertSameNames(t, "initial ReadDir", beforeSeq, want)
	// Paging at several sizes must reproduce the same sequence.
	for _, limit := range []int{1, 7, 64, MaxReaddirPrefetchEntries} {
		paged := qaLdReadPaged(t, fs, dir, limit)
		if !reflect.DeepEqual(paged, beforeSeq) {
			t.Fatalf("paged ReadDir limit=%d order differs from full ReadDir", limit)
		}
	}

	// The cascade insert.
	created, err := fs.Create(dir, []byte(built.newName), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("cascade create: %v", err)
	}
	want[built.newName] = created.Number
	dir = ok(fs.Inode(dir.Number))
	// Immediate listing through both paths must see the committed/pending
	// mutation (prefetch invalidation and decoded-batch coherence).
	afterInsertPrefetch := qaLdPrefetchSequence(t, fs, dir)
	qaLdAssertSameNames(t, "prefetch after cascade insert", afterInsertPrefetch, want)
	qaLdAssertSameNames(t, "readdir after cascade insert", qaLdReadSequence(t, fs, dir), want)
	qaLdLookupAll(t, fs, dir, append(append([]string{}, built.names...), built.newName), want)

	// Ordinary creates and deletes in the deep tree.
	var extras []string
	for i := 0; i < 12; i++ {
		name := fmt.Sprintf("qa-extra-%02d", i)
		extra, err := fs.Create(dir, []byte(name), ModeRegular|0o644, 0, 0)
		if err != nil {
			t.Fatalf("deep create %d: %v", i, err)
		}
		extras = append(extras, name)
		want[name] = extra.Number
	}
	dir = ok(fs.Inode(dir.Number))
	var deleted []string
	for i := 0; i < len(built.names) && len(deleted) < 12; i += 89 {
		name := built.names[i]
		if err := fs.Unlink(dir, []byte(name)); err != nil {
			t.Fatalf("deep unlink %q: %v", name, err)
		}
		delete(want, name)
		deleted = append(deleted, name)
		dir = ok(fs.Inode(dir.Number))
		if _, _, err := fs.Lookup(dir, []byte(name)); KindOf(err) != KindNotFound {
			t.Fatalf("lookup deleted %q: %v, want not found", name, err)
		}
	}
	// Reinsert the deleted names; inode numbers may be reused, so compare
	// with the fresh create result.
	for _, name := range deleted {
		created, err := fs.Create(dir, []byte(name), ModeRegular|0o644, 0, 0)
		if err != nil {
			t.Fatalf("reinsert %q: %v", name, err)
		}
		want[name] = created.Number
	}
	dir = ok(fs.Inode(dir.Number))
	// Delete and reinsert an extra so the slot-reuse path is exercised too.
	if err := fs.Unlink(dir, []byte(extras[0])); err != nil {
		t.Fatal(err)
	}
	delete(want, extras[0])
	reused, err := fs.Create(dir, []byte(extras[0]), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	want[extras[0]] = reused.Number
	dir = ok(fs.Inode(dir.Number))

	// Cross-directory rename both ways and replace-victim rename into the
	// deep directory.
	other := ok(fs.Mkdir(root(t, fs), []byte("qa-other"), 0o755, 0, 0))
	src, err := fs.Create(dir, []byte("rename-src"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	want["rename-src"] = src.Number
	dir = ok(fs.Inode(dir.Number))
	if err := fs.Rename(dir, []byte("rename-src"), other, []byte("rename-dst")); err != nil {
		t.Fatalf("rename deep->other: %v", err)
	}
	delete(want, "rename-src")
	dir = ok(fs.Inode(dir.Number))
	other = ok(fs.Inode(other.Number))
	if _, _, err := fs.Lookup(dir, []byte("rename-src")); KindOf(err) != KindNotFound {
		t.Fatalf("source name after rename: %v", err)
	}
	if number, _, err := fs.Lookup(other, []byte("rename-dst")); err != nil || number != src.Number {
		t.Fatalf("destination after rename: %d, %v; want %d", number, err, src.Number)
	}
	victim := built.names[0]
	if err := fs.Rename(other, []byte("rename-dst"), dir, []byte(victim)); err != nil {
		t.Fatalf("rename other->deep replacing %q: %v", victim, err)
	}
	want[victim] = src.Number
	dir = ok(fs.Inode(dir.Number))
	other = ok(fs.Inode(other.Number))
	if number, _, err := fs.Lookup(dir, []byte(victim)); err != nil || number != src.Number {
		t.Fatalf("victim after replace: %d, %v; want %d", number, err, src.Number)
	}
	if _, _, err := fs.Lookup(other, []byte("rename-dst")); KindOf(err) != KindNotFound {
		t.Fatalf("rename destination still present: %v", err)
	}
	// Rename a fresh name back from other to the deep directory.
	back, err := fs.Create(other, []byte("back-src"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	other = ok(fs.Inode(other.Number))
	if err := fs.Rename(other, []byte("back-src"), dir, []byte("back-dst")); err != nil {
		t.Fatalf("rename other->deep: %v", err)
	}
	want["back-dst"] = back.Number
	dir = ok(fs.Inode(dir.Number))

	// An indexed subdirectory moved out of and back into the deep tree:
	// setDotDot must reseal its dx root and preserve its contents.
	sub := ok(fs.Mkdir(dir, []byte("sub"), 0o755, 0, 0))
	want["sub"] = sub.Number
	for i := 0; i < 600; i++ {
		if _, err := fs.Create(ok(fs.Inode(sub.Number)), []byte(fmt.Sprintf("s%04d", i)), ModeRegular|0o644, 0, 0); err != nil {
			t.Fatalf("sub create %d: %v", i, err)
		}
	}
	subNow := ok(fs.Inode(sub.Number))
	if !fs.isIndexed(subNow) {
		t.Fatal("subdirectory did not become indexed")
	}
	if err := fs.Rename(dir, []byte("sub"), root(t, fs), []byte("moved-sub")); err != nil {
		t.Fatalf("move indexed subdir out of deep tree: %v", err)
	}
	delete(want, "sub")
	dir = ok(fs.Inode(dir.Number))
	moved := lookupInode(t, fs, root(t, fs), "moved-sub")
	if parent, err := fs.dotDot(moved); err != nil || parent != RootInode {
		t.Fatalf("moved subdir dotdot: %d, %v; want root", parent, err)
	}
	movedSubNames := qaLdReadNames(t, fs, moved)
	if len(movedSubNames) != 600 {
		t.Fatalf("moved subdir names %d, want 600", len(movedSubNames))
	}
	if err := fs.Rename(root(t, fs), []byte("moved-sub"), dir, []byte("imported-sub")); err != nil {
		t.Fatalf("move indexed subdir into deep tree: %v", err)
	}
	dir = ok(fs.Inode(dir.Number))
	imported := lookupInode(t, fs, ok(fs.Inode(dir.Number)), "imported-sub")
	want["imported-sub"] = imported.Number
	if parent, err := fs.dotDot(imported); err != nil || parent != dir.Number {
		t.Fatalf("imported subdir dotdot: %d, %v; want %d", parent, err, dir.Number)
	}
	for name, inode := range movedSubNames {
		number, _, err := fs.Lookup(imported, []byte(name))
		if err != nil || number != inode {
			t.Fatalf("sub name %q: %d, %v; want %d", name, number, err, inode)
		}
	}

	// The deep directory still has every expected entry and both walkers
	// agree after the mutations.
	finalSeq := qaLdReadSequence(t, fs, dir)
	finalPrefetch := qaLdPrefetchSequence(t, fs, dir)
	if !reflect.DeepEqual(finalSeq, finalPrefetch) {
		t.Fatal("final ReadDir and PrefetchDir order differ")
	}
	qaLdAssertSameNames(t, "final ReadDir", finalSeq, want)
	qaLdLookupAll(t, fs, dir, built.names, want)
	dirAfter := ok(fs.Inode(dir.Number))
	if dirAfter.Number != dirInode.Number || dirAfter.Generation != dirInode.Generation {
		t.Fatalf("deep directory identity changed: %d/%d -> %d/%d", dirInode.Number, dirInode.Generation, dirAfter.Number, dirAfter.Generation)
	}
	if !fs.isIndexed(dirAfter) {
		t.Fatal("deep directory lost the index flag")
	}
	if _, levels, _, _ := qaLdRootInfo(t, fs, dirAfter); levels != 2 {
		t.Fatalf("deep directory depth %d, want 2", levels)
	}
	syncCheck(t, fs, device)
	reread := mount(t, device)
	rdir := built.dir(t, reread)
	qaLdAssertSameNames(t, "remounted ReadDir", qaLdReadSequence(t, reread, rdir), want)
	qaLdLookupAll(t, reread, rdir, built.names, want)
	if !reflect.DeepEqual(qaLdReadSequence(t, reread, rdir), qaLdPrefetchSequence(t, reread, rdir)) {
		t.Fatal("remounted ReadDir and PrefetchDir differ")
	}
	// Writable remount on the deep tree.
	device2 := &scratchDevice{data: append([]byte(nil), device.data...)}
	rewrite, err := mountScratch(device2, testClock())
	if err != nil {
		t.Fatalf("writable remount: %v", err)
	}
	rdir2 := built.dir(t, rewrite)
	again, err := rewrite.Create(rdir2, []byte("after-remount"), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("create after writable remount: %v", err)
	}
	rdir2 = ok(rewrite.Inode(rdir2.Number))
	if _, _, err := rewrite.Lookup(rdir2, []byte("after-remount")); err != nil {
		t.Fatalf("lookup after writable remount: %v", err)
	}
	if again.Number == 0 {
		t.Fatal("zero inode after writable remount")
	}
	syncCheck(t, rewrite, device2)
}

func TestQALargeDirCRC16Lifecycle(t *testing.T) {
	plan := qaLdTreePlan{
		root:      []*qaPlanNode{qaLdLeaf(), qaLdLeaf(), qaLdLeaf()},
		leafSizes: []int{1, -1, 1},
		target:    1,
	}
	built := qaLdBuilt(t, "crc16-lifecycle", "legacy", false, plan)
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	_, levels, count, limit := qaLdRootInfo(t, fs, dir)
	if levels != 0 || count != 3 || limit != qaLdCRCRootLimit {
		t.Fatalf("CRC16 fixture root: levels=%d count=%d limit=%d", levels, count, limit)
	}
	after, want := qaLdInsertAndVerify(t, fs, device, built, 1)
	_, levels, count, _ = qaLdRootInfo(t, fs, ok(fs.Inode(after.Number)))
	if levels != 0 || count != 4 {
		t.Fatalf("CRC16 after split root: levels=%d count=%d", levels, count)
	}
	deepDir := ok(fs.Inode(after.Number))
	// Delete and reinsert in the CRC16 tree.
	victim := built.names[0]
	if err := fs.Unlink(deepDir, []byte(victim)); err != nil {
		t.Fatalf("CRC16 unlink: %v", err)
	}
	delete(want, victim)
	deepDir = ok(fs.Inode(deepDir.Number))
	if _, _, err := fs.Lookup(deepDir, []byte(victim)); KindOf(err) != KindNotFound {
		t.Fatalf("CRC16 deleted lookup: %v", err)
	}
	reinserted, err := fs.Create(deepDir, []byte(victim), ModeRegular|0o644, 0, 0)
	if err != nil {
		t.Fatalf("CRC16 reinsert: %v", err)
	}
	want[victim] = reinserted.Number
	deepDir = ok(fs.Inode(deepDir.Number))
	qaLdAssertNames(t, fs, ok(fs.Inode(after.Number)), want)
	syncCheck(t, fs, device)
	reread := mount(t, device)
	rdir := built.dir(t, reread)
	qaLdAssertNames(t, reread, rdir, want)
	qaLdLookupAll(t, reread, rdir, built.names, want)
}
