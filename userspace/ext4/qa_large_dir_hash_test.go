package ext4

import (
	"fmt"
	"sort"
	"testing"
)

type qaLdHashCase struct {
	name     string
	raw      uint8
	unsigned bool
	version  uint8
}

func qaLdHashCases() []qaLdHashCase {
	return []qaLdHashCase{
		{"legacy", hashLegacy, false, hashLegacy},
		{"half_md4", hashHalfMD4, false, hashHalfMD4},
		{"tea", hashTEA, false, hashTEA},
		{"legacy-unsigned", hashLegacy, true, hashLegacyUnsigned},
		{"half_md4-unsigned", hashHalfMD4, true, hashHalfMD4Unsigned},
		{"tea-unsigned", hashTEA, true, hashTEAUnsigned},
	}
}

func qaLdLinksSeed(t *testing.T) [4]uint32 {
	t.Helper()
	fs := mount(t, fixture(t, "links"))
	return fs.sb.HashSeed
}

func qaLdFindCollisions(t *testing.T, version uint8, seed [4]uint32, want int) ([]string, uint32) {
	t.Helper()
	first := map[uint32]string{}
	second := map[uint32]string{}
	for i := 0; i < 9999999; i++ {
		name := fmt.Sprintf("c%07d", i)
		h, ok := dirHash([]byte(name), version, &seed)
		if !ok {
			t.Fatalf("hash version %d unsupported", version)
		}
		if h < 0x10000000 || h > 0x70000000 {
			continue
		}
		if other, exists := second[h]; exists {
			if want == 3 {
				return []string{other, first[h], name}, h
			}
			continue
		}
		if other, exists := first[h]; exists {
			second[h] = name
			if want == 2 {
				return []string{other, name}, h
			}
			continue
		}
		first[h] = name
	}
	t.Fatalf("no %d-way collision for hash version %d", want, version)
	return nil, 0
}

func qaLdNamesForHash(t *testing.T, version uint8, seed [4]uint32, h uint32, less, greater int, exclude map[string]bool) []string {
	t.Helper()
	var low, high []string
	for i := 0; i < 9999999 && (len(low) < less || len(high) < greater); i++ {
		name := fmt.Sprintf("n%07d", i)
		if exclude[name] {
			continue
		}
		got, ok := dirHash([]byte(name), version, &seed)
		if !ok {
			t.Fatalf("hash version %d unsupported", version)
		}
		switch {
		case got < h && len(low) < less:
			low = append(low, name)
			exclude[name] = true
		case got > h && len(high) < greater:
			high = append(high, name)
			exclude[name] = true
		}
	}
	if len(low) != less || len(high) != greater {
		t.Fatalf("only found %d/%d names below/above collision hash %#x", len(low), len(high), h)
	}
	return append(low, high...)
}

func qaLdFindNewName(t *testing.T, version uint8, seed [4]uint32, h uint32, above bool, exclude map[string]bool) (string, uint32) {
	t.Helper()
	for i := 0; i < 9999999; i++ {
		name := fmt.Sprintf("d%07d", i)
		if exclude[name] {
			continue
		}
		got, ok := dirHash([]byte(name), version, &seed)
		if !ok {
			t.Fatalf("hash version %d unsupported", version)
		}
		if above && got > h {
			return name, got
		}
		if !above && got < h {
			return name, got
		}
	}
	t.Fatalf("no candidate name on requested side of %#x", h)
	return "", 0
}

// TestQALargeDirHashVariants exercises every supported directory hash,
// signed and unsigned, with names carrying bytes above 0x7f on a volume
// whose default hash is switched to each algorithm. The synthetic tree is
// built from raw hashes; the production reader must find every name back.
func TestQALargeDirHashVariants(t *testing.T) {
	seed := qaLdLinksSeed(t)
	custom := []string{"a-1", "\xe9-1", "b-2", "\xff-2", "c-3", "\x80-3", "d-4"}
	for _, tc := range qaLdHashCases() {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			raw := tc.raw
			plan := qaLdTreePlan{
				root:      []*qaPlanNode{qaLdLeaf(), qaLdLeaf()},
				leafSizes: []int{4, 3},
				target:    0,
			}
			built := qaLdBuiltWith(t, "hash-"+tc.name, "links",
				qaLdBuildOptions{hash: &raw, unsigned: tc.unsigned, names: custom}, plan)
			fs, device := built.open(t)
			dir := built.dir(t, fs)
			version, levels, count, limit := qaLdRootInfo(t, fs, dir)
			if version != tc.version || levels != 0 || count != 2 || limit != qaLdMetaRootLimit {
				t.Fatalf("root info: version=%d levels=%d count=%d limit=%d; want version %d", version, levels, count, limit, tc.version)
			}
			// All custom names must survive sorting/packing and be found.
			got := qaLdReadNames(t, fs, dir)
			if len(got) != len(custom) {
				t.Fatalf("ReadDir saw %d names, want %d", len(got), len(custom))
			}
			for _, name := range custom {
				number, _, err := fs.Lookup(dir, []byte(name))
				if err != nil {
					t.Fatalf("lookup %q: %v", name, err)
				}
				if number == 0 || got[name] != number {
					t.Fatalf("lookup %q inode %d, readdir %d", name, number, got[name])
				}
				h, ok := dirHash([]byte(name), tc.version, &seed)
				if !ok {
					t.Fatalf("hash version %d unsupported", tc.version)
				}
				if h&1 != 0 {
					t.Fatalf("hash of %q has low bit set: %#x", name, h)
				}
			}
			for _, missing := range []string{"a-2", "\xe9-9", "not-here"} {
				if _, _, err := fs.Lookup(dir, []byte(missing)); KindOf(err) != KindNotFound {
					t.Fatalf("missing lookup %q: %v, want not found", missing, err)
				}
			}
			syncCheck(t, fs, device)
		})
	}
}

// TestQALargeDirCollisionSplit exercises a leaf split at an equal-hash
// boundary for every supported hash: the separator must carry the
// continuation bit and lookup must reach both sides of the collision.
func TestQALargeDirCollisionSplit(t *testing.T) {
	seed := qaLdLinksSeed(t)
	for _, tc := range qaLdHashCases() {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			pair, h := qaLdFindCollisions(t, tc.version, seed, 2)
			exclude := map[string]bool{pair[0]: true, pair[1]: true}
			fillers := qaLdNamesForHash(t, tc.version, seed, h, 126, 127, exclude)
			newName, newHash := qaLdFindNewName(t, tc.version, seed, h, true, exclude)
			if newHash < h {
				t.Fatalf("new name hash %#x below collision %#x", newHash, h)
			}
			names := append(append([]string{}, fillers[:126]...), pair[0], pair[1])
			names = append(names, fillers[126:]...)
			raw := tc.raw
			plan := qaLdTreePlan{
				root:      []*qaPlanNode{qaLdLeaf()},
				leafSizes: []int{-1},
				target:    0,
			}
			built := qaLdBuiltWith(t, "collision-split-"+tc.name, "links",
				qaLdBuildOptions{hash: &raw, unsigned: tc.unsigned, names: names, newName: newName}, plan)
			fs, device := built.open(t)
			dir := built.dir(t, fs)
			version, levels, count, _ := qaLdRootInfo(t, fs, dir)
			if version != tc.version || levels != 0 || count != 1 {
				t.Fatalf("before collision split: version=%d levels=%d count=%d", version, levels, count)
			}
			before := qaLdReadNames(t, fs, dir)
			qaLdLookupAll(t, fs, dir, names, before)
			if len(before) != len(names) {
				t.Fatalf("before collision split ReadDir %d want %d", len(before), len(names))
			}
			for _, name := range pair {
				loc, err := fs.findIndexed(dir, []byte(name))
				if err != nil || loc.logical != 1 {
					t.Fatalf("before split %q is at block %d, %v; want 1", name, loc.logical, err)
				}
			}
			if _, err := fs.Create(dir, []byte(newName), ModeRegular|0o644, 0, 0); err != nil {
				t.Fatalf("create split into collision: %v", err)
			}
			dir = ok(fs.Inode(dir.Number))
			post := qaLdReadNames(t, fs, dir)
			if len(post) != len(names)+1 {
				t.Fatalf("after collision split ReadDir %d want %d", len(post), len(names)+1)
			}
			qaLdLookupAll(t, fs, dir, append(append([]string{}, names...), newName), post)
			_, levels, count, _ = qaLdRootInfo(t, fs, dir)
			if levels != 0 || count != 2 {
				t.Fatalf("after collision split root levels=%d count=%d, want 0/2", levels, count)
			}
			root, err := fs.dirBlock(dir, 0)
			if err != nil {
				t.Fatal(err)
			}
			separator := le32(root, dxRootEntries+8)
			if separator != h|1 || separator&1 == 0 {
				t.Fatalf("collision split separator %#x, want %#x (h|1)", separator, h|1)
			}
			// Left leaf keeps one member of the pair; the right new leaf
			// holds the other and the newly inserted name.
			loc0, err := fs.findIndexed(dir, []byte(pair[0]))
			if err != nil || loc0.logical != 1 {
				t.Fatalf("pair[0] at block %d, %v; want left block 1", loc0.logical, err)
			}
			loc1, err := fs.findIndexed(dir, []byte(pair[1]))
			if err != nil || loc1.logical != 2 {
				t.Fatalf("pair[1] at block %d, %v; want right block 2", loc1.logical, err)
			}
			locNew, err := fs.findIndexed(dir, []byte(newName))
			if err != nil || locNew.logical != 2 {
				t.Fatalf("new name at block %d, %v; want right block 2", locNew.logical, err)
			}
			// A missing name hashing below the collision hash descends the
			// left leaf and must stop there rather than following a chain.
			missing, _ := qaLdFindNewName(t, tc.version, seed, h, false, map[string]bool{
				newName: true, pair[0]: true, pair[1]: true,
			})
			if _, _, err := fs.Lookup(dir, []byte(missing)); KindOf(err) != KindNotFound {
				t.Fatalf("missing lookup below collision: %v", err)
			}
			syncCheck(t, fs, device)
			reread := mount(t, device)
			rdir := built.dir(t, reread)
			qaLdLookupAll(t, reread, rdir, append(append([]string{}, names...), newName), post)
			for _, name := range pair {
				if _, _, err := reread.Lookup(rdir, []byte(name)); err != nil {
					t.Fatalf("remount lookup %q: %v", name, err)
				}
			}
			if _, _, err := reread.Lookup(rdir, []byte(newName)); err != nil {
				t.Fatalf("remount lookup new collision name: %v", err)
			}
		})
	}
}

// TestQALargeDirMultiLeafCollisionChain exercises a continuation chain
// spanning three leaves, as Linux can produce when one major hash has
// several names; one half_md4 fixture is sufficient to prove the lookup
// loop advances through more than one continuation.
func TestQALargeDirMultiLeafCollisionChain(t *testing.T) {
	seed := qaLdLinksSeed(t)
	version := uint8(hashHalfMD4)
	triple, h := qaLdFindCollisions(t, version, seed, 3)
	sort.Slice(triple, func(i, j int) bool { return triple[i] < triple[j] })
	exclude := map[string]bool{triple[0]: true, triple[1]: true, triple[2]: true}
	fillers := qaLdNamesForHash(t, version, seed, h, 254, 0, exclude)
	names := append(append([]string{}, fillers...), triple...)
	plan := qaLdTreePlan{
		root:      []*qaPlanNode{qaLdLeaf(), qaLdLeaf(), qaLdLeaf()},
		leafSizes: []int{-1, 1, 1},
		target:    0,
	}
	built := qaLdBuiltWith(t, "collision-chain-half_md4", "links",
		qaLdBuildOptions{names: names}, plan)
	fs, device := built.open(t)
	dir := built.dir(t, fs)
	versionGot, levels, count, _ := qaLdRootInfo(t, fs, dir)
	if versionGot != version || levels != 0 || count != 3 {
		t.Fatalf("multi-leaf chain root: version=%d levels=%d count=%d", versionGot, levels, count)
	}
	root, err := fs.dirBlock(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	for entry := 1; entry < 3; entry++ {
		got := le32(root, dxRootEntries+8*entry)
		if got != h|1 || got&1 == 0 {
			t.Fatalf("root separator %d = %#x, want %#x", entry, got, h|1)
		}
	}
	got := qaLdReadNames(t, fs, dir)
	if len(got) != len(names) {
		t.Fatalf("ReadDir %d names, want %d", len(got), len(names))
	}
	for i, name := range triple {
		number, _, err := fs.Lookup(dir, []byte(name))
		if err != nil || number != got[name] {
			t.Fatalf("lookup collision member %d %q: inode %d, %v; want %d", i, name, number, err, got[name])
		}
		loc, err := fs.findIndexed(dir, []byte(name))
		if err != nil || loc.logical != uint64(i+1) {
			t.Fatalf("collision member %d at block %d, %v; want %d", i, loc.logical, err, i+1)
		}
	}
	missing, _ := qaLdFindNewName(t, version, seed, h, false, map[string]bool{
		triple[0]: true, triple[1]: true, triple[2]: true,
	})
	if _, _, err := fs.Lookup(dir, []byte(missing)); KindOf(err) != KindNotFound {
		t.Fatalf("missing below collision chain: %v", err)
	}
	missingAbove, _ := qaLdFindNewName(t, version, seed, h, true, map[string]bool{
		triple[0]: true, triple[1]: true, triple[2]: true,
	})
	if _, _, err := fs.Lookup(dir, []byte(missingAbove)); KindOf(err) != KindNotFound {
		t.Fatalf("missing above collision chain: %v", err)
	}
	syncCheck(t, fs, device)
	reread := mount(t, device)
	rdir := built.dir(t, reread)
	for _, name := range triple {
		if _, _, err := reread.Lookup(rdir, []byte(name)); err != nil {
			t.Fatalf("remount chain lookup %q: %v", name, err)
		}
	}
}
