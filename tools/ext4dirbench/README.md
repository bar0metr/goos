# ext4dirbench

Standalone host workload harness for large ext4 directories. It imports the
production `goos/userspace/ext4` package, mounts a real image file through a
counting `ext4.Device`, and measures one or more fresh-image rounds. It does
not use QEMU, KVM, the VFS, IPC or any test-only ext4 helpers.

Files written into a fresh `-out DIR`: `ext4dirbench.json` (full report),
`ext4dirbench.tsv` (one row per measured/warm-up/setup step) and
`ext4dirbench.txt` (human summary with round medians/spread). The tool refuses
to overwrite existing output unless `-force`.

## Image requirements

`-image` must be a freshly formatted writable-profile 4 KiB ext4 image with
enough free inodes for `names + 2` and enough free blocks for `names`
directory entries and inode tables. It must not already contain `/src` or
`/dst`; the harness creates them. The input is opened read-only and is never
modified: each round copies it to `-work-dir` (or a temp directory) and mounts
the copy. Use an image with an explicit inode count for 100k names (for
example an `mke2fs -N` fixture); the default 1 GiB bench volume may have fewer
than 100k inodes. `large_dir` volumes are candidate-only after M8d: baseline
`f0b4b978` refuses them read-write.

## Operations

`-ops` is a comma-separated ordered list (default
`create,lookup,enumerate,rename,rename-cross,delete`):

| op | behaviour |
|---|---|
| `create` | make `/src` and `/dst`, create `names` empty regular files in `/src` with names `f` + padded index (6 chars = `f00000`..`f99999`) |
| `lookup` | `Lookup` every current name in the current directory; validates distinct regular inodes |
| `enumerate` | expand to `readdir` then `prefetch` |
| `readdir` | full `FS.ReadDir`; validates exact set/count and stable order digest |
| `prefetch` | full `FS.PrefetchDir` using `FS.List()`; validates exact set/count/order and decoded inodes; compares order to saved `readdir`/validation order |
| `rename` | same-directory `Rename` of all names, toggling prefix `f`↔`r` |
| `rename-cross` | move all current names from `/src` to `/dst` or back; same names |
| `delete` | `Unlink` all current names; validates empty directory and all old names absent |
| `delete-reinsert` | delete all names, validate empty, then recreate original `f*` names in the current directory; emit two measured steps |
| `remount` | unmount + writable remount with validation; emit `remount-unmount` and `remount-mount` steps |

Operation order is the caller's responsibility: `create` (or a prior round
state) is required before the others. `create` always fills `/src`; after
`rename-cross` later operations use `/dst`. Default names use exact length
`-name-len` (6 by default, matching fsbench); for 100k names 6 chars supports
`f00000`..`f99999`; longer names and longer prefixes are supported.

## Cache modes and timing

- `-cache as-listed` (default): execute operations in the listed order on one
  mount; validations run after each measured phase and may warm metadata
  caches before the next phase.
- `-cache cold`: before each measured `lookup`, `readdir`, `prefetch` (and
  each half of `enumerate`), insert an unvalidated remount so the measured
  phase starts on a fresh mount with the prior workload's ext4 metadata and
  prefetch caches gone. Setup has only the two directory-name reload lookups,
  recorded in `role=setup` remount steps; no state validation runs before the
  measured phase.
- `-cache warm`: before each measured read operation, run one unmeasured
  warm-up pass (recorded `role=warmup`), then measure the warmed pass.

Each mutating phase calls `FS.Sync()` at its end when `-sync=true` (default)
and includes that commit in the phase elapsed time, mirroring fsbench's
directory-fsync convention. `-sync=false` measures only batched in-memory
mutation work. Per-op time is the phase mean (`elapsed_ns / ops`); there are
no per-op tail percentiles. `-verify=false` skips the extra post-phase
`ReadDir`+`Lookup` validation (measured `readdir`/`prefetch` and `lookup`
checks still run); use it only for exploratory timing.

Metrics per step: wall time, mean per-op time, device logical read/write/flush
counts and bytes, ext4 `Status` deltas (`cache_reads`, `cache_hits`,
`prefetch_reads`, `prefetch_fetches`, `commits`), Go heap before/after and
sampled round peaks (`-peak-sample`, `-peak-interval`; sampling has a small
overhead, disable it for pure timing), process max RSS where available, and
round copy/mount/unmount times. All counters are host-side ext4-level counters,
not block-service or virtio counters.

## Usage (Lead runs these)

```sh
export GOTOOLCHAIN=local
export GOCACHE="$PWD/build/cache/go"
export XDG_CACHE_HOME="$PWD/build/cache"

# 10k names, five fresh-image rounds, historical operation order:
go run ./tools/ext4dirbench \
  -image /path/to/fresh-empty-ext4.img \
  -names 10000 -name-len 6 -rounds 5 \
  -ops create,lookup,enumerate,rename,rename-cross,delete \
  -cache as-listed -out build/evidence/ext4dirbench-10k

# 100k names (image must have >= 100002 inodes):
go run ./tools/ext4dirbench \
  -image /path/to/fresh-empty-ext4-100k.img \
  -names 100000 -name-len 6 -rounds 5 \
  -ops create,lookup,enumerate,rename,rename-cross,delete \
  -cache as-listed -out build/evidence/ext4dirbench-100k

# Cold enumeration/lookup: remount before each read phase.
go run ./tools/ext4dirbench -image /path/to/fresh-empty-ext4.img \
  -names 10000 -rounds 5 -ops create,lookup,enumerate,remount,lookup,enumerate,delete \
  -cache cold -out build/evidence/ext4dirbench-cold

# Delete/reinsert exercise:
go run ./tools/ext4dirbench -image /path/to/fresh-empty-ext4.img \
  -names 10000 -rounds 3 -ops create,lookup,delete-reinsert,lookup,enumerate,delete \
  -out build/evidence/ext4dirbench-reinsert
```

`-keep-work` keeps the per-round copied images; `-work-dir` chooses where the
copies live (the source image is always read-only). Output directories must be
fresh (unique per run) or `-force` is required.

## Baseline f0b4b978 command

The same `main.go` builds unchanged against baseline because it uses only the
exported production API. Do not check the harness into baseline; copy it as an
untracked file into a temporary detached worktree created by the Lead:

```sh
BASE=/tmp/goos-base-f0b4b978
git worktree add --detach "$BASE" f0b4b978ea52dad8c14f31d462527cf79ddf1960
mkdir -p "$BASE/tools/ext4dirbench"
cp tools/ext4dirbench/main.go "$BASE/tools/ext4dirbench/main.go"
(cd "$BASE" && env GOTOOLCHAIN=local GOCACHE="$PWD/build/cache/go" \
  XDG_CACHE_HOME="$PWD/build/cache" \
  go build -o /tmp/ext4dirbench-base ./tools/ext4dirbench)

# Run the candidate and baseline binaries sequentially on the same kind of
# fresh image, with identical flags, each in its own fresh -out directory.
/tmp/ext4dirbench-base -image /path/to/fresh-empty-ext4.img \
  -names 10000 -name-len 6 -rounds 5 \
  -ops create,lookup,enumerate,rename,rename-cross,delete \
  -out build/evidence/ext4dirbench-baseline-10k
```

For a valid comparison, use the same source image (or byte-identical copies),
the same workload flags, the same Go toolchain/build variant, and separate
output directories. Do not run baseline and candidate concurrently. 100k mutation
results from baseline are only comparable if baseline completes the same
volume and operations; if it returns ENOSPC/depth-limit errors, mark that cell
UNKNOWN. Enumeration on a prepared fixture is comparable only if the same
image is used on both.

## Limits

Host-only harness: no VFS, IPC, block service, virtio or QEMU/KVM timing is
measured. Device counters are ext4 `Device` calls (block-size logical
requests) through this process, not raw disk I/O or driver counts. `Status`
counters are per mount and reset at remount; mount/unmount steps are recorded
separately. `cache_reads` counts metadata-cache misses only and prefetch reads
are direct device reads, so the two are separate. No write cache or page cache
control exists beyond starting from a fresh copy and explicit remounts.
Per-phase timings are totals and means, not latency distributions. Go heap
peak is sampled, not exact; max RSS is process-wide and platform-unit
normalized.
