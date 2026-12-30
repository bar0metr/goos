// Command ext4dirbench is a standalone host workload harness for large ext4
// directories. It uses the production userspace/ext4 package through its
// exported API and a real image file reached through a counting Device.
//
// Each round makes a fresh copy of -image, mounts it read-write, runs the
// selected operations in order, validates expected names, counts, order and
// lookups, unmounts cleanly and removes the copy unless -keep-work is set.
// It never modifies -image itself.
//
// The command is deliberately self-contained (standard library plus
// goos/userspace/ext4) so the same main.go can be copied into a clean
// worktree at the baseline revision and built there.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"goos/userspace/ext4"
)

const (
	schema          = "ext4dirbench/v1"
	toolName        = "ext4dirbench"
	defaultOps      = "create,lookup,enumerate,rename,rename-cross,delete"
	sourceDirName   = "src"
	crossDirName    = "dst"
	copyBufferSize  = 1 << 20
	clockBaseUnix   = int64(1767225600) // 2026-01-01T00:00:00Z, deterministic host clock
	maxFileOffset   = uint64(1<<63 - 1)
	maxNamesAllowed = 10_000_000
)

var validOps = map[string]bool{
	"create":          true,
	"lookup":          true,
	"enumerate":       true,
	"readdir":         true,
	"prefetch":        true,
	"rename":          true,
	"rename-cross":    true,
	"delete":          true,
	"delete-reinsert": true,
	"remount":         true,
}

// Config is both the parsed command line and the configuration recorded in
// the JSON report.
type Config struct {
	Image          string   `json:"image"`
	OutDir         string   `json:"out_dir"`
	WorkDir        string   `json:"work_dir,omitempty"`
	Names          int      `json:"names"`
	NameLen        int      `json:"name_len"`
	Rounds         int      `json:"rounds"`
	Ops            []string `json:"ops"`
	CacheMode      string   `json:"cache_mode"`
	Sync           bool     `json:"sync_mutating_phases"`
	Verify         bool     `json:"verify_state"`
	KeepWork       bool     `json:"keep_work"`
	PeakSample     bool     `json:"peak_sample"`
	PeakIntervalNS int64    `json:"peak_interval_ns"`
	Force          bool     `json:"force"`
}

func parseConfig(args []string) (Config, error) {
	var cfg Config
	var opsFlag, cacheFlag string
	var peakInterval time.Duration
	flags := flag.NewFlagSet(toolName, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.StringVar(&cfg.Image, "image", "", "path to a fresh writable ext4 image (read-only input; copied every round)")
	flags.StringVar(&cfg.OutDir, "out", "", "fresh output directory for ext4dirbench.json, .tsv and .txt")
	flags.StringVar(&cfg.WorkDir, "work-dir", "", "directory for per-round image copies (default: a new temp directory)")
	flags.IntVar(&cfg.Names, "names", 10000, "number of names (10k/100k workloads; must fit the image's inodes)")
	flags.IntVar(&cfg.NameLen, "name-len", 6, "length of every generated name; default 6 matches fsbench f00000..f99999")
	flags.IntVar(&cfg.Rounds, "rounds", 1, "fresh-image rounds (use 5 for the recorded methodology)")
	flags.StringVar(&opsFlag, "ops", defaultOps, "comma-separated operations: create,lookup,enumerate,readdir,prefetch,rename,rename-cross,delete,delete-reinsert,remount")
	flags.StringVar(&cacheFlag, "cache", "as-listed", "read cache mode: as-listed, cold (remount before read ops), warm (unmeasured warm-up pass)")
	flags.BoolVar(&cfg.Sync, "sync", true, "call FS.Sync at the end of each mutating phase, included in its elapsed time")
	flags.BoolVar(&cfg.Verify, "verify", true, "run post-phase full state validation (exact set, order, lookup identities)")
	flags.BoolVar(&cfg.KeepWork, "keep-work", false, "keep per-round work image copies")
	flags.BoolVar(&cfg.PeakSample, "peak-sample", true, "sample Go heap during a round for a peak estimate")
	flags.DurationVar(&peakInterval, "peak-interval", 20*time.Millisecond, "interval for Go heap peak sampling")
	flags.BoolVar(&cfg.Force, "force", false, "overwrite existing output files")
	flags.Usage = func() {
		fmt.Fprintf(flags.Output(), "usage: %s -image PATH -out DIR [flags]\n", toolName)
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return cfg, err
	}
	if flags.NArg() != 0 {
		return cfg, fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	if strings.TrimSpace(cfg.Image) == "" {
		return cfg, errors.New("-image is required")
	}
	if strings.TrimSpace(cfg.OutDir) == "" {
		return cfg, errors.New("-out is required")
	}
	if cfg.Names < 1 || cfg.Names > maxNamesAllowed {
		return cfg, fmt.Errorf("-names must be in 1..%d", maxNamesAllowed)
	}
	if cfg.NameLen < 2 || cfg.NameLen > ext4.MaxNameLength {
		return cfg, fmt.Errorf("-name-len must be in 2..%d", ext4.MaxNameLength)
	}
	digits := 1
	if cfg.Names > 1 {
		digits = len(strconv.Itoa(cfg.Names - 1))
	}
	if digits > cfg.NameLen-1 {
		return cfg, fmt.Errorf("-name-len %d is too short for %d names: need a prefix byte plus %d digits", cfg.NameLen, cfg.Names, digits)
	}
	if cfg.Rounds < 1 || cfg.Rounds > 1000 {
		return cfg, errors.New("-rounds must be in 1..1000")
	}
	cfg.CacheMode = strings.ToLower(strings.TrimSpace(cacheFlag))
	switch cfg.CacheMode {
	case "as-listed", "cold", "warm":
	default:
		return cfg, fmt.Errorf("-cache must be as-listed, cold or warm (got %q)", cacheFlag)
	}
	for _, raw := range strings.Split(opsFlag, ",") {
		op := strings.ToLower(strings.TrimSpace(raw))
		if op == "" {
			continue
		}
		if !validOps[op] {
			return cfg, fmt.Errorf("unknown operation %q", op)
		}
		cfg.Ops = append(cfg.Ops, op)
	}
	if len(cfg.Ops) == 0 {
		return cfg, errors.New("-ops selects no operations")
	}
	if cfg.PeakSample && peakInterval <= 0 {
		return cfg, errors.New("-peak-interval must be positive when -peak-sample is set")
	}
	cfg.PeakIntervalNS = peakInterval.Nanoseconds()
	return cfg, nil
}

// namesFor builds exact-length names: a prefix byte followed by a zero-padded
// decimal index. With nameLen 6 it produces the historical fsbench spelling
// f00000..f99999 for both 10k and 100k names.
func namesFor(prefix byte, count, nameLen int) ([]string, error) {
	if nameLen < 2 || nameLen > ext4.MaxNameLength {
		return nil, fmt.Errorf("name length %d out of range", nameLen)
	}
	digits := 1
	if count > 1 {
		digits = len(strconv.Itoa(count - 1))
	}
	width := nameLen - 1
	if digits > width {
		return nil, fmt.Errorf("name length %d is too short for %d names: need prefix + %d digits", nameLen, count, digits)
	}
	names := make([]string, count)
	for i := range names {
		names[i] = fmt.Sprintf("%c%0*d", prefix, width, i)
		if len(names[i]) != nameLen {
			return nil, fmt.Errorf("generated name %q has length %d, want %d", names[i], len(names[i]), nameLen)
		}
	}
	return names, nil
}

// --- real file-backed Device -------------------------------------------------

type DeviceCounters struct {
	Reads       uint64 `json:"reads"`
	Writes      uint64 `json:"writes"`
	Flushes     uint64 `json:"flushes"`
	ReadBytes   uint64 `json:"read_bytes"`
	WriteBytes  uint64 `json:"write_bytes"`
	ReadErrors  uint64 `json:"read_errors"`
	WriteErrors uint64 `json:"write_errors"`
	FlushErrors uint64 `json:"flush_errors"`
}

func (c DeviceCounters) sub(before DeviceCounters) DeviceCounters {
	return DeviceCounters{
		Reads:       c.Reads - before.Reads,
		Writes:      c.Writes - before.Writes,
		Flushes:     c.Flushes - before.Flushes,
		ReadBytes:   c.ReadBytes - before.ReadBytes,
		WriteBytes:  c.WriteBytes - before.WriteBytes,
		ReadErrors:  c.ReadErrors - before.ReadErrors,
		WriteErrors: c.WriteErrors - before.WriteErrors,
		FlushErrors: c.FlushErrors - before.FlushErrors,
	}
}

type fileDevice struct {
	file     *os.File
	capacity uint64
	counters DeviceCounters
}

func openFileDevice(path string) (*fileDevice, error) {
	file, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		file.Close()
		return nil, fmt.Errorf("%s is not a nonempty regular file", path)
	}
	return &fileDevice{file: file, capacity: uint64(info.Size())}, nil
}

func (d *fileDevice) Counters() DeviceCounters { return d.counters }

func (d *fileDevice) Close() error {
	if d == nil || d.file == nil {
		return nil
	}
	return d.file.Close()
}

// ReadAt, WriteAt and Flush are the production ext4.Device contract. Every
// logical ext4 device call is counted; these are block-size logical requests,
// not raw sector or host file-system operations.
func (d *fileDevice) ReadAt(offset uint64, target []byte) bool {
	d.counters.Reads++
	if offset > maxFileOffset || uint64(len(target)) > maxFileOffset-offset {
		d.counters.ReadErrors++
		return false
	}
	n, err := d.file.ReadAt(target, int64(offset))
	if n > 0 {
		d.counters.ReadBytes += uint64(n)
	}
	if err != nil || n != len(target) {
		d.counters.ReadErrors++
		return false
	}
	return true
}

func (d *fileDevice) WriteAt(offset uint64, data []byte) bool {
	d.counters.Writes++
	if offset > maxFileOffset || uint64(len(data)) > maxFileOffset-offset ||
		offset+uint64(len(data)) > d.capacity {
		d.counters.WriteErrors++
		return false
	}
	n, err := d.file.WriteAt(data, int64(offset))
	if n > 0 {
		d.counters.WriteBytes += uint64(n)
	}
	if err != nil || n != len(data) {
		d.counters.WriteErrors++
		return false
	}
	return true
}

func (d *fileDevice) Flush() bool {
	d.counters.Flushes++
	if err := d.file.Sync(); err != nil {
		d.counters.FlushErrors++
		return false
	}
	return true
}

func (d *fileDevice) Capacity() uint64 { return d.capacity }

func hashFile(path string) (uint64, string, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer file.Close()
	hash := sha256.New()
	buffer := make([]byte, copyBufferSize)
	n, err := io.CopyBuffer(hash, file, buffer)
	if err != nil {
		return 0, "", err
	}
	return uint64(n), hex.EncodeToString(hash.Sum(nil)), nil
}

func copyImage(src, dst string) (uint64, string, int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, "", 0, err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return 0, "", 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, "", 0, fmt.Errorf("%s is not a regular file", src)
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, "", 0, err
	}
	ok := false
	defer func() {
		if !ok {
			out.Close()
			os.Remove(dst)
		}
	}()
	hash := sha256.New()
	buffer := make([]byte, copyBufferSize)
	started := time.Now()
	n, copyErr := io.CopyBuffer(io.MultiWriter(out, hash), in, buffer)
	elapsed := time.Since(started).Nanoseconds()
	if copyErr != nil {
		return 0, "", elapsed, copyErr
	}
	if err := out.Sync(); err != nil {
		return 0, "", elapsed, err
	}
	if err := out.Close(); err != nil {
		return 0, "", elapsed, err
	}
	ok = true
	return uint64(n), hex.EncodeToString(hash.Sum(nil)), elapsed, nil
}

// --- memory and peak sampling ------------------------------------------------

type MemSnapshot struct {
	HeapAlloc   uint64 `json:"heap_alloc_bytes"`
	HeapInuse   uint64 `json:"heap_inuse_bytes"`
	HeapObjects uint64 `json:"heap_objects"`
	TotalAlloc  uint64 `json:"total_alloc_bytes"`
	Sys         uint64 `json:"sys_bytes"`
	Mallocs     uint64 `json:"mallocs"`
	Frees       uint64 `json:"frees"`
	NumGC       uint32 `json:"num_gc"`
}

func readMem() MemSnapshot {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return MemSnapshot{
		HeapAlloc:   stats.HeapAlloc,
		HeapInuse:   stats.HeapInuse,
		HeapObjects: stats.HeapObjects,
		TotalAlloc:  stats.TotalAlloc,
		Sys:         stats.Sys,
		Mallocs:     stats.Mallocs,
		Frees:       stats.Frees,
		NumGC:       stats.NumGC,
	}
}

type peakSampler struct {
	interval  time.Duration
	stop      chan struct{}
	done      chan struct{}
	mu        sync.Mutex
	peakAlloc uint64
	peakInuse uint64
}

func startPeakSampler(interval time.Duration) *peakSampler {
	s := &peakSampler{interval: interval, stop: make(chan struct{}), done: make(chan struct{})}
	s.sample()
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-ticker.C:
				s.sample()
			}
		}
	}()
	return s
}

func (s *peakSampler) sample() {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	s.mu.Lock()
	if stats.HeapAlloc > s.peakAlloc {
		s.peakAlloc = stats.HeapAlloc
	}
	if stats.HeapInuse > s.peakInuse {
		s.peakInuse = stats.HeapInuse
	}
	s.mu.Unlock()
}

func (s *peakSampler) Stop() (uint64, uint64) {
	close(s.stop)
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peakAlloc, s.peakInuse
}

// maxRSSBytes reports the process's peak resident set size. The rusage unit
// differs by platform: bytes on Darwin, KiB on Linux.
func maxRSSBytes() (uint64, bool) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0, false
	}
	raw := uint64(usage.Maxrss)
	switch runtime.GOOS {
	case "darwin":
		return raw, true
	case "linux":
		return raw * 1024, true
	default:
		return raw, false
	}
}

// --- report types ------------------------------------------------------------

type ImageInfo struct {
	Path      string `json:"path"`
	SizeBytes uint64 `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	WorkDir   string `json:"work_dir,omitempty"`
	KeptWork  bool   `json:"kept_work"`
}

type Environment struct {
	GoVersion string `json:"go_version"`
	GOOS      string `json:"goos"`
	GOARCH    string `json:"goarch"`
	NumCPU    int    `json:"num_cpu"`
	Hostname  string `json:"hostname,omitempty"`
}

type CounterSnapshot struct {
	CacheReads      uint64 `json:"cache_reads"`
	CacheHits       uint64 `json:"cache_hits"`
	PrefetchReads   uint64 `json:"prefetch_reads"`
	PrefetchFetches uint64 `json:"prefetch_fetches"`
	Commits         uint64 `json:"commits"`
	PendingBlocks   int    `json:"pending_blocks"`
}

type CounterDelta struct {
	CacheReads      uint64 `json:"cache_reads"`
	CacheHits       uint64 `json:"cache_hits"`
	PrefetchReads   uint64 `json:"prefetch_reads"`
	PrefetchFetches uint64 `json:"prefetch_fetches"`
	Commits         uint64 `json:"commits"`
}

func snapshotStatus(fs *ext4.FS) CounterSnapshot {
	if fs == nil {
		return CounterSnapshot{}
	}
	status := fs.Status()
	return CounterSnapshot{
		CacheReads:      status.CacheReads,
		CacheHits:       status.CacheHits,
		PrefetchReads:   status.PrefetchReads,
		PrefetchFetches: status.PrefetchFetches,
		Commits:         status.Commits,
		PendingBlocks:   status.PendingBlocks,
	}
}

func statusDelta(after, before CounterSnapshot) CounterDelta {
	return CounterDelta{
		CacheReads:      after.CacheReads - before.CacheReads,
		CacheHits:       after.CacheHits - before.CacheHits,
		PrefetchReads:   after.PrefetchReads - before.PrefetchReads,
		PrefetchFetches: after.PrefetchFetches - before.PrefetchFetches,
		Commits:         after.Commits - before.Commits,
	}
}

type Validation struct {
	ExpectedCount int    `json:"expected_count"`
	ObservedCount int    `json:"observed_count"`
	OrderSHA256   string `json:"order_sha256,omitempty"`
	Lookups       int    `json:"lookups"`
	Detail        string `json:"detail,omitempty"`
}

type Step struct {
	Round        int             `json:"round"`
	Phase        string          `json:"phase"`
	Role         string          `json:"role"`
	Ops          int             `json:"ops"`
	ElapsedNS    int64           `json:"elapsed_ns"`
	NSPerOp      float64         `json:"ns_per_op"`
	OK           bool            `json:"ok"`
	Synced       bool            `json:"synced"`
	Error        string          `json:"error,omitempty"`
	DeviceBefore DeviceCounters  `json:"device_before"`
	DeviceAfter  DeviceCounters  `json:"device_after"`
	DeviceDelta  DeviceCounters  `json:"device_delta"`
	StatusBefore CounterSnapshot `json:"status_before"`
	StatusAfter  CounterSnapshot `json:"status_after"`
	StatusDelta  CounterDelta    `json:"status_delta"`
	HeapBefore   MemSnapshot     `json:"heap_before"`
	HeapAfter    MemSnapshot     `json:"heap_after"`
	Validation   *Validation     `json:"validation,omitempty"`
}

type Round struct {
	Index           int             `json:"index"`
	OK              bool            `json:"ok"`
	Error           string          `json:"error,omitempty"`
	ImagePath       string          `json:"work_image,omitempty"`
	ImageSizeBytes  uint64          `json:"work_image_bytes,omitempty"`
	ImageSHA256     string          `json:"work_image_sha256,omitempty"`
	CopyNS          int64           `json:"image_copy_ns"`
	MountNS         int64           `json:"mount_ns"`
	UnmountNS       int64           `json:"cleanup_unmount_ns"`
	ElapsedNS       int64           `json:"elapsed_ns"`
	Unmounted       bool            `json:"unmounted"`
	StatusAtMount   CounterSnapshot `json:"status_at_mount"`
	StatusFinal     CounterSnapshot `json:"status_final"`
	DeviceTotal     DeviceCounters  `json:"device_total"`
	HeapBefore      MemSnapshot     `json:"heap_before"`
	HeapAfter       MemSnapshot     `json:"heap_after"`
	PeakSampled     bool            `json:"peak_sampled"`
	PeakHeapAlloc   uint64          `json:"peak_heap_alloc_bytes,omitempty"`
	PeakHeapInuse   uint64          `json:"peak_heap_inuse_bytes,omitempty"`
	MaxRSSBytes     uint64          `json:"max_rss_bytes,omitempty"`
	MaxRSSAvailable bool            `json:"max_rss_available"`
	Steps           []Step          `json:"steps"`
}

type Report struct {
	Schema      string      `json:"schema"`
	Tool        string      `json:"tool"`
	Args        []string    `json:"args"`
	StartedAt   string      `json:"started_at"`
	FinishedAt  string      `json:"finished_at,omitempty"`
	DurationNS  int64       `json:"duration_ns"`
	OK          bool        `json:"ok"`
	Error       string      `json:"error,omitempty"`
	Config      Config      `json:"config"`
	Environment Environment `json:"environment"`
	Image       ImageInfo   `json:"image"`
	Rounds      []Round     `json:"rounds"`
}

// --- runner ------------------------------------------------------------------

type snapEntry struct {
	Name  string `json:"name"`
	Inode uint32 `json:"inode"`
	Type  uint8  `json:"type"`
}

type stepStart struct {
	phase   string
	role    string
	started time.Time
	device  DeviceCounters
	status  CounterSnapshot
	heap    MemSnapshot
}

type phaseOutcome struct {
	ops      int
	synced   bool
	err      error
	validate func() (*Validation, error)
}

type runner struct {
	cfg       Config
	fs        *ext4.FS
	dev       *fileDevice
	steps     []Step
	round     int
	clockSeq  int64
	current   string
	dirNums   map[string]uint32
	dirsReady bool
	haveNames bool
	prefix    byte
	names     []string
	known     map[string]uint32
	order     []snapEntry
	haveOrder bool
}

func newRunner(cfg Config, dev *fileDevice) *runner {
	return &runner{
		cfg:     cfg,
		dev:     dev,
		current: sourceDirName,
		dirNums: make(map[string]uint32),
		known:   make(map[string]uint32),
	}
}

func (r *runner) clock() ext4.Timestamp {
	r.clockSeq++
	n := r.clockSeq
	return ext4.Timestamp{Seconds: clockBaseUnix + n/1000, Nanos: uint32((n % 1000) * 1_000_000)}
}

func (r *runner) startStep(phase, role string) stepStart {
	return stepStart{
		phase:   phase,
		role:    role,
		started: time.Now(),
		device:  r.dev.Counters(),
		status:  snapshotStatus(r.fs),
		heap:    readMem(),
	}
}

func (r *runner) captureStep(start stepStart, ops int, synced bool, opErr error) Step {
	elapsed := time.Since(start.started).Nanoseconds()
	step := Step{
		Round:        r.round,
		Phase:        start.phase,
		Role:         start.role,
		Ops:          ops,
		ElapsedNS:    elapsed,
		OK:           opErr == nil,
		Synced:       synced,
		DeviceBefore: start.device,
		DeviceAfter:  r.dev.Counters(),
		StatusBefore: start.status,
		StatusAfter:  snapshotStatus(r.fs),
		HeapBefore:   start.heap,
		HeapAfter:    readMem(),
	}
	if ops > 0 {
		step.NSPerOp = float64(elapsed) / float64(ops)
	}
	step.DeviceDelta = step.DeviceAfter.sub(step.DeviceBefore)
	step.StatusDelta = statusDelta(step.StatusAfter, step.StatusBefore)
	if opErr != nil {
		step.Error = opErr.Error()
	}
	return step
}

func (r *runner) measure(phase, role string, fn func() phaseOutcome) error {
	start := r.startStep(phase, role)
	out := fn()
	step := r.captureStep(start, out.ops, out.synced, out.err)
	if step.OK && out.validate != nil {
		validation, err := out.validate()
		step.Validation = validation
		if err != nil {
			step.OK = false
			step.Error = err.Error()
		}
	}
	r.steps = append(r.steps, step)
	if !step.OK {
		if out.err != nil {
			return fmt.Errorf("%s: %w", phase, out.err)
		}
		return fmt.Errorf("%s: %s", phase, step.Error)
	}
	return nil
}

// --- state, listing and validation helpers -----------------------------------

func listDirectory(fs *ext4.FS, dir *ext4.Inode) ([]snapEntry, error) {
	entries := make([]snapEntry, 0)
	_, err := fs.ReadDir(dir, 0, func(entry *ext4.DirEntry) bool {
		entries = append(entries, snapEntry{Name: string(entry.Name()), Inode: entry.Inode, Type: entry.Type})
		return true
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

func checkEntrySet(got []snapEntry, expected []string) error {
	if len(got) != len(expected) {
		return fmt.Errorf("entries=%d, want %d", len(got), len(expected))
	}
	want := make(map[string]struct{}, len(expected))
	for _, name := range expected {
		want[name] = struct{}{}
	}
	seen := make(map[string]struct{}, len(got))
	for _, entry := range got {
		if _, ok := want[entry.Name]; !ok {
			return fmt.Errorf("unexpected name %q", entry.Name)
		}
		if _, duplicate := seen[entry.Name]; duplicate {
			return fmt.Errorf("duplicate name %q", entry.Name)
		}
		seen[entry.Name] = struct{}{}
	}
	for name := range want {
		if _, ok := seen[name]; !ok {
			return fmt.Errorf("missing name %q", name)
		}
	}
	return nil
}

func sameEntryOrder(a, b []snapEntry) error {
	if len(a) != len(b) {
		return fmt.Errorf("order length %d, want %d", len(b), len(a))
	}
	for i := range a {
		if a[i] != b[i] {
			return fmt.Errorf("order differs at entry %d: got %q inode=%d type=%d, want %q inode=%d type=%d",
				i, b[i].Name, b[i].Inode, b[i].Type, a[i].Name, a[i].Inode, a[i].Type)
		}
	}
	return nil
}

func orderDigest(entries []snapEntry) string {
	hash := sha256.New()
	for _, entry := range entries {
		fmt.Fprintf(hash, "%s\t%d\t%d\n", entry.Name, entry.Inode, entry.Type)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func (r *runner) currentDirInode() (*ext4.Inode, error) {
	return r.dirInode(r.current)
}

func (r *runner) dirInode(which string) (*ext4.Inode, error) {
	number, ok := r.dirNums[which]
	if !ok {
		return nil, fmt.Errorf("directory /%s is not initialized", which)
	}
	inode, err := r.fs.Inode(number)
	if err != nil {
		return nil, fmt.Errorf("inode of /%s: %w", which, err)
	}
	if !inode.IsDir() {
		return nil, fmt.Errorf("/%s (inode %d) is not a directory", which, number)
	}
	return inode, nil
}

func (r *runner) ensureDirs() error {
	if r.dirsReady {
		return nil
	}
	root, err := r.fs.Root()
	if err != nil {
		return err
	}
	for _, name := range []string{sourceDirName, crossDirName} {
		if _, _, lookupErr := r.fs.Lookup(root, []byte(name)); lookupErr == nil {
			return fmt.Errorf("image already contains /%s; use a fresh empty image", name)
		} else if ext4.KindOf(lookupErr) != ext4.KindNotFound {
			return fmt.Errorf("lookup /%s: %w", name, lookupErr)
		}
		inode, err := r.fs.Mkdir(root, []byte(name), 0o755, 0, 0)
		if err != nil {
			return fmt.Errorf("mkdir /%s: %w", name, err)
		}
		r.dirNums[name] = inode.Number
	}
	r.dirsReady = true
	r.current = sourceDirName
	return nil
}

func (r *runner) reloadDirs() error {
	if len(r.dirNums) == 0 {
		r.dirsReady = false
		return nil
	}
	root, err := r.fs.Root()
	if err != nil {
		return err
	}
	for _, name := range []string{sourceDirName, crossDirName} {
		number, ok := r.dirNums[name]
		if !ok {
			continue
		}
		inode, typ, err := r.fs.Lookup(root, []byte(name))
		if err != nil {
			return fmt.Errorf("remount: lookup /%s: %w", name, err)
		}
		if typ != ext4.FileTypeDir || inode != number {
			return fmt.Errorf("remount: /%s identity changed (inode %d -> %d, type %d)", name, number, inode, typ)
		}
		if _, err := r.fs.Inode(number); err != nil {
			return fmt.Errorf("remount: inode of /%s: %w", name, err)
		}
	}
	r.dirsReady = len(r.dirNums) == 2
	return nil
}

func (r *runner) checkEntryIdentities(entries []snapEntry) error {
	if r.known == nil {
		r.known = make(map[string]uint32, len(entries))
	}
	seen := make(map[uint32]string, len(entries))
	for _, entry := range entries {
		if entry.Inode == 0 {
			return fmt.Errorf("entry %q has inode 0", entry.Name)
		}
		if entry.Type != ext4.FileTypeRegular {
			return fmt.Errorf("entry %q type %d, want regular", entry.Name, entry.Type)
		}
		if previous, duplicate := seen[entry.Inode]; duplicate {
			return fmt.Errorf("entries %q and %q share inode %d", previous, entry.Name, entry.Inode)
		}
		seen[entry.Inode] = entry.Name
		if known, ok := r.known[entry.Name]; ok && known != entry.Inode {
			return fmt.Errorf("entry %q inode %d, known %d", entry.Name, entry.Inode, known)
		}
		r.known[entry.Name] = entry.Inode
	}
	return nil
}

func (r *runner) validateCurrent(detail string) (*Validation, error) {
	if !r.dirsReady {
		return nil, fmt.Errorf("%s: directories are not initialized", detail)
	}
	dir, err := r.currentDirInode()
	if err != nil {
		return nil, err
	}
	got, err := listDirectory(r.fs, dir)
	if err != nil {
		return nil, fmt.Errorf("%s: validation readdir: %w", detail, err)
	}
	expected := r.names
	if !r.haveNames {
		expected = nil
	}
	if err := checkEntrySet(got, expected); err != nil {
		return nil, fmt.Errorf("%s: %w", detail, err)
	}
	if err := r.checkEntryIdentities(got); err != nil {
		return nil, fmt.Errorf("%s: %w", detail, err)
	}
	byName := make(map[string]snapEntry, len(got))
	for _, entry := range got {
		byName[entry.Name] = entry
	}
	lookups := 0
	seenInode := make(map[uint32]string, len(expected))
	for _, name := range expected {
		number, typ, err := r.fs.Lookup(dir, []byte(name))
		if err != nil {
			return nil, fmt.Errorf("%s: lookup %q: %w", detail, name, err)
		}
		if typ != ext4.FileTypeRegular {
			return nil, fmt.Errorf("%s: lookup %q type %d, want regular", detail, name, typ)
		}
		entry, ok := byName[name]
		if !ok || entry.Inode != number {
			return nil, fmt.Errorf("%s: lookup %q inode %d disagrees with listing", detail, name, number)
		}
		if previous, duplicate := seenInode[number]; duplicate {
			return nil, fmt.Errorf("%s: lookup %q shares inode %d with %q", detail, name, number, previous)
		}
		seenInode[number] = name
		if known, ok := r.known[name]; ok && known != number {
			return nil, fmt.Errorf("%s: lookup %q inode %d, known %d", detail, name, number, known)
		}
		r.known[name] = number
		lookups++
	}
	if r.haveOrder {
		if err := sameEntryOrder(r.order, got); err != nil {
			return nil, fmt.Errorf("%s: %w", detail, err)
		}
	} else {
		r.order = got
		r.haveOrder = true
	}
	return &Validation{
		ExpectedCount: len(expected),
		ObservedCount: len(got),
		OrderSHA256:   orderDigest(got),
		Lookups:       lookups,
		Detail:        detail + ": exact set, order and lookup identities verified",
	}, nil
}

func (r *runner) validateAbsentNames(which string, names []string) error {
	dir, err := r.dirInode(which)
	if err != nil {
		return err
	}
	for i, name := range names {
		if _, _, err := r.fs.Lookup(dir, []byte(name)); err == nil {
			return fmt.Errorf("name %q (index %d) is still present in /%s", name, i, which)
		} else if ext4.KindOf(err) != ext4.KindNotFound {
			return fmt.Errorf("lookup %q in /%s: %w", name, which, err)
		}
	}
	return nil
}

// --- operations ---------------------------------------------------------------

func (r *runner) runOp(op string) error {
	switch op {
	case "create":
		return r.createNames("create", false)
	case "lookup":
		return r.runRead("lookup")
	case "enumerate":
		if err := r.runRead("readdir"); err != nil {
			return err
		}
		return r.runRead("prefetch")
	case "readdir":
		return r.runRead("readdir")
	case "prefetch":
		return r.runRead("prefetch")
	case "rename":
		return r.renameNames(false)
	case "rename-cross":
		return r.renameNames(true)
	case "delete":
		return r.deleteNames("delete")
	case "delete-reinsert":
		if err := r.deleteNames("delete-reinsert-delete"); err != nil {
			return err
		}
		return r.createNames("delete-reinsert-create", true)
	case "remount":
		return r.doRemount("measured", r.cfg.Verify)
	default:
		return fmt.Errorf("unknown operation %q", op)
	}
}

func (r *runner) runRead(op string) error {
	switch r.cfg.CacheMode {
	case "cold":
		if err := r.doRemount("setup", false); err != nil {
			return err
		}
	case "warm":
		if err := r.runReadOnce(op, "warmup"); err != nil {
			return err
		}
	}
	return r.runReadOnce(op, "measured")
}

func (r *runner) runReadOnce(op, role string) error {
	switch op {
	case "lookup":
		return r.measure("lookup", role, func() phaseOutcome {
			if !r.haveNames || len(r.names) == 0 {
				return phaseOutcome{err: errors.New("lookup: no names in expected state (run create first)")}
			}
			dir, err := r.currentDirInode()
			if err != nil {
				return phaseOutcome{err: err}
			}
			names := r.names
			inodes := make([]uint32, len(names))
			ops := 0
			for i, name := range names {
				number, typ, err := r.fs.Lookup(dir, []byte(name))
				if err != nil {
					return phaseOutcome{ops: ops, err: fmt.Errorf("lookup %q (index %d): %w", name, i, err)}
				}
				if typ != ext4.FileTypeRegular {
					return phaseOutcome{ops: ops, err: fmt.Errorf("lookup %q returned type %d, want regular", name, typ)}
				}
				inodes[i] = number
				ops++
			}
			return phaseOutcome{ops: ops, validate: func() (*Validation, error) {
				if r.known == nil {
					r.known = make(map[string]uint32, len(names))
				}
				seen := make(map[uint32]string, len(inodes))
				for i, number := range inodes {
					if number == 0 {
						return nil, fmt.Errorf("lookup %q returned inode 0", names[i])
					}
					if previous, duplicate := seen[number]; duplicate {
						return nil, fmt.Errorf("lookup names %q and %q share inode %d", previous, names[i], number)
					}
					seen[number] = names[i]
					if known, ok := r.known[names[i]]; ok && known != number {
						return nil, fmt.Errorf("lookup %q inode %d, known %d", names[i], number, known)
					}
					r.known[names[i]] = number
				}
				return &Validation{
					ExpectedCount: len(names),
					ObservedCount: ops,
					Lookups:       ops,
					Detail:        "lookup: all names resolved to distinct regular inodes",
				}, nil
			}}
		})

	case "readdir":
		return r.measure("readdir", role, func() phaseOutcome {
			if !r.dirsReady {
				return phaseOutcome{err: errors.New("readdir: directories are not initialized (run create first)")}
			}
			dir, err := r.currentDirInode()
			if err != nil {
				return phaseOutcome{err: err}
			}
			got := make([]snapEntry, 0)
			if _, err := r.fs.ReadDir(dir, 0, func(entry *ext4.DirEntry) bool {
				got = append(got, snapEntry{Name: string(entry.Name()), Inode: entry.Inode, Type: entry.Type})
				return true
			}); err != nil {
				return phaseOutcome{ops: len(got), err: fmt.Errorf("readdir: %w", err)}
			}
			ops := len(got)
			return phaseOutcome{ops: ops, validate: func() (*Validation, error) {
				expected := r.names
				if !r.haveNames {
					expected = nil
				}
				if err := checkEntrySet(got, expected); err != nil {
					return nil, fmt.Errorf("readdir: %w", err)
				}
				if err := r.checkEntryIdentities(got); err != nil {
					return nil, fmt.Errorf("readdir: %w", err)
				}
				if r.haveOrder {
					if err := sameEntryOrder(r.order, got); err != nil {
						return nil, fmt.Errorf("readdir: %w", err)
					}
				} else {
					r.order = got
					r.haveOrder = true
				}
				return &Validation{
					ExpectedCount: len(expected),
					ObservedCount: len(got),
					OrderSHA256:   orderDigest(got),
					Detail:        "readdir: exact set and count; order matches saved directory order",
				}, nil
			}}
		})

	case "prefetch":
		return r.measure("prefetch", role, func() phaseOutcome {
			if !r.dirsReady {
				return phaseOutcome{err: errors.New("prefetch: directories are not initialized (run create first)")}
			}
			dir, err := r.currentDirInode()
			if err != nil {
				return phaseOutcome{err: err}
			}
			var entries [ext4.MaxReaddirPrefetchEntries]ext4.DirEntry
			var inodes [ext4.MaxReaddirPrefetchEntries]ext4.Inode
			got := make([]snapEntry, 0, len(r.names))
			cursor := uint64(0)
			batches := 0
			for {
				count, next, end, err := r.fs.PrefetchDir(r.fs.List(), dir, cursor, &entries, &inodes)
				if err != nil {
					return phaseOutcome{ops: len(got), err: fmt.Errorf("prefetch: %w", err)}
				}
				if count < 0 || count > len(entries) {
					return phaseOutcome{ops: len(got), err: fmt.Errorf("prefetch: bad batch count %d", count)}
				}
				for i := 0; i < count; i++ {
					entry := &entries[i]
					name := string(entry.Name())
					got = append(got, snapEntry{Name: name, Inode: entry.Inode, Type: entry.Type})
					if inodes[i].Number != entry.Inode {
						return phaseOutcome{ops: len(got), err: fmt.Errorf("prefetch: entry %q decoded inode %d", name, inodes[i].Number)}
					}
					if !inodes[i].IsRegular() || inodes[i].Size != 0 {
						return phaseOutcome{ops: len(got), err: fmt.Errorf("prefetch: entry %q has unexpected inode type/size", name)}
					}
				}
				batches++
				if end {
					break
				}
				if next <= cursor {
					return phaseOutcome{ops: len(got), err: fmt.Errorf("prefetch: cursor did not advance from %d", cursor)}
				}
				cursor = next
				if batches > r.cfg.Names+16 {
					return phaseOutcome{ops: len(got), err: fmt.Errorf("prefetch: too many batches")}
				}
			}
			ops := len(got)
			return phaseOutcome{ops: ops, validate: func() (*Validation, error) {
				expected := r.names
				if !r.haveNames {
					expected = nil
				}
				if err := checkEntrySet(got, expected); err != nil {
					return nil, fmt.Errorf("prefetch: %w", err)
				}
				if err := r.checkEntryIdentities(got); err != nil {
					return nil, fmt.Errorf("prefetch: %w", err)
				}
				if r.haveOrder {
					if err := sameEntryOrder(r.order, got); err != nil {
						return nil, fmt.Errorf("prefetch: %w", err)
					}
				} else {
					r.order = got
					r.haveOrder = true
				}
				return &Validation{
					ExpectedCount: len(expected),
					ObservedCount: len(got),
					OrderSHA256:   orderDigest(got),
					Detail:        "prefetch: exact set/count/order; decoded inodes verified",
				}, nil
			}}
		})
	default:
		return fmt.Errorf("unknown read operation %q", op)
	}
}

func (r *runner) createNames(phase string, reinsert bool) error {
	return r.measure(phase, "measured", func() phaseOutcome {
		if r.haveNames && len(r.names) > 0 {
			return phaseOutcome{err: fmt.Errorf("%s: names are already present; delete first", phase)}
		}
		if !reinsert {
			if err := r.ensureDirs(); err != nil {
				return phaseOutcome{err: err}
			}
			r.current = sourceDirName
		} else if !r.dirsReady {
			return phaseOutcome{err: fmt.Errorf("%s: directories are not initialized", phase)}
		}
		names, err := namesFor('f', r.cfg.Names, r.cfg.NameLen)
		if err != nil {
			return phaseOutcome{err: err}
		}
		dir, err := r.dirInode(r.current)
		if err != nil {
			return phaseOutcome{err: err}
		}
		known := make(map[string]uint32, len(names))
		ops := 0
		for i, name := range names {
			inode, err := r.fs.Create(dir, []byte(name), ext4.ModeRegular|0o644, 0, 0)
			if err != nil {
				return phaseOutcome{ops: ops, err: fmt.Errorf("%s: create %q (index %d): %w", phase, name, i, err)}
			}
			if inode == nil || inode.Number == 0 {
				return phaseOutcome{ops: ops, err: fmt.Errorf("%s: create %q returned no inode", phase, name)}
			}
			if previous, duplicate := known[name]; duplicate && previous != inode.Number {
				return phaseOutcome{ops: ops, err: fmt.Errorf("%s: duplicate created name %q", phase, name)}
			}
			known[name] = inode.Number
			ops++
		}
		synced := false
		if r.cfg.Sync {
			if err := r.fs.Sync(); err != nil {
				return phaseOutcome{ops: ops, err: fmt.Errorf("%s: sync: %w", phase, err)}
			}
			synced = true
		}
		r.haveNames = true
		r.prefix = 'f'
		r.names = names
		r.known = known
		r.order = nil
		r.haveOrder = false
		return phaseOutcome{ops: ops, synced: synced, validate: func() (*Validation, error) {
			if !r.cfg.Verify {
				return nil, nil
			}
			return r.validateCurrent(phase)
		}}
	})
}

func (r *runner) renameNames(cross bool) error {
	phase := "rename"
	if cross {
		phase = "rename-cross"
	}
	return r.measure(phase, "measured", func() phaseOutcome {
		if !r.haveNames || len(r.names) == 0 {
			return phaseOutcome{err: fmt.Errorf("%s: no names in expected state", phase)}
		}
		if !r.dirsReady {
			return phaseOutcome{err: fmt.Errorf("%s: directories are not initialized", phase)}
		}
		oldNames := append([]string(nil), r.names...)
		oldKnown := r.known
		fromWhich := r.current
		toWhich := r.current
		newPrefix := r.prefix
		var newNames []string
		if cross {
			if r.current == sourceDirName {
				toWhich = crossDirName
			} else {
				toWhich = sourceDirName
			}
			newNames = oldNames
		} else {
			switch r.prefix {
			case 'f':
				newPrefix = 'r'
			case 'r':
				newPrefix = 'f'
			default:
				return phaseOutcome{err: fmt.Errorf("%s: cannot rename prefix %q", phase, r.prefix)}
			}
			var err error
			newNames, err = namesFor(newPrefix, r.cfg.Names, r.cfg.NameLen)
			if err != nil {
				return phaseOutcome{err: err}
			}
		}
		fromDir, err := r.dirInode(fromWhich)
		if err != nil {
			return phaseOutcome{err: err}
		}
		toDir, err := r.dirInode(toWhich)
		if err != nil {
			return phaseOutcome{err: err}
		}
		ops := 0
		for i, oldName := range oldNames {
			if err := r.fs.Rename(fromDir, []byte(oldName), toDir, []byte(newNames[i])); err != nil {
				return phaseOutcome{ops: ops, err: fmt.Errorf("%s: rename %q -> %q (index %d): %w", phase, oldName, newNames[i], i, err)}
			}
			ops++
		}
		synced := false
		if r.cfg.Sync {
			if err := r.fs.Sync(); err != nil {
				return phaseOutcome{ops: ops, err: fmt.Errorf("%s: sync: %w", phase, err)}
			}
			synced = true
		}
		known := make(map[string]uint32, len(newNames))
		for i, oldName := range oldNames {
			if number, ok := oldKnown[oldName]; ok {
				known[newNames[i]] = number
			}
		}
		r.known = known
		r.names = newNames
		r.prefix = newPrefix
		if cross {
			r.current = toWhich
		}
		r.order = nil
		r.haveOrder = false
		return phaseOutcome{ops: ops, synced: synced, validate: func() (*Validation, error) {
			if !r.cfg.Verify {
				return nil, nil
			}
			validation, err := r.validateCurrent(phase)
			if err != nil {
				return nil, err
			}
			if err := r.validateAbsentNames(fromWhich, oldNames); err != nil {
				return nil, err
			}
			if validation != nil {
				validation.Detail = fmt.Sprintf("%s: exact set, order and lookup identities verified; %d old names absent from /%s", phase, len(oldNames), fromWhich)
			}
			return validation, nil
		}}
	})
}

func (r *runner) deleteNames(phase string) error {
	return r.measure(phase, "measured", func() phaseOutcome {
		if !r.haveNames || len(r.names) == 0 {
			return phaseOutcome{err: fmt.Errorf("%s: no names in expected state (run create first)", phase)}
		}
		oldNames := append([]string(nil), r.names...)
		which := r.current
		dir, err := r.currentDirInode()
		if err != nil {
			return phaseOutcome{err: err}
		}
		ops := 0
		for i, name := range oldNames {
			if err := r.fs.Unlink(dir, []byte(name)); err != nil {
				return phaseOutcome{ops: ops, err: fmt.Errorf("%s: unlink %q (index %d): %w", phase, name, i, err)}
			}
			ops++
		}
		synced := false
		if r.cfg.Sync {
			if err := r.fs.Sync(); err != nil {
				return phaseOutcome{ops: ops, err: fmt.Errorf("%s: sync: %w", phase, err)}
			}
			synced = true
		}
		r.haveNames = false
		r.prefix = 0
		r.names = nil
		r.known = make(map[string]uint32)
		r.order = nil
		r.haveOrder = false
		return phaseOutcome{ops: ops, synced: synced, validate: func() (*Validation, error) {
			if !r.cfg.Verify {
				return nil, nil
			}
			validation, err := r.validateCurrent(phase)
			if err != nil {
				return nil, err
			}
			if err := r.validateAbsentNames(which, oldNames); err != nil {
				return nil, err
			}
			if validation != nil {
				validation.Detail = fmt.Sprintf("%s: directory empty; %d names absent", phase, len(oldNames))
			}
			return validation, nil
		}}
	})
}

func (r *runner) doRemount(role string, verify bool) error {
	if r.fs == nil {
		return errors.New("remount: volume is not mounted")
	}
	unmountStart := r.startStep("remount-unmount", role)
	unmountErr := r.fs.Unmount()
	unmountStep := r.captureStep(unmountStart, 1, false, unmountErr)
	r.steps = append(r.steps, unmountStep)
	r.fs = nil
	if unmountErr != nil {
		return fmt.Errorf("remount-unmount: %w", unmountErr)
	}
	mountStart := stepStart{
		phase:   "remount-mount",
		role:    role,
		started: time.Now(),
		device:  r.dev.Counters(),
		heap:    readMem(),
	}
	fs, mountErr := ext4.Mount(r.dev, ext4.Options{Writable: true, Clock: r.clock})
	r.fs = fs
	mountStep := r.captureStep(mountStart, 1, false, mountErr)
	if mountErr == nil {
		if r.dirsReady {
			if err := r.reloadDirs(); err != nil {
				mountErr = err
			}
		}
		if mountErr == nil && verify && r.dirsReady {
			validation, err := r.validateCurrent("remount")
			mountStep.Validation = validation
			if err != nil {
				mountErr = err
			}
		}
	}
	mountStep.OK = mountErr == nil
	if mountErr != nil {
		mountStep.Error = mountErr.Error()
	}
	r.steps = append(r.steps, mountStep)
	if mountErr != nil {
		return fmt.Errorf("remount-mount: %w", mountErr)
	}
	return nil
}

// --- one round -----------------------------------------------------------------

func stopPeak(peak **peakSampler, round *Round) {
	if *peak == nil {
		return
	}
	alloc, inuse := (*peak).Stop()
	round.PeakSampled = true
	round.PeakHeapAlloc = alloc
	round.PeakHeapInuse = inuse
	*peak = nil
}

func (r *runner) shutdown(round *Round) error {
	if r.fs == nil {
		return nil
	}
	round.StatusFinal = snapshotStatus(r.fs)
	started := time.Now()
	err := r.fs.Unmount()
	round.UnmountNS = time.Since(started).Nanoseconds()
	r.fs = nil
	if err == nil {
		round.Unmounted = true
	}
	return err
}

func runRound(cfg Config, sourcePath, sourceSHA256 string, sourceSize uint64, workDir string, index int) (round Round, retErr error) {
	round.Index = index
	roundStart := time.Now()
	workPath := filepath.Join(workDir, fmt.Sprintf("round-%02d.img", index))
	if err := os.Remove(workPath); err != nil && !os.IsNotExist(err) {
		retErr = fmt.Errorf("remove stale work image: %w", err)
		round.Error = retErr.Error()
		return round, retErr
	}
	copiedSize, copiedSHA, copyNS, err := copyImage(sourcePath, workPath)
	round.CopyNS = copyNS
	round.ImagePath = workPath
	round.ImageSizeBytes = copiedSize
	round.ImageSHA256 = copiedSHA
	if err != nil {
		retErr = fmt.Errorf("copy image: %w", err)
		round.Error = retErr.Error()
		return round, retErr
	}
	if copiedSize != sourceSize || copiedSHA != sourceSHA256 {
		retErr = fmt.Errorf("work image differs from source: copied %d bytes sha=%s, source %d bytes sha=%s", copiedSize, copiedSHA, sourceSize, sourceSHA256)
		_ = os.Remove(workPath)
		round.Error = retErr.Error()
		return round, retErr
	}
	dev, err := openFileDevice(workPath)
	if err != nil {
		_ = os.Remove(workPath)
		retErr = fmt.Errorf("open work image: %w", err)
		round.Error = retErr.Error()
		return round, retErr
	}
	r := newRunner(cfg, dev)
	r.round = index
	var peak *peakSampler
	defer func() {
		if peak != nil {
			stopPeak(&peak, &round)
		}
		if r.fs != nil {
			_ = r.fs.Unmount()
			r.fs = nil
		}
		if dev != nil {
			_ = dev.Close()
		}
		if !cfg.KeepWork {
			_ = os.Remove(workPath)
		}
		round.Steps = r.steps
		if retErr != nil {
			round.Error = retErr.Error()
			round.OK = false
		}
	}()
	mountStart := time.Now()
	fs, err := ext4.Mount(dev, ext4.Options{Writable: true, Clock: r.clock})
	round.MountNS = time.Since(mountStart).Nanoseconds()
	if err != nil {
		retErr = fmt.Errorf("mount: %w", err)
		return round, retErr
	}
	r.fs = fs
	round.StatusAtMount = snapshotStatus(fs)
	runtime.GC()
	round.HeapBefore = readMem()
	if cfg.PeakSample {
		peak = startPeakSampler(time.Duration(cfg.PeakIntervalNS))
	}
	for _, op := range cfg.Ops {
		if err := r.runOp(op); err != nil {
			retErr = err
			break
		}
	}
	stopPeak(&peak, &round)
	if retErr == nil {
		if err := r.shutdown(&round); err != nil {
			retErr = fmt.Errorf("cleanup unmount: %w", err)
		}
	} else if r.fs != nil {
		_ = r.shutdown(&round)
	}
	round.DeviceTotal = dev.Counters()
	round.HeapAfter = readMem()
	round.MaxRSSBytes, round.MaxRSSAvailable = maxRSSBytes()
	round.ElapsedNS = time.Since(roundStart).Nanoseconds()
	if retErr != nil {
		round.Error = retErr.Error()
		round.OK = false
		return round, retErr
	}
	round.OK = true
	return round, nil
}

// --- summary and output --------------------------------------------------------

type phaseAggregate struct {
	Phase   string
	Count   int
	Metrics map[string][]float64
}

var summaryMetrics = []string{
	"elapsed_ns", "ns_per_op",
	"dev_reads", "dev_writes", "dev_flushes", "dev_bytes_read", "dev_bytes_written",
	"cache_reads", "cache_hits", "prefetch_reads", "prefetch_fetches", "commits",
}

func medianFloats(values []float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	if len(sorted)%2 == 0 {
		return (sorted[mid-1] + sorted[mid]) / 2
	}
	return sorted[mid]
}

func stepMetrics(step Step) map[string]float64 {
	return map[string]float64{
		"elapsed_ns":        float64(step.ElapsedNS),
		"ns_per_op":         step.NSPerOp,
		"dev_reads":         float64(step.DeviceDelta.Reads),
		"dev_writes":        float64(step.DeviceDelta.Writes),
		"dev_flushes":       float64(step.DeviceDelta.Flushes),
		"dev_bytes_read":    float64(step.DeviceDelta.ReadBytes),
		"dev_bytes_written": float64(step.DeviceDelta.WriteBytes),
		"cache_reads":       float64(step.StatusDelta.CacheReads),
		"cache_hits":        float64(step.StatusDelta.CacheHits),
		"prefetch_reads":    float64(step.StatusDelta.PrefetchReads),
		"prefetch_fetches":  float64(step.StatusDelta.PrefetchFetches),
		"commits":           float64(step.StatusDelta.Commits),
	}
}

func aggregatePhases(report *Report) []phaseAggregate {
	order := make([]string, 0)
	byPhase := make(map[string]*phaseAggregate)
	for _, round := range report.Rounds {
		for _, step := range round.Steps {
			if step.Role != "measured" || !step.OK {
				continue
			}
			aggregate, ok := byPhase[step.Phase]
			if !ok {
				aggregate = &phaseAggregate{Phase: step.Phase, Metrics: make(map[string][]float64)}
				byPhase[step.Phase] = aggregate
				order = append(order, step.Phase)
			}
			aggregate.Count++
			values := stepMetrics(step)
			for _, name := range summaryMetrics {
				aggregate.Metrics[name] = append(aggregate.Metrics[name], values[name])
			}
		}
	}
	result := make([]phaseAggregate, 0, len(order))
	for _, phase := range order {
		result = append(result, *byPhase[phase])
	}
	return result
}

func buildSummary(report *Report) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "%s summary\n", toolName)
	fmt.Fprintf(&builder, "schema=%s\n", report.Schema)
	fmt.Fprintf(&builder, "ok=%t\n", report.OK)
	if report.Error != "" {
		fmt.Fprintf(&builder, "error=%s\n", sanitizeNote(report.Error))
	}
	fmt.Fprintf(&builder, "image=%s\n", report.Image.Path)
	fmt.Fprintf(&builder, "image_sha256=%s\n", report.Image.SHA256)
	fmt.Fprintf(&builder, "image_bytes=%d\n", report.Image.SizeBytes)
	fmt.Fprintf(&builder, "names=%d\n", report.Config.Names)
	fmt.Fprintf(&builder, "name_len=%d\n", report.Config.NameLen)
	fmt.Fprintf(&builder, "rounds=%d\n", report.Config.Rounds)
	fmt.Fprintf(&builder, "cache=%s\n", report.Config.CacheMode)
	fmt.Fprintf(&builder, "ops=%s\n", strings.Join(report.Config.Ops, ","))
	fmt.Fprintf(&builder, "duration_ns=%d\n", report.DurationNS)
	builder.WriteString("\n")
	fmt.Fprintf(&builder, "round\tok\telapsed_ns\tcopy_ns\tmount_ns\tunmount_ns\tpeak_heap_alloc\tpeak_heap_inuse\tmax_rss_bytes\terror\n")
	for _, round := range report.Rounds {
		fmt.Fprintf(&builder, "%d\t%t\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%s\n",
			round.Index, round.OK, round.ElapsedNS, round.CopyNS, round.MountNS, round.UnmountNS,
			round.PeakHeapAlloc, round.PeakHeapInuse, round.MaxRSSBytes, sanitizeNote(round.Error))
	}
	builder.WriteString("\n")
	fmt.Fprintf(&builder, "phase\tcount\tmedian_elapsed_ns\tmin_elapsed_ns\tmax_elapsed_ns\tspread_pct\tmedian_ns_per_op\tmedian_dev_reads\tmedian_dev_writes\tmedian_dev_flushes\tmedian_cache_reads\tmedian_cache_hits\tmedian_prefetch_reads\tmedian_prefetch_fetches\tmedian_commits\n")
	for _, aggregate := range aggregatePhases(report) {
		medians := make(map[string]float64, len(summaryMetrics))
		for _, name := range summaryMetrics {
			medians[name] = medianFloats(aggregate.Metrics[name])
		}
		elapsed := aggregate.Metrics["elapsed_ns"]
		minElapsed, maxElapsed := 0.0, 0.0
		if len(elapsed) > 0 {
			minElapsed, maxElapsed = elapsed[0], elapsed[0]
			for _, value := range elapsed[1:] {
				if value < minElapsed {
					minElapsed = value
				}
				if value > maxElapsed {
					maxElapsed = value
				}
			}
		}
		spread := 0.0
		if medians["elapsed_ns"] > 0 {
			spread = (maxElapsed - minElapsed) / medians["elapsed_ns"] * 100
		}
		fmt.Fprintf(&builder, "%s\t%d\t%.0f\t%.0f\t%.0f\t%.2f\t%.3f\t%.0f\t%.0f\t%.0f\t%.0f\t%.0f\t%.0f\t%.0f\t%.0f\n",
			aggregate.Phase, aggregate.Count, medians["elapsed_ns"], minElapsed, maxElapsed, spread,
			medians["ns_per_op"],
			medians["dev_reads"], medians["dev_writes"], medians["dev_flushes"],
			medians["cache_reads"], medians["cache_hits"], medians["prefetch_reads"],
			medians["prefetch_fetches"], medians["commits"])
	}
	return builder.String()
}

func sanitizeNote(value string) string {
	value = strings.ReplaceAll(value, "\t", " ")
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	return value
}

const tsvHeader = "round\tphase\trole\tops\telapsed_ns\tns_per_op\tok\tsynced\tdev_reads\tdev_writes\tdev_flushes\tdev_bytes_read\tdev_bytes_written\tcache_reads\tcache_hits\tprefetch_reads\tprefetch_fetches\tcommits\theap_alloc_before\theap_alloc_after\tpeak_heap_alloc\tpeak_heap_inuse\tnote"

func buildTSV(report *Report) string {
	var builder strings.Builder
	builder.WriteString(tsvHeader)
	builder.WriteString("\n")
	for _, round := range report.Rounds {
		for _, step := range round.Steps {
			note := step.Error
			if note == "" && step.Validation != nil {
				note = fmt.Sprintf("expected=%d observed=%d lookups=%d order=%s %s",
					step.Validation.ExpectedCount, step.Validation.ObservedCount,
					step.Validation.Lookups, step.Validation.OrderSHA256, step.Validation.Detail)
			}
			values := []string{
				strconv.Itoa(round.Index),
				step.Phase,
				step.Role,
				strconv.Itoa(step.Ops),
				strconv.FormatInt(step.ElapsedNS, 10),
				strconv.FormatFloat(step.NSPerOp, 'f', 3, 64),
				strconv.FormatBool(step.OK),
				strconv.FormatBool(step.Synced),
				strconv.FormatUint(step.DeviceDelta.Reads, 10),
				strconv.FormatUint(step.DeviceDelta.Writes, 10),
				strconv.FormatUint(step.DeviceDelta.Flushes, 10),
				strconv.FormatUint(step.DeviceDelta.ReadBytes, 10),
				strconv.FormatUint(step.DeviceDelta.WriteBytes, 10),
				strconv.FormatUint(step.StatusDelta.CacheReads, 10),
				strconv.FormatUint(step.StatusDelta.CacheHits, 10),
				strconv.FormatUint(step.StatusDelta.PrefetchReads, 10),
				strconv.FormatUint(step.StatusDelta.PrefetchFetches, 10),
				strconv.FormatUint(step.StatusDelta.Commits, 10),
				strconv.FormatUint(step.HeapBefore.HeapAlloc, 10),
				strconv.FormatUint(step.HeapAfter.HeapAlloc, 10),
				strconv.FormatUint(round.PeakHeapAlloc, 10),
				strconv.FormatUint(round.PeakHeapInuse, 10),
				sanitizeNote(note),
			}
			builder.WriteString(strings.Join(values, "\t"))
			builder.WriteString("\n")
		}
	}
	return builder.String()
}

func outputFiles(outDir string) (string, string, string) {
	return filepath.Join(outDir, "ext4dirbench.json"),
		filepath.Join(outDir, "ext4dirbench.tsv"),
		filepath.Join(outDir, "ext4dirbench.txt")
}

func prepareOutput(cfg Config) error {
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return err
	}
	jsonPath, tsvPath, txtPath := outputFiles(cfg.OutDir)
	for _, path := range []string{jsonPath, tsvPath, txtPath} {
		if _, err := os.Stat(path); err == nil && !cfg.Force {
			return fmt.Errorf("output %s already exists; use a fresh -out directory or -force", path)
		}
	}
	return nil
}

func writeOutputs(report *Report, cfg Config) error {
	jsonPath, tsvPath, txtPath := outputFiles(cfg.OutDir)
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	if err := os.WriteFile(jsonPath, encoded, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(tsvPath, []byte(buildTSV(report)), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(txtPath, []byte(buildSummary(report)), 0o644); err != nil {
		return err
	}
	return nil
}

func run(args []string) int {
	cfg, err := parseConfig(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, toolName+":", err)
		return 2
	}
	if err := prepareOutput(cfg); err != nil {
		fmt.Fprintln(os.Stderr, toolName+":", err)
		return 2
	}
	hostname, _ := os.Hostname()
	report := &Report{
		Schema:    schema,
		Tool:      toolName,
		Args:      append([]string(nil), args...),
		StartedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Config:    cfg,
		Environment: Environment{
			GoVersion: runtime.Version(),
			GOOS:      runtime.GOOS,
			GOARCH:    runtime.GOARCH,
			NumCPU:    runtime.NumCPU(),
			Hostname:  hostname,
		},
		Rounds: make([]Round, 0, cfg.Rounds),
	}
	started := time.Now()
	sourceInfo, err := os.Stat(cfg.Image)
	if err != nil {
		report.Error = "image stat: " + err.Error()
	} else if !sourceInfo.Mode().IsRegular() {
		report.Error = fmt.Sprintf("image %s is not a regular file", cfg.Image)
	}
	var sourceSize uint64
	var sourceSHA string
	if report.Error == "" {
		sourceSize, sourceSHA, err = hashFile(cfg.Image)
		if err != nil {
			report.Error = "image hash: " + err.Error()
		}
	}
	workDir := cfg.WorkDir
	if report.Error == "" && workDir == "" {
		workDir, err = os.MkdirTemp("", "ext4dirbench-*")
		if err != nil {
			report.Error = "temporary work dir: " + err.Error()
		}
	} else if report.Error == "" {
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			report.Error = "work dir: " + err.Error()
		}
	}
	report.Image = ImageInfo{Path: cfg.Image, SizeBytes: sourceSize, SHA256: sourceSHA, WorkDir: workDir, KeptWork: cfg.KeepWork}
	if report.Error == "" {
		for index := 1; index <= cfg.Rounds; index++ {
			round, roundErr := runRound(cfg, cfg.Image, sourceSHA, sourceSize, workDir, index)
			report.Rounds = append(report.Rounds, round)
			if roundErr != nil {
				report.Error = fmt.Sprintf("round %d: %v", index, roundErr)
				break
			}
		}
	}
	if workDir != "" && cfg.WorkDir == "" && !cfg.KeepWork {
		_ = os.Remove(workDir)
	}
	report.DurationNS = time.Since(started).Nanoseconds()
	report.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	report.OK = report.Error == ""
	if report.OK {
		for _, round := range report.Rounds {
			if !round.OK {
				report.OK = false
				if report.Error == "" {
					report.Error = round.Error
				}
			}
		}
	}
	if report.OK && len(report.Rounds) != cfg.Rounds {
		report.OK = false
		report.Error = fmt.Sprintf("completed %d of %d rounds", len(report.Rounds), cfg.Rounds)
	}
	if err := writeOutputs(report, cfg); err != nil {
		fmt.Fprintln(os.Stderr, toolName+": write outputs:", err)
		return 2
	}
	fmt.Print(buildSummary(report))
	if !report.OK {
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:]))
}
