package ext4

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func qaLdMetric(t *testing.T, out *[]string, workload, key string, value any) {
	t.Helper()
	line := fmt.Sprintf("%s\t%s\t%v", workload, key, value)
	*out = append(*out, line)
	t.Logf("METRIC %s", line)
}

func qaLdWriteMetrics(t *testing.T, lines []string) {
	t.Helper()
	dir := os.Getenv("GOOS_EXT4_LARGE_DIR_METRICS")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("metrics directory: %v", err)
	}
	path := filepath.Join(dir, "large-dir-host-workloads.tsv")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("open metrics: %v", err)
	}
	if _, err := file.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		file.Close()
		t.Fatalf("write metrics: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close metrics: %v", err)
	}
}

func qaLdWorkloadName(prefix string, i int) string {
	return fmt.Sprintf("%s-%013d", prefix, i)
}

func qaLdSampleNames(t *testing.T, fs *FS, dir *Inode, total int, step int) {
	t.Helper()
	for i := 0; i < total; i += step {
		name := qaLdWorkloadName("n", i)
		if _, _, err := fs.Lookup(dir, []byte(name)); err != nil {
			t.Fatalf("lookup %s: %v", name, err)
		}
	}
}

// TestQALargeDirWorkload10k creates 10k names through hard links (one
// target inode), checks the indexed tree and records host timing, device
// counters and heap allocation. Host numbers are labelled host, not KVM.
func TestQALargeDirWorkload10k(t *testing.T) {
	fs, device := scratch(t, "canonical")
	target := lookupInode(t, fs, root(t, fs), "hello.txt")
	dir := ok(fs.Mkdir(root(t, fs), []byte("qa-bench10k"), 0o755, 0, 0))
	var metrics []string
	infoBefore := fs.Info()
	runtime.GC()
	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	reads, writes, flushes := device.reads, device.writes, device.flushes
	start := time.Now()
	const total = 10000
	for i := 0; i < total; i++ {
		if err := fs.Link(dir, []byte(qaLdWorkloadName("n", i)), target); err != nil {
			t.Fatalf("link %d: %v", i, err)
		}
	}
	dir = ok(fs.Inode(dir.Number))
	elapsed := time.Since(start)
	runtime.GC()
	runtime.ReadMemStats(&memAfter)
	infoAfter := fs.Info()
	if !fs.isIndexed(ok(fs.Inode(dir.Number))) {
		t.Fatal("10k-name directory is not indexed")
	}
	if _, levels, count, limit := qaLdRootInfo(t, fs, ok(fs.Inode(dir.Number))); levels != 0 || count > limit {
		t.Fatalf("10k directory root: levels=%d count=%d limit=%d", levels, count, limit)
	}
	qaLdSampleNames(t, fs, dir, total, 97)
	got := qaLdReadNames(t, fs, dir)
	if len(got) != total {
		t.Fatalf("10k ReadDir %d names, want %d", len(got), total)
	}
	prefetch := qaLdPrefetchSequence(t, fs, dir)
	if len(prefetch) != total {
		t.Fatalf("10k PrefetchDir %d names, want %d", len(prefetch), total)
	}
	// Delete and reinsert ten names from the workload.
	for i := 0; i < 10; i++ {
		name := qaLdWorkloadName("n", i*1000)
		if err := fs.Unlink(dir, []byte(name)); err != nil {
			t.Fatalf("unlink %s: %v", name, err)
		}
		if err := fs.Link(dir, []byte(name), target); err != nil {
			t.Fatalf("relink %s: %v", name, err)
		}
	}
	dir = ok(fs.Inode(dir.Number))
	if err := fs.Sync(); err != nil {
		t.Fatalf("10k sync: %v", err)
	}
	qaLdMetric(t, &metrics, "10k", "names", total)
	qaLdMetric(t, &metrics, "10k", "name_len", len(qaLdWorkloadName("n", 1)))
	qaLdMetric(t, &metrics, "10k", "elapsed_ns", elapsed.Nanoseconds())
	qaLdMetric(t, &metrics, "10k", "ns_per_create", float64(elapsed.Nanoseconds())/float64(total))
	qaLdMetric(t, &metrics, "10k", "device_reads", device.reads-reads)
	qaLdMetric(t, &metrics, "10k", "device_writes", device.writes-writes)
	qaLdMetric(t, &metrics, "10k", "device_flushes", device.flushes-flushes)
	qaLdMetric(t, &metrics, "10k", "dir_bytes", ok(fs.Inode(dir.Number)).Size)
	qaLdMetric(t, &metrics, "10k", "blocks_used", infoBefore.FreeBlocks-infoAfter.FreeBlocks)
	qaLdMetric(t, &metrics, "10k", "total_alloc_bytes", memAfter.TotalAlloc-memBefore.TotalAlloc)
	qaLdMetric(t, &metrics, "10k", "heap_alloc_bytes", memAfter.HeapAlloc)
	qaLdMetric(t, &metrics, "10k", "env", "host-in-memory")
	qaLdWriteMetrics(t, metrics)
	reread := mount(t, device)
	rdir := lookupInode(t, reread, root(t, reread), "qa-bench10k")
	rg := qaLdReadNames(t, reread, rdir)
	if len(rg) != total {
		t.Fatalf("remount 10k names %d", len(rg))
	}
	for i := 0; i < total; i += 250 {
		name := qaLdWorkloadName("n", i)
		if _, _, err := reread.Lookup(rdir, []byte(name)); err != nil {
			t.Fatalf("remount lookup %s: %v", name, err)
		}
	}
}

// TestQALargeDirWorkload100k exercises a real 100k-name directory on the
// production ext4 code: 15-byte names (24-byte dirents, 170 per leaf)
// force root growth 0->1 and at least one intermediate node split with no
// synthetic tree. Host timing/resource metrics are recorded; KVM is not
// claimed.
func TestQALargeDirWorkload100k(t *testing.T) {
	fs, device := scratch(t, "many")
	dir := ok(fs.Mkdir(root(t, fs), []byte("qa-bench100k"), 0o755, 0, 0))
	targets := []*Inode{
		ok(fs.Create(root(t, fs), []byte("qa-links-a"), ModeRegular|0o644, 0, 0)),
		ok(fs.Create(root(t, fs), []byte("qa-links-b"), ModeRegular|0o644, 0, 0)),
	}
	var metrics []string
	infoBefore := fs.Info()
	runtime.GC()
	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	reads, writes, flushes := device.reads, device.writes, device.flushes
	start := time.Now()
	const total = 100000
	for i := 0; i < total; i++ {
		target := targets[i%2]
		if err := fs.Link(dir, []byte(qaLdWorkloadName("n", i)), target); err != nil {
			t.Fatalf("link %d: %v", i, err)
		}
	}
	dir = ok(fs.Inode(dir.Number))
	elapsed := time.Since(start)
	runtime.GC()
	runtime.ReadMemStats(&memAfter)
	infoAfter := fs.Info()
	dirInode := ok(fs.Inode(dir.Number))
	if !fs.isIndexed(dirInode) {
		t.Fatal("100k-name directory is not indexed")
	}
	_, levels, rootCount, rootLimit := qaLdRootInfo(t, fs, dirInode)
	if levels != 1 {
		t.Fatalf("100k directory depth %d, want 1 (root growth + node split)", levels)
	}
	if rootCount < 2 || rootCount > rootLimit {
		t.Fatalf("100k root count %d, want 2..%d", rootCount, rootLimit)
	}
	for _, node := range qaLdWalkIndex(t, fs, dirInode) {
		if node.count > node.limit {
			t.Fatalf("100k index node count %d over limit %d", node.count, node.limit)
		}
	}
	qaLdSampleNames(t, fs, dir, total, 997)
	readStart := time.Now()
	got := qaLdReadNames(t, fs, dir)
	readElapsed := time.Since(readStart)
	if len(got) != total {
		t.Fatalf("100k ReadDir %d names, want %d", len(got), total)
	}
	readsAfterReadDir := device.reads
	prefetchStart := time.Now()
	prefetch := qaLdPrefetchSequence(t, fs, dir)
	prefetchElapsed := time.Since(prefetchStart)
	prefetchReads := device.reads - readsAfterReadDir
	if len(prefetch) != total {
		t.Fatalf("100k PrefetchDir %d names, want %d", len(prefetch), total)
	}
	if !reflect.DeepEqual(prefetch, qaLdReadSequence(t, fs, dir)) {
		t.Fatal("100k ReadDir and PrefetchDir order differ")
	}
	// Delete and reinsert a few of the last names.
	for i := total - 20; i < total; i++ {
		name := qaLdWorkloadName("n", i)
		if err := fs.Unlink(dir, []byte(name)); err != nil {
			t.Fatalf("100k unlink %s: %v", name, err)
		}
		if err := fs.Link(dir, []byte(name), targets[i%2]); err != nil {
			t.Fatalf("100k relink %s: %v", name, err)
		}
	}
	dirInode = ok(fs.Inode(dir.Number))
	if err := fs.Sync(); err != nil {
		t.Fatalf("100k sync: %v", err)
	}
	qaLdMetric(t, &metrics, "100k", "names", total)
	qaLdMetric(t, &metrics, "100k", "name_len", len(qaLdWorkloadName("n", 1)))
	qaLdMetric(t, &metrics, "100k", "elapsed_ns", elapsed.Nanoseconds())
	qaLdMetric(t, &metrics, "100k", "ns_per_create", float64(elapsed.Nanoseconds())/float64(total))
	qaLdMetric(t, &metrics, "100k", "device_reads", device.reads-reads)
	qaLdMetric(t, &metrics, "100k", "device_writes", device.writes-writes)
	qaLdMetric(t, &metrics, "100k", "device_flushes", device.flushes-flushes)
	qaLdMetric(t, &metrics, "100k", "dir_bytes", dirInode.Size)
	qaLdMetric(t, &metrics, "100k", "root_depth", levels)
	qaLdMetric(t, &metrics, "100k", "root_count", rootCount)
	qaLdMetric(t, &metrics, "100k", "index_blocks", len(qaLdWalkIndex(t, fs, dirInode)))
	qaLdMetric(t, &metrics, "100k", "blocks_used", infoBefore.FreeBlocks-infoAfter.FreeBlocks)
	qaLdMetric(t, &metrics, "100k", "total_alloc_bytes", memAfter.TotalAlloc-memBefore.TotalAlloc)
	qaLdMetric(t, &metrics, "100k", "heap_alloc_bytes", memAfter.HeapAlloc)
	qaLdMetric(t, &metrics, "100k", "readdir_elapsed_ns", readElapsed.Nanoseconds())
	qaLdMetric(t, &metrics, "100k", "prefetch_elapsed_ns", prefetchElapsed.Nanoseconds())
	qaLdMetric(t, &metrics, "100k", "prefetch_device_reads", prefetchReads)
	qaLdMetric(t, &metrics, "100k", "env", "host-in-memory")
	qaLdWriteMetrics(t, metrics)
	reread := mount(t, device)
	rdir := lookupInode(t, reread, root(t, reread), "qa-bench100k")
	rg := qaLdReadNames(t, reread, rdir)
	if len(rg) != total {
		t.Fatalf("remount 100k names %d, want %d", len(rg), total)
	}
	for i := 0; i < total; i += 2500 {
		name := qaLdWorkloadName("n", i)
		if _, _, err := reread.Lookup(rdir, []byte(name)); err != nil {
			t.Fatalf("remount 100k lookup %s: %v", name, err)
		}
	}
}
