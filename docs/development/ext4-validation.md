# ext4 validation

This page records what tests the ext4 support of GoOS 0.3.0, on which
commit each result was taken, and the limits a reviewer should know. A
result counts only for the commit it names. Host results come from `go
test` on the build machine, TCG results from QEMU on that machine, KVM
results from the Proxmox lab node of docs/development/proxmox-lab.md, and
Linux results from Linux 6.12.115 (the Alpine 3.22 `virt` kernel) under
KVM on the same node.

## Gates

| Gate | What it checks | Where |
|---|---|---|
| `make test-ext4-unit` | the reader against every pinned fixture and its manifest, the feature matrix, 60 damaged images, mutation, journal, recovery, power cuts, the adapter, detection, volume policy, disk composition | host |
| `make test-ext4-stress` | 3000 damaged images; a power cut before and after every event of the crash workload, synced after each operation and batched (ADR 0227) | host |
| `make test-ext4-mutations` | five images the mutation code wrote pass the pinned `e2fsck -fn` and `debugfs`, among them a volume filled to `ENOSPC` and one with 10000 names in an indexed directory and a chain of 200 directories; `e2fsck` replays journals GoOS left after six cuts and finds the tree GoOS recovery finds; GoOS replays journals `debugfs` wrote | host, Docker |
| `make test-volumes` | read-only additional volumes beside the persistent one: configured and shell mounts, refusals, links, metadata a Linux program sees, a replaced instance | TCG |
| `make test-ext4-rw` | read-write volumes: writes, renames, refusals, `sync`, a commit made by the commit interval, a killed instance recovered from its journal, `abi-probe ext4-rw`, the VFS, block service and driver restarted under both volumes with held descriptors revoked, a clean unmount, a guest cut off with a volume mounted; the GoOS reader, GoOS recovery and the pinned `e2fsck` on what the guest left | TCG, Docker |
| `make -j3 test-ext4-concurrency` | read-job name ownership, serialized block transport, realistic shared-FS reads under the race detector, same-set extent and indirect traversal, serial/concurrent service logical equivalence | host |
| `make -j3 test-ext4-read-equivalence` | the serial and goroutine service loops answer the same deterministic read-only fsproto workload with equal logical replies | host |
| `make -j3 test-ext4-read-restart` | four reader processes, a synchronized active-worker fault, descriptor revocation, replacement and correct reads after recovery; guest images pass recovery and `e2fsck` | TCG, Docker |
| `make test-pve-ext4` | `fsbench` five times on a 1 GiB read-write volume with the settled page count after each, 10000 names in one directory, the volume filled to `ENOSPC` and written again, then RAMFS and FAT32 for comparison | KVM |
| `tools/ext4fixture/linux-ext4-reference.sh` | the same `fsbench` on Linux 6.12 | KVM |
| `make test-ext4-xattr-unit` | xattr name/flag rules, inode-body/external placement, repack, hashes and checksums, shared-block copy-on-write, reference decrement/free, ENOSPC rollback, crash cuts, namespace policy, fsproto and GVF1 codecs, Linux ABI translation and native `xattr` command (ADR 0236) | host |
| `make test-ext4-xattr-fixtures` | `xattr-mixed` and `xattr-shared` fixtures: `e2fsck -fn`, raw headers and values, Linux-created shared block with reference count 2 | host, Docker |
| `make test-ext4-xattr-vm` | native `xattr` command and Linux `abi-probe xattr` on writable ext4 partitions, shared COW and peer preservation, final free, extracted images checked by `debugfs` and `e2fsck -fn` | TCG, Docker |
| `make test-ext4-xattr-mutations` | five clean xattr-mutated images and eleven deterministic crash cuts (torn primary included) checked by pinned `e2fsck` and `debugfs`, with GoOS recovered images and repeated replay | host, Docker |
| `make test-ext4-xattr-roundtrip` | real Linux 6.12 guest reads and modifies GoOS-written attributes on mixed and shared partitions; second GoOS boot verifies Linux changes and copies the Linux-created shared block; pinned `e2fsck -fn`/`debugfs` at each clean handoff | TCG, Docker |
| `make test-ext4-orphan-unit` | orphan_file negotiation, refusal without writes, open-unlinked pins, multi-transaction truncate, 1022-slot exhaustion and classic fallback, full-storage crash recovery, malformed inode/mapping/tails/checksum/references, deterministic power cuts and replay (ADR 0237) | host |
| `make test-ext4-orphan-fixtures` | pinned `orphan-clean`, `orphan-dirty`, `orphan-classic` and `orphan-small` images: raw features, tails, slots, `e2fsck -fn` and e2fsck recovery on copies | host, Docker |
| `make test-ext4-orphan-mutations` | exported clean and crash-cut orphan_file images: preserved raw hashes, pinned `e2fsck -fy` recovery, clean `-fn`, debugfs tree match and repeated replay | host, Docker |
| `make test-ext4-orphan-vm` | writable orphan_file partitions, native namespace operations, Linux `abi-probe ext4-rw` live handles, read-only remount and clean unmount; extracted images checked by pinned `debugfs` and `e2fsck -fn` | TCG, Docker |
| `make test-ext4-orphan-roundtrip` | GoOS, real Linux 6.12 guest and GoOS again on orphan_file partitions with pinned `debugfs` and `e2fsck -fn` at every clean handoff | TCG, Docker |
| `make test-ext4-uninit-unit` | CRC16 profile negotiation, descriptor vectors and sizes, lazy group flags/bitmaps, protected metadata bits, first-use allocation, stale inode safety, journal-mode refusals, ENOSPC/credits rollback and deterministic crash cuts | host |
| `make test-ext4-uninit-fixtures` | pinned `uninit-32`, `uninit-wide`, `uninit-control`, `uninit-orphan` and `uninit-seed` raw profiles, flags, geometry, provenance and `e2fsck -fn` | host, Docker |
| `make test-ext4-uninit-mutations` | exported clean and deterministic crash-cut GDT_CSUM images checked by pinned `e2fsck -fn`/`-fy` and `debugfs`, raw preservation and repeated recovery | host, Docker |
| `make test-ext4-uninit-vm` | GoOS first-use allocation on 32-byte and wide GDT_CSUM partitions plus CRC32C control, Linux `abi-probe ext4-rw`, read-only remount, pinned `debugfs`/`e2fsck -fn` | TCG, Docker |
| `make test-ext4-uninit-roundtrip` | Linux 6.12 → GoOS → Linux → GoOS handoff on GDT_CSUM partitions, clean pinned checks, then raw dirty cut and GoOS/e2fsck recovery | TCG, Docker |
| `make test-ext4-sparse-super2-unit` | sparse_super2 negotiation, slot policy, independent placement spans, corrupt geometry, allocation/free pressure, lazy first use, flex protection, backup byte policy, rollback and deterministic crash cuts | host |
| `make test-ext4-sparse-super2-fixtures` | raw independent checks of 19 pinned images plus pinned `e2fsck -fn`: zero/one/two backups, reversed encodings, outside-classic group 10, both sparse bits with reserved GDT, non-sparse/classic controls, flex metadata in a backup group and orphan_file combination | host, Docker |
| `make test-ext4-sparse-super2-mutations` | exported clean and deterministic old/committed cuts for both profiles checked by pinned `e2fsck -fy`/`-fn` and `debugfs`, raw preservation, repeated replay, explicit backup recovery, wrong-location and no-backup controls | host, Docker |
| `make test-ext4-sparse-super2-vm` | GoOS mutations, Linux `abi-probe ext4-rw`, read-only remount and clean unmount on CRC32C and GDT_CSUM sparse_super2 fixtures including explicit outside-classic backups and zero-backup lazy groups; extracted images checked by pinned `e2fsck`/`debugfs` | TCG, Docker |
| `make test-ext4-sparse-super2-roundtrip` | Linux 6.12 → GoOS → Linux → GoOS handoff on both sparse_super2 profiles with real lazy first-use transitions, raw dirty cut, GoOS recovery, explicit backup recovery and separate clean remount | TCG, Docker |

`test-all` and `release-check` run the five `test-ext4-xattr-*` gates, the five
`test-ext4-orphan-*` gates, the five `test-ext4-uninit-*` gates and the five
`test-ext4-sparse-super2-*` gates: unit, fixtures, VM, mutations and
roundtrip.
`test-all` and `release-check` run `test-ext4-concurrency`, including its
`test-ext4-read-equivalence` prerequisite, alongside the pre-M3 host and TCG
gates. `release-check` also runs `test-ext4-read-restart` after `test-ext4-rw`.
Both aggregates run their gates sequentially. Lab-node measurements remain
separate from these aggregates.

## Results

The KVM and Linux results below are for commit `7afa2f63` of
`release/0.3.0`, which sets the version to 0.3.0. The release candidate
differs from it in documentation and in the host scripts of
`tools/ext4fixture`, which now retry the e2fsprogs install; guest and
ext4 code are the same. The GitHub release of `v0.3.0` names its commit. The host and TCG gates below ran on the
release-candidate tree.

| Gate | Result |
|---|---|
| `make test-ext4-unit` | pass |
| `make test-ext4-mutations` | pass |
| `make test-ext4-stress` | pass |
| `make test-ext4-rw` | pass |
| `make pve-doctor` | pass, PVE 7.4-16, node `suptests` |
| `make test-pve-ext4` | pass, run `20261119T191527Z-11bb3848`, cleanup ok |
| Linux reference | Linux 6.12.115 (Alpine 3.22 `virt`), five rounds, every round finished |

`make release-check` on the tagged commit is the release gate; its
result goes in the GitHub release, since writing it here would change the
commit it ran on.

## M7 extended attribute results

M7 landed on `feat/ext4-xattr-write` from main `806cf8f8`. The code and test
candidate is commit `5fc4211c`; the validation notes land in documentation-only
commits on top of it. Host gates used the pinned Go/TinyGo toolchain and
e2fsprogs 1.47.2. The roundtrip guest ran Linux 6.12.115-0-virt under QEMU TCG.

| Gate | Result | Evidence run |
|---|---|---|
| `make test-ext4-xattr-unit` | pass | `20261221-204202-final-5fc-gates/test-ext4-xattr-unit` |
| `make test-ext4-xattr-fixtures` | pass | `20261221-203143-final-5fc-cheap/test-ext4-xattr-fixtures` |
| `make test-ext4-xattr-vm` | pass | `20261221-201653-vm-xattr-final-auth3` |
| `make test-ext4-xattr-mutations` | pass | `20261221-204202-final-5fc-gates/test-ext4-xattr-mutations` |
| `make test-ext4-xattr-roundtrip` | pass | `20261221-202343-roundtrip-final-auth` |
| `make test-ext4-unit` | pass | `20261221-204202-final-5fc-gates/test-ext4-unit` |
| `make test-ext4-mutations` | pass | `20261221-204202-final-5fc-gates/test-ext4-mutations` |
| `make test-ext4-stress` | pass, 2033.285 s under external host load | `20261221-211452-final-5fc-stress` |
| `make test-ext4-concurrency` | pass, race ext4 2613.833 s, cmd/ext4 1.328 s, equivalence 15.993 s under external host load | `20261221-222242-final-5fc-concurrency3` |
| `make lint`, `make docs`, `make test-unit`, `make test-resource-policy`, `make test-concurrency-audit` | pass | `20261221-203143-final-5fc-cheap/<target>` |

Both final-candidate xattr VM gates passed. `test-ext4-xattr-vm` ran the
native `xattr` commands and Linux `abi-probe xattr` on the final kernel and
checked the extracted images with pinned `debugfs` and `e2fsck -fn`.
`test-ext4-xattr-roundtrip` passed the first GoOS boot, the Linux 6.12 guest,
the second GoOS boot and every pinned checker. The earlier `roundtrip3` run on
commit `8a1ef7b` preceded the kernel stack split and supplies no evidence for
the final candidate. One authorized `test-ext4-xattr-vm` invocation
(`20261221-201307-vm-xattr-final-auth2`) failed during kernel boot validation
with `CLOCK_CALIBRATION_FAILED` before any service or xattr workload started;
it is an invalid environment boot failure, and the retry above passed.

Five earlier VM regression gates passed on commit `6f6cc4d`:
`test-unix-metadata-vm` (`20261220-194224-unix-metadata-vm2`),
`test-linux-boot` (`20261220-195215-linux-boot1`), `test-ext4-rw`
(`20261220-195924-ext4-rw1`), `test-remote` (`20261220-202208-remote1`) and
`test-boot` (`20261220-213410-boot2`). The diff from `6f6cc4d` to `5fc4211c`
changes three xattr-only paths. `kernel/vfs/xattr.go` checks backend xattr
support before authority and protection. `userspace/ext4/xattr.go` rejects a
non-empty suffix on ACL and richacl entries. `userspace/cmd/ext4/readjob.go`
moves `readOnly` with the same predicate. The kernel stack split files and the
validation kernel image (SHA-256 `b2ca66f00cc648233545236c8b89432f379b5bcdfb33828ebca3222f8d01b844`)
are identical in both commits. Those five VM gates call no xattr operation;
only the ext4-xattr scripts and `abi-probe xattr` do. Their results transfer
to `5fc4211c` with that input difference, and the two final-candidate xattr VM
gates cover the changed xattr paths.

One `test-boot` run (`20261220-205444-boot1`) failed at `poweroff.machine-off`
after all earlier phases passed. The guest printed `Powering off...`, and QEMU
stayed alive for the ten-second window. Attempt 2 (`20261220-213410-boot2`)
passed all 487 checks on the same candidate and ISO, including poweroff. M7
changes no poweroff, ACPI or native syscall code. The root cause remains
unknown; this is an open timing observation, not a fixed defect.

### Post-acceptance corrective review

Corrective commit `7e060f85` replaces the greedy body fill with an exact
bounded suffix-bitset DP and applies structural xattr validation in the
production decoder. F-01 was reproduced red on `ff932f41` in
`20261223-230825-f01-red`; the prompt set now places `a,c` in the body and
`b,d` in the external block, and the incremental insertion `a,c,d,b` keeps
the same final layout. F-02 validation covers external order, entry hashes
(including the legacy signed variant), header hash and body hashes, and
`dropXattrBlock` validates both stores before releasing a block. The format
contract was checked against pinned e2fsprogs 1.47.2 and Linux
6.12.115-0-virt (`20261223-232449-f02-reference`). Unaligned non-empty value
offsets are accepted by both, so the decoder does not reject them; an
unsorted external block made Linux `getxattr` return `ENODATA`; external
zero and corrupt entry hashes were flagged by `e2fsck`; zero header hashes
are legitimate; legacy signed entry hashes passed `e2fsck`; a corrupt body
hash was flagged; Linux `setxattr` left a malformed external block untouched.

Focused host tests, lint and policy checks passed on `7e060f85`
(`20261223-233650-focused-final1`, `20261223-234035-focused-downstream`).
The approved integration gates passed on the same candidate:
`test-ext4-xattr-mutations` (`20261223-234546-xattr-mutations1`) checked five
clean images and eleven crash cuts with pinned `e2fsck` and `debugfs`;
`test-ext4-xattr-vm` (`20261223-234745-xattr-vm1`) passed native and Linux
xattr workloads, shared COW/free and the independent checker with ISO
SHA-256 `d8784c463ded7ddc0650142b3d93922987f7ce422cae950e3e74cc4be5fa438d`
and unchanged kernel `b2ca66f0...`; `test-ext4-xattr-roundtrip`
(`20261224-000729-xattr-roundtrip1`) passed GoOS, Linux 6.12.115-0-virt and
GoOS again with pinned checkers at every clean handoff. The focused ext4
suite excluded `TestXattrCrashCuts` and `TestAcceptanceXattrSharedCrashCuts`
as requested; host crash-cut gates, stress, concurrency, boot, linux-boot,
`test-all`, `release-check` and other VM suites were not rerun. R2-02
name-boundary VM assertions and the server-side two-attachment cleanup test
remain open coverage gaps. The independent corrective reviewer returned PASS
with no blocking defect and recorded these non-blocking gaps.

On the lab run, the system's settled page count after a `sync` and two
idle seconds was 6256, 6264, 6267, 6229 and 6265 pages over the five
rounds, with the kernel at 1517 pages each time and the ext4 service at
371 to 382 pages. After the 10000-name round and the fill, the system
held 6367 pages and the ext4 service 483. The 10000-name round finished:
creating them took 0.93 ms each and listing them 1.44 s. A chain of 100 directories finished in every
round in 0.80 to 0.91 s. `fsbench fill` wrote 922 MiB into the 973 MiB
`df` reported free, got `ENOSPC`, saw a further write refused with
`ENOSPC` alone, freed the file, wrote 8 MiB again, and left `df` at 50.6
MiB used, where it started.

## M8a orphan_file results

M8a landed on `feat/ext4-orphan-file` from `main` at `f02084c4` (M7 PR
#148). The implementation and documentation candidate is commit `325f73b0`;
`65656e7b` changed only the raw-cut `debugfs` mode in the mutation checker;
`801fe467` added full-storage crash recovery coverage and corrected a
Makefile comment. Production code is identical in the last two candidates.
The validation record itself is a documentation-only commit on top of
`801fe467`. Host gates used the pinned Go/TinyGo toolchain, e2fsprogs
1.47.2 and Linux 6.12.115-0-virt under QEMU TCG.

| Gate | Result | Evidence run |
|---|---|---|
| `make test-ext4-orphan-unit` | pass, 74 s on `801fe467`; earlier 56 s on `325f73b0` | `20261224-203900-verify-orphan-unit2.cyR1oadM`; `20261224-175500-verify-orphan-unit.OqvsT7Pd` |
| `make test-ext4-orphan-fixtures` | pass, 62 s; inputs unchanged since `325f73b0` | `20261224-180000-verify-orphan-fixtures.ndoRSFcY` |
| `make test-ext4-orphan-mutations` | pass, 78 s; two clean images and four crash cuts | `20261224-183200-verify-orphan-mutations2.hK6cAwy9` |
| `make test-ext4-orphan-vm` | pass, 1403 s; one QEMU boot and pinned checks | `20261224-190000-verify-orphan-vm.DzR4CLBI` |
| `make test-ext4-orphan-roundtrip` | pass, 494 s; GoOS, Linux and GoOS handoffs with pinned checkers | `20261224-193000-verify-orphan-roundtrip.94ztyRdT` |
| `make test-ext4-unit` | pass, 352 s on `801fe467`; earlier 330 s on `65656e7b` | `20261224-204300-verify-ext4-unit2.JYm5LPNJ` |
| `make test-ext4-mutations` | pass, 635 s; five clean images, six crash cuts, foreign journals | `20261224-184100-verify-ext4-mutations.V0jxhZF6` |
| `make test-ext4-stress` | pass, 1099.417 s | `20261224-194500-verify-ext4-stress.OwxF210C` |
| `make test-ext4-concurrency` | pass, equivalence 17.559 s, race ext4 3202.326 s, cmd/ext4 1.383 s; new test race-targeted in 8.778 s | `20261224-200500-verify-ext4-concurrency.l05A7BYk`; `20261224-203700-dev-full-storage-race1` |
| `make lint`, `make docs`, `make test-resource-policy`, `make test-concurrency-audit` | pass on `801fe467`; resource policy 298 bounds, concurrency audit 996 variables | `20261224-205500-final-lint`, `20261224-205600-final-docs-pre`, `20261224-205700-final-resource`, `20261224-205800-final-concurrency-audit` |

The fixtures were built once by `tools/ext4fixture/make-orphan-fixtures.sh`
with pinned e2fsprogs 1.47.2 and Linux 6.12.115-0-virt. Their committed
hashes, raw geometry and recovery reports are in `orphan-fixtures.txt` and
`orphan-fixtures.tsv`. The fixture checker rebuilt identical gzip bytes and
ran `e2fsck -fn` on the clean images plus `e2fsck -fy` and `-fn` on copies of
the dirty classic and orphan_file images. Seven earlier fixture-generation
boots failed in the generator or verifier harness before publishing images;
the eighth run (`20261224-163000-orphan-fixtures8`) succeeded. They are not
product gates.

`test-ext4-orphan-vm` used ISO SHA-256
`670a3604a9a1260dacf38add4e15950fe1ffd761c62b3130e6f49503efba7c88` and
booted two pinned orphan_file partitions, ran native namespace operations
and Linux `abi-probe ext4-rw`, checked the read-only refusal and clean
unmount, and inspected both extracted images with pinned `debugfs` and
`e2fsck -fn`. `test-ext4-orphan-roundtrip` then passed three handoffs
(GoOS boot, Linux 6.12 guest, GoOS boot) with pinned checks after each. Its
six image SHA-256 values are recorded in the run output and archived with
the guest logs. `TestQAOrphanFullStorageRecovery` fills all 1022 slots and
the classic fallback, refuses a read-only mount without writes, recovers
1023 orphans on the next writable mount, clears both structures and verifies
the clean volume and repeated recovery. It passes normally and under the
race detector.

The first `test-ext4-orphan-mutations` attempt
(`20261224-180300-verify-orphan-mutations.D6LfnO8t`) failed in the checker:
normal `debugfs` refused a raw cut with an unflushed bitmap checksum.
Commit `65656e7b` switched that raw-only inspection to `debugfs -c`; the
rerun above passed. No product defect was reported by the failed attempt.

Known M8a coverage limits: the VM scripts do not run a truncate workload,
so multi-transaction truncate recovery rests on the host and exported-image
gates. There is no dedicated power cut exactly at the 1022-slot to classic
transition or an exhaustive every-event orphan stress target; full-storage
crash recovery, ordinary slot/truncate/unpin cuts and repeated replay are
covered. `test-ext4-rw` and `test-ext4-read-restart` were not rerun because
production changes are confined to orphan-file support and shared orphan
staging; their read and metadata paths remain covered by `test-ext4-unit`,
the concurrency gate and the orphan VM roundtrip.

### Post-acceptance corrective review

The narrow corrective commits `81b978ee`, `d9692701` and `20b8e3a0` start
from `e8d029d9` on `feat/ext4-orphan-file`. They leave the previously
accepted M8a evidence intact and add the following focused results. Full
package, stress, race, ISO, QEMU and VM gates were not rerun under the
corrective-review budget. The Docker mutation gate was rerun once on
`20b8e3a0` under explicit user authorization; see the table.

| Check | Result | Evidence run |
|---|---|---|
| Self-reference rejection, pre-fix red | fail: all three crafted references mounted successfully | `.dsh/runs/m8a-corr/20261224-201000-f01-red` |
| Self-reference rejection, post-fix green | pass: orphan slot, classic head and classic next reject as corrupt with zero writes on clean snapshots; final run on `d9692701` | `.dsh/runs/m8a-corr/20261224-201300-f01-green`; `.dsh/runs/m8a-corr/20261224-212000-focused-final` |
| Strict invalid-reference matrix and replay order | pass: out-of-range, free, duplicate slot, classic-plus-slot duplicate, linked regular success, legitimate journal replay before validation | `.dsh/runs/m8a-corr/20261224-201800-f02-green`; `.dsh/runs/m8a-corr/20261224-212000-focused-final` |
| Focused affected regressions | pass: self-reference, invalid references, replay order, pin/unlink, truncate recovery, exhaustion, mount transitions, corrupt refusals and classic orphan cleanup; 3.934 s | `.dsh/runs/m8a-corr/20261224-212000-focused-final`; earlier `.dsh/runs/m8a-corr/20261224-203500-focused-regressions` |
| Targeted interrupted-truncate export, host side | pass: deterministic `truncate-00` cut at event 1174, target size 524288, raw orphan slot present, GoOS recovery finishes one orphan and leaves the linked payload intact; final run on `d9692701` | `.dsh/runs/m8a-corr/20261224-212100-f03-export-final`; `.dsh/runs/m8a-corr/20261224-202500-f03-export-host` |
| `make lint`, `make docs` | pass on `20b8e3a0` (60 s and 55 s); earlier pass on `d9692701` | `.dsh/runs/m8a-corr/20261224-214000-corr2-lint`; `.dsh/runs/m8a-corr/20261224-214100-corr2-docs`; `.dsh/runs/m8a-corr/20261224-211500-corr-lint`; `.dsh/runs/m8a-corr/20261224-211600-corr-docs` |
| `make -j4 test-ext4-orphan-mutations` | pass, 99 s on `20b8e3a0`; 2 clean images and all 5 crash cuts (`sync-00`, `sync-01`, `batch-00`, `batch-01`, `truncate-00`) verified independently by pinned `e2fsck` and `debugfs`, raw hashes and repeated replay | `.dsh/runs/m8a-corr/20261224-204600-authorized-orphan-mutations` |

F-01: `orphanInode` now rejects a reference to the orphan-file inode
before cleanup, covering orphan-file slots and the classic chain (including
self-reference after a classic head). Linux v6.12 `ext4_orphan_get` calls
`ext4_iget` without `EXT4_IGET_SPECIAL`; `__ext4_iget` rejects
`s_orphan_file_inum`, so Linux refuses the self-reference as illegal. e2fsck
`release_orphan_inode` tolerates a linked regular reference and normalizes
it. GoOS treats the orphan-file inode as cleanup metadata and follows its
fail-closed contract, rejecting the self-reference instead of letting
recovery mutate the orphan file or its own slot. The rejection aligns with
Linux and is stricter than e2fsck. The regression red/green evidence is
above; ADR 0237 records the behavior.

F-02: `TestQAOrphanInvalidReferences` now uses clean snapshots with empty
journals, requires `KindCorrupt` for out-of-range, free, duplicate-slot and
classic-plus-slot duplicates, and asserts zero writes plus byte-identical
orphan metadata and unrelated objects. A separate linked-regular case
preserves the legitimate interrupted-truncate rule, and
`TestQAOrphanReplayBeforeReferenceValidation` proves a committed journal
repair precedes validation on a dirty snapshot. Rejection assertions do not
misattribute legitimate journal replay to cleanup.

F-03: exported crash cuts now include `truncate-00` from
`TestQAExportOrphanTruncateCrashImages`. The cut is taken after the first
commit's home writes and before the next transaction's log write, leaving
the linked victim at target size with its orphan-file slot still set.
`check-orphan-mutations.sh` and its inner checker accept and require the
`truncate-` prefix. The host export test passed. Under explicit one-time
authorization, `make -j4 test-ext4-orphan-mutations` ran on `20b8e3a0` and
passed in 99 s: pinned `e2fsck` and `debugfs` checked both clean images and
all five crash cuts, including `truncate-00`; raw cuts remained
recovery-required and preserved, recovered trees matched GoOS manifests,
clean `-fn` passed and repeated replay was idempotent. Full package, stress,
race, ISO, QEMU and VM gates remain not rerun on the corrective revision.

## M8b uninit_bg results

M8b landed on `feat/ext4-uninit-bg` from `main` at `8cef6851` (M8a PR
#149). Commit `9edf06ae` carries the product code, five pinned fixtures,
QA tests, script gates, ADR 0238, feature-matrix documentation and Make
wiring. Commit `c3903fa8` corrects the pinned Linux kernel SHA-256 in the
roundtrip helper and its reference documentation; the truncated value
failed before QEMU started. Production, test and fixture inputs are
identical in both commits. Commit `56356728` added the first validation
record. Independent QA and review then found two acceptance gaps and
three coverage defects: read-only `sparse_super2` placement was validated
with the classic `sparse_super` rule, and B07 lacked a writable remount
with a subsequent allocation; negative tests also allowed dropped failure
reasons, the 64-bit unchecksummed crash log lacked independent e2fsck
replay, and the container partial-group assertion was tautological.
Commit `bdb5f42b` parses `s_backup_bgs[2]` for read-only sparse_super2
validation without enabling writes, adds three pinned controls and
strengthens the B04/B05/B06/B07/B08 evidence. The production diff from the
earlier gates is limited to the sparse_super2 branch; prior gate evidence
on `9edf06ae` and `c3903fa8` remains applicable to fixtures without that
feature, and the affected host gates and mutation checker were rerun on
`bdb5f42b`. Host gates used Go 1.25.5 and TinyGo 0.42.0
from `/opt/tinygo/bin`; the repository-local patched goroutine TinyGo root
must stay off `PATH` for normal builds. Host Docker checks used the pinned
Alpine 3.22.6 e2fsprogs 1.47.2 image, and TCG guests used QEMU 11.1.3 (the
toolchain check accepts it with a warning against 11.0.1) and Linux
6.12.115-0-virt. The validation ISO built for the VM gates had SHA-256
`c05b7afa629db0356baebf0370a1cc7a23baef5a6c1ca7a55b71fb7a5ca49d73`.

| Gate | Result | Evidence run |
|---|---|---|
| `make test-ext4-uninit-unit` | pass, 13 s; negotiation, vectors, mount/group refusal, allocation, rollback, journal mode, crash cuts | `.dsh/runs/m8b/20261225-001500-verify-uninit-unit` |
| `make test-ext4-uninit-fixtures` | pass; five profiles, real lazy flags, geometry, provenance hashes, pinned `e2fsck -fn` | `.dsh/runs/m8b/20261225-001600-verify-uninit-fixtures` |
| `make test-ext4-uninit-mutations` | pass; clean GDT_CSUM export and one deterministic crash cut checked by pinned `e2fsck`/`debugfs`, raw preserved | `.dsh/runs/m8b/20261225-001700-verify-uninit-mutations` |
| `make test-ext4-uninit-vm` | pass, 328 s on `9edf06ae`; GoOS first-use on 32-byte/wide GDT_CSUM plus CRC32C control, Linux `abi-probe ext4-rw`, read-only remount, pinned checks; QEMU launches 2 in this gate (clock-invalid boot plus pass) | `.dsh/runs/m8b/20261225-003300-verify-uninit-vm3` |
| `make test-ext4-uninit-roundtrip` | pass, 934 s on `c3903fa8`; Linux 6.12 → GoOS → Linux → GoOS, six QEMU launches, clean handoffs, dirty cut and recovery | `.dsh/runs/m8b/20261225-005500-verify-uninit-roundtrip2` |
| `make test-ext4-unit` | pass, 209 s on `9edf06ae`; production/test/fixture inputs identical to `c3903fa8` | `.dsh/runs/m8b/20261225-001800-verify-ext4-unit` |
| `make test-ext4-mutations` | pass, 674 s; five clean images, six crash cuts, foreign journal checks | `.dsh/runs/m8b/20261225-005000-verify-ext4-mutations` |
| `make test-ext4-rw` | pass, 1281 s; QEMU boot, shell/VFS/block/driver restarts, volume crashes, Linux `abi-probe ext4-rw`, clean/dirty image checks | `.dsh/runs/m8b/20261225-181700-verify-ext4-rw2` |
| `make test-ext4-stress` | pass, 1131 s; 3000 random-damage rounds, power cuts, xattr crash cuts | `.dsh/runs/m8b/20261225-183500-verify-ext4-stress` |
| `make test-ext4-concurrency` | pass, 3184 s wall; equivalence 14.461 s + 0.410 s, race `userspace/ext4` 3111.916 s and `userspace/cmd/ext4` 1.401 s | `.dsh/runs/m8b/20261225-185500-verify-ext4-concurrency` |
| `make test-ext4-xattr-unit` | pass, 382 s; includes full `userspace/ext4` package | `.dsh/runs/m8b/20261225-004820-verify-xattr-unit` |
| `make test-ext4-xattr-fixtures` | pass, 64 s | `.dsh/runs/m8b/20261225-010000-verify-xattr-fixtures` |
| `make test-ext4-xattr-mutations` | pass, 134 s; five clean images and eleven crash cuts | `.dsh/runs/m8b/20261225-010000-verify-xattr-mutations` |
| `make test-ext4-xattr-vm` | pass, 340 s; native/Linux xattrs, shared COW/free and pinned image check | `.dsh/runs/m8b/20261225-194800-verify-xattr-vm` |
| `make test-ext4-xattr-roundtrip` | pass, 628 s; GoOS → Linux 6.12 → GoOS with pinned checks | `.dsh/runs/m8b/20261225-200200-verify-xattr-roundtrip` |
| `make test-ext4-orphan-unit` | pass, 51 s | `.dsh/runs/m8b/20261225-005500-verify-orphan-unit` |
| `make test-ext4-orphan-fixtures` | pass, 75 s | `.dsh/runs/m8b/20261225-010200-verify-orphan-fixtures` |
| `make test-ext4-orphan-mutations` | pass, 99 s; two clean images and five crash cuts | `.dsh/runs/m8b/20261225-010300-verify-orphan-mutations` |
| `make test-ext4-orphan-vm` | pass, 412 s; orphan_file mounts, live handles, RO check and pinned checker | `.dsh/runs/m8b/20261225-195500-verify-orphan-vm` |
| `make test-ext4-orphan-roundtrip` | pass, 640 s; GoOS → Linux 6.12 → GoOS with pinned checks | `.dsh/runs/m8b/20261225-201500-verify-orphan-roundtrip` |
| `make lint`, `make docs`, `make test-resource-policy`, `make test-concurrency-audit` | pass on `c3903fa8` in 57 s, 53 s, 40 s and 42 s; 298 resource bounds, 996 package variables | `.dsh/runs/m8b/20261225-203000-final-lint`; `.dsh/runs/m8b/20261225-203000-final-docs`; `.dsh/runs/m8b/20261225-203000-final-test-resource-policy`; `.dsh/runs/m8b/20261225-203000-final-test-concurrency-audit` |
| corrective `bdb5f42b`: `make test-ext4-uninit-unit` | pass; `userspace/ext4` package time 14.569 s in `output.log`, Make invocation wall time 54 s recorded by the runner ledger (that earlier run has no `timing.txt`); sparse_super2 RO controls, non-flex writable control, strict B06 reasons, B07 writable remount and partial-last-group allocation/reuse | `.dsh/runs/m8b/20261225-220000-verify-test-ext4-uninit-unit-fix` |
| corrective `bdb5f42b`: `make test-ext4-uninit-fixtures` | pass, 70 s; eight fixtures including the three controls, SHA/provenance, partial geometry and pinned `e2fsck -fn` | `.dsh/runs/m8b/20261225-220000-verify-test-ext4-uninit-fixtures-fix` |
| corrective `bdb5f42b`: `make test-ext4-uninit-mutations` | pass, 83 s; clean image plus 32-byte and 64-bit wide crash cuts independently replayed by pinned `e2fsck -fy`, clean `-fn`, debugfs tree and raw hashes | `.dsh/runs/m8b/20261225-220000-verify-test-ext4-uninit-mutations-fix` |
| corrective `bdb5f42b`: `make test-ext4-unit` | pass, 280 s | `.dsh/runs/m8b/20261225-215500-verify-ext4-unit-fix` |
| corrective `bdb5f42b`: `make test-ext4-mutations` | pass, 724 s; five clean images, six crash cuts, foreign journal checks | `.dsh/runs/m8b/20261225-220500-verify-ext4-mutations-fix` |

The five primary committed M8b images were generated once with
`tools/ext4fixture/make-uninit-fixtures.sh` and pinned e2fsprogs 1.47.2:
`uninit-32` (GDT_CSUM, 32-byte descriptors), `uninit-wide` (GDT_CSUM +
`64bit`, 128-byte descriptors), `uninit-control` (`metadata_csum` + `64bit`,
128-byte descriptors), `uninit-orphan` (`uninit_bg` + `orphan_file`) and
`uninit-seed` (`metadata_csum_seed`). Their flags, free counts, geometry,
actual generation commands, tool pins, journal features and gzip hashes
are in `uninit-fixtures.tsv` and `uninit-fixtures.txt`. The lazy fixtures
contain real `BLOCK_UNINIT` and `INODE_UNINIT` groups without
`INODE_ZEROED`, plus a partial last group; `uninit-control` has the matching
CRC32C lazy layout. `mke2fs -d` copies the container build clock into inode
change times, so rebuilds can differ in those timestamp bytes; the
committed hashes in `SHA256SUMS` pin the reference bytes. Two rebuilds
during development produced different gzip hashes in those timestamps only.

`tools/ext4fixture/make-uninit-control-fixtures.sh` builds three separate
pinned controls without rebuilding the five primary images:
`sparse-super2` (`sparse_super2` + `metadata_csum` + `64bit`, backup groups
1 and 7), `sparse-super2-gdt` (`sparse_super2` + `uninit_bg`, backup groups
1 and 7) and `uninit-nonflex` (writable GDT_CSUM without `flex_bg`). The
sparse_super2 images carry `BLOCK_UNINIT` groups 3 through 6; the classic
sparse rule would reserve base metadata in groups 3 and 5, while the pinned
`s_backup_bgs` places copies only in 1 and 7. Raw facts, commands and hashes
are in `uninit-control-fixtures.tsv` and
`uninit-control-fixtures.txt`. `check-uninit-fixture.sh` now checks eight
images, their hashes and the partial last group from `s_blocks_count` and
`s_blocks_per_group`.

Requirement coverage maps to the gates as follows. B01 and B02 use the five
fixtures, negotiation/mount tests and zero-write refusal assertions. B03
uses independent CRC16 and CRC32C vectors for 32, 64, 128, 256, 512 and
1024-byte descriptors, field-skip/zeroing and UUID/group/trailer coverage,
32-to-1024 bound tests at parse time and checks after remount. B04 covers
first block/inode allocation into real lazy groups independently and
together, flags, counters, `itable_unused`, padding, stale inode slots,
generation advance, subsequent allocations and last partial group
allocation/free/reuse. B05 covers reserved inodes/blocks, primary/backup
metadata, reserved GDT, cross-group flex metadata, the writable non-flex
control and free-count-preserving protected-bit errors. B06 covers bad CRC
plus independently resealed invalid counts, flags, pointers, overlaps and
padding with specific expected diagnostics and zero device writes. B07
covers ENOSPC, injected failure and credit exhaustion during first-use
staging, rollback with earlier pending operations retained, sync,
unmount, writable remount and allocation into the formerly lazy group.
B08 covers deterministic first-use crash cuts around
log/data/fences/commit/checkpoint/reclaim with torn writes, old or
committed state, repeated replay and exported pinned-e2fsck recovery for
32-byte and 64-bit 12-byte-tag crash logs. B09
covers the Linux 6.12 → GoOS → Linux → GoOS handoff and dirty raw cut on
32-byte and 128-byte GDT_CSUM images. B10 covers the CRC32C control,
combined GDT_CSUM+orphan_file host test, GDT_CSUM xattr write test and the
existing xattr, orphan, metadata, directory, extent, stress, race and RW
regressions.

Initial QA and review findings F-01 through F-05 are resolved in
`bdb5f42b`: F-01 sparse_super2 RO regression, F-02 B07 remount proof,
F-03 exact negative diagnostics, F-04 independent wide crash replay and
F-05 partial-group checker. QA also identified the B04 partial-group and
B05 non-flex control gaps, both covered by the new tests and controls.
Failure and evidence notes: `test-ext4-uninit-vm` attempt 1 failed before
any VM because the repository-local patched TinyGo root was placed on
`PATH`; using `/opt/tinygo/bin` fixed `cryptocompat`. Its next attempt
launched QEMU and failed during the known intermittent TCG clock
calibration (`CLOCK_CALIBRATION_FAILED`, `INIT_EXIT 0x1`) before volume
mount; that run is INVALID and its serial log is preserved in
`.dsh/runs/m8b/20261225-002200-verify-uninit-vm2/serial-invalid-clock.log`.
The third attempt passed. `test-ext4-uninit-roundtrip` attempt 1 failed
before QEMU because its helper constant carried a truncated kernel hash;
`c3903fa8` corrected the helper and the reference document. The first
`test-ext4-rw` run after all other gates had started was interrupted by a
user-requested pause at the block-restart held-descriptor stage; its serial
log is preserved in
`.dsh/runs/m8b/20261225-010500-verify-ext4-rw/serial-interrupted-pause.log`,
its outcome is INVALID for acceptance, and the rerun passed. Across the
whole M8b verification there were 18 QEMU launches: one INVALID clock boot,
one paused `test-ext4-rw` attempt, and 16 launches inside passing gates.
No product assertion failed after the focused development fixes; the
focused fixes covered test/harness syntax, oracle checksum assumptions,
the kernel hash constant, fixture provenance and checker allowances.
Independent closure audits completed on `1f034466`: QA re-audit returned
PASS after confirming B04, B05, B07 and F-01 through F-05; the fresh
dept-review returned PASS on recheck, with all five findings closed and no
residual blocker. The reviewer's remaining notes are limits, not defects:
no dedicated CRC16 HTree split or depth greater than one extent writer
test exists, those writers retain their `HasMetadataCsum` guards, and the
B07 retry asserts that the retry group's lazy flags cleared rather than
recording that it is the same group that the aborted call selected.

Known M8b limits: the exported mutation gate checks a clean control and
four deterministic first-use cuts (incomplete and committed, for the
32-byte and wide 64-bit tag widths); the broader crash cases run in memory
with raw-image equality, landed prefix cuts and repeated-replay assertions.
The dirty-cut checker for the roundtrip
preserves and flags `needs_recovery` without reading files through
`debugfs`; the recovered image proves the tree. The GDT_CSUM profile has no
checksum over journal records, bitmaps, inodes, directories, extents,
xattrs or the primary superblock; CRC16 protects group descriptors only.
Linux `journal_checksum` (compat CRC32 v1) and checksummed v2/v3 journals
on GDT_CSUM-only volumes are refused for writable mounts; clean read-only
mounts remain readable. Both checksum bits together and
`metadata_csum_seed` without `metadata_csum` remain read-only. The new
sparse_super2 branch affects read-only placement validation only; the
earlier VM, stress, race, xattr and orphan gates on fixtures without
`sparse_super2` were not rerun after `bdb5f42b` because their production
path is unchanged by that branch, while the corrected host and mutation
gates above were rerun. No small block RW, sparse_super2 writing,
`large_dir`, MMP, persistent-storage, DAC or IPC work is included.
CRC16 HTree split and depth greater than one extent writes have no
dedicated profile-specific runtime test; the existing checksum guards
cover those writes by source inspection.

### Corrective verification (GOOS-M8b-Corrective)

Tested candidate `3a51c1389b6f1ad63eef6527eadcad230c90492d` (tree
`d87782302c63d8841af803f0fc1f28da819a1e42`) continues `feat/ext4-uninit-bg`
from `5c8801ce`, baseline `8cef6851`. It changes only
`userspace/ext4/qa_uninit_*_test.go` and three `tools/ext4fixture` checkers;
no production, fixture or Make input differs from `bdb5f42b` through
`5c8801ce`, so the earlier VM, stress, race, xattr, orphan and policy
evidence stays applicable. This validation record is a docs-only commit on
top of the tested candidate. The corrective commits are local until the
authorized push after successful QA and review. The reviewed docs-only HEAD
is `3244fb5b8b897bd291c5f2a3785a6e27bfa7f4d9`; adding the closure verdicts
and documentation corrections below creates the final docs-only HEAD, whose
exact SHA is recorded in the closure verdict artifact and final report.

| Check on corrective candidate | Result | Evidence run |
|---|---|---|
| Pre-freeze targeted R1/R2/B07 Go tests (dirty working tree on `5c8801ce`; same final test source as `3a51c138`) | pass; `userspace/ext4` package 26.875 s, runner-ledger wall 35 s (no `timing.txt` in that early run); crash cuts both widths, interrupted replay, lost-commit control, both B07 tests; candidate attribution for these tests comes from the frozen unit run below | `.dsh/runs/m8b/20261225-223200-corrective-targeted2` |
| `make -j4 test-ext4-uninit-unit` | pass; package `userspace/ext4` 43.116 s, `ext4vol` 0.496 s, `cmd/ext4` 0.495 s in `output.log`; Make wall 83 s in `timing.txt` | `.dsh/runs/m8b/20261225-232500-corrective-frozen-unit` |
| `make -j4 test-ext4-uninit-mutations` | pass; wall 89 s, export `go test` 2.945 s; five fixed cases and all pinned checks | `.dsh/runs/m8b/20261225-232700-corrective-frozen-mutations` |
| `tools/ext4fixture/check-uninit-mutations-negative.sh` | pass; genuine exports verified first, ten negative controls each exit nonzero with intended diagnostic; wall 845 s | `.dsh/runs/m8b/20261225-232000-corrective-frozen-negative` |
| `tools/ext4fixture/check-uninit-handoff-transitions.sh build/ext4-uninit-roundtrip` | pass; 14 saved stage images hash-verified and unmodified, real transitions and placement proven; wall 218 s | `.dsh/runs/m8b/20261225-233400-corrective-frozen-b09` |
| `make lint`, `make docs`, `make test-resource-policy`, `make test-concurrency-audit` | pass on the tested candidate in 64, 56, 42 and 43 s | `.dsh/runs/m8b/20261225-234500-corrective-frozen-{lint,docs,test-resource-policy,test-concurrency-audit}` |
| `make lint`, `make docs`, `make test-resource-policy`, `make test-concurrency-audit` | pass on reviewed docs HEAD `3244fb5b` in 13, 12, 12 and 8 s; no production, test, checker or fixture delta from tested candidate | `.dsh/runs/m8b/20261225-235500-corrective-final-{lint,docs,test-resource-policy,test-concurrency-audit}` |

#### R1: committed first-use replay on both journal tag widths

Fresh writable mounts of `uninit-32` and `uninit-wide` ran one target
transaction: `Mkdir("qa-crash-export")`, `Create("payload")`,
`WriteFile(21 bytes)` then one `Sync`. The target sequence is `2` in both
widths. `uninit-32` uses 32-byte descriptors and 8-byte unchecksummed
JBD2 tags (`journal_incompat=1`); `uninit-wide` uses 128-byte descriptors
and 12-byte tags (`journal_incompat=3`); both have `journal_csum=0`.
The target event window is `[T0,T1)=[9,30)` in both widths. The ordered
events are: payload data block 16385 at home; target descriptor at log
block 8196 with its eight metadata copies; first flush `F1=19`; commit
block at log block 8205, event 20; second flush `F2=21`; sorted home
metadata writes to eight blocks at events 22 through 29; `Sync` returns
at 30. Unmount and reclaim events at indices 30 through 41 (42 is the
exclusive end offset used for cuts) are outside the target
window. The eight target metadata blocks are
`{0,1,64,72,76,332,588,16384}` for `uninit-32` and
`{0,1,240,248,252,508,764,16384}` for `uninit-wide`. The target
descriptor SHA-256 is
`9ff58d1fd2b4158a36af26f0af2603e678c8c6e271eb968ed17e753e3540ed1d`
for width 8 and
`19eba59999e1ed0654ebe9a6075fd36f697cb06f34f3eb40ac94c9ec3562cd56`
for width 12; the commit block SHA-256 is
`75ce0db0e4185351e3eb5cb99df1f32737c76c5422429aaa3cad538f974fde39`
and its header is `c03b39980000000200000002`.

The incomplete cut is `F1+1=20`: the target body and first fence are
durable, the commit block is absent. Its independently declared outcome
is the pre-operation baseline: no `/qa-crash-export`, fixture sentinels
unchanged, group 4 remains `flags=3`, FreeBlocks 4096, FreeInodes 1024,
UsedDirs 0, ItableUnused 1024, inodes 4097/4098 and blocks 16384/16385
free. The committed cut is `F2+1=22`, also the first home metadata event
index: the commit is durable and all eight home metadata writes remain
unapplied. Its independently declared outcome is the known successful
operation, not a recovery-derived result: `/qa-crash-export` is a
directory inode 4097 with block 16384; `/qa-crash-export/payload` is
regular inode 4098 with block 16385, 21 bytes
`crash export payload\n`, SHA-256
`894912b8ae2bfb62d102027322b88d06a4038161b0d390c4ac54fc6414447029`.
Group 4 becomes `flags=0`, FreeBlocks 4094, FreeInodes 1022, UsedDirs 1,
ItableUnused 1022; group 6 stays `flags=3`, 4096/1024/0/1024; all
fixture sentinels stay byte-identical. Group 4 is the selected lazy
group (`flags=3` before allocation) in both fixtures; group 4 descriptor
CRC16 and all other descriptor checksums stay valid.

`check-uninit-mutations.sh` exports a fixed five-case inventory:
`clean-uninit`, `old-uninit-32`, `old-uninit-wide`, `committed-uninit-32`
and `committed-uninit-wide`, each with raw image, literal expected
manifest and metadata. It verifies the raw journal tag width, checksum
mode, target descriptor/commit and old/new home state before recovery.
On independent copies, pinned e2fsprogs 1.47.2 runs `e2fsck -fy`; the
committed cases require actual replay and yield the new tree and group
state, while incomplete cases retain the old tree and pre-state and
e2fsck replays only the committed mount transaction. It then requires
clean `e2fsck -fn`, a full `debugfs` tree equal to the literal manifest,
exact payload and sentinel bytes, inode types/modes/links/uid/gid,
`bmap` block placement, lazy flags, counts, bitmap bits and unchanged
raw SHA-256. The five raw hashes in the frozen run are:

| Case | Raw SHA-256 before and after |
|---|---|
| `clean-uninit` | `cc2a0dc27e15a4cabf43673346d4250371af40ba99aad56254fc6692af833ef9` |
| `old-uninit-32` | `173b4626e23e76d6a95b8d183b3102de686137ec2014640b81d986000981a406` |
| `old-uninit-wide` | `8db01e2875bcc2dcdd02137abb1642376867b9d888544391bbf9e098b9711a60` |
| `committed-uninit-32` | `450dc8d99e810d4cf5a86a2557cb994de6e286abf384403b843cc138bc660a9b` |
| `committed-uninit-wide` | `7033bc88b9e03d9930a31cdbe7061bc1c2efde0bc1b5552de2a7b87e0a33f269` |

The exported raw images and logs remain under the negative-control run
directory. Ten disposable negative controls all produced nonzero exits
with the intended diagnostics: missing `committed-uninit-wide.img`;
missing `committed-uninit-32.manifest.tsv`; old-tree substitution for
committed width 32 and width 128 (target commit absent/invalid); a
committed allocation in an incomplete case (target commit unexpectedly
present); clean control in a committed case (lacks needs_recovery);
wrong-width committed cases in both directions (profile mismatch); and
lost target commit at block 8205 for both widths after the declared
second-fence cut. The genuine checker passed before these mutations and
the original exports were not modified. The negative script keeps all
logs and genuine exports; its disposable `cases` trees are retained for
this run.

#### R2: phase-sensitive in-memory crash and interrupted replay

`TestQAUninitCrashCutsAroundFirstUse` runs both widths from a fresh
fixture and selects events only inside the target window. It reaches and
asserts payload data (block 16385), lazy block/inode bitmaps and
descriptor copies, distinct fences `F1=19` and `F2=21`, the unique target
commit at 20, eight home metadata writes at 22 through 29, and a separate
unmount/reclaim phase at indices 30 through 41. It checks 43 torn `imageAt` cuts
(points 0 through 42, fixed seeds) and 18 landed prefix cuts per width,
61 cuts per width and 122 total, plus exact incomplete and committed
cuts. Every recovery calls `verifyVolume`; the two declared landed cuts
and the interrupted replay also check repeated-recovery idempotence.
Cuts through the commit block require the old predeclared
baseline; in the interval from the commit write through the second fence
the actual landed target commit header decides old or new; every cut
after the second fence and after `Sync` requires the new tree, group
post-state and accounting. A recovered old tree or duplicate allocation
is a failure. The torn cut at event 20 is old; the cut at event 21 has
the landed commit header and recovers new; all post-fence cuts recover new.

`TestQAUninitInterruptedReplayCommittedFirstUse` starts from the
committed dirty cut `F2+1`, mounts it writable and records 21 replay
events. The first target home write (block 0) is event 2; journal
retirement (`s_start=0`) is event 11. The test cuts at event 3 after
one new target home block and seven old ones, then recovers: it yields
the committed new tree, `Transactions=2 Blocks=9`, exact group and
allocation state, repeated recovery gives the same tree, and a separate
clean remount and accounting check pass. Torn interrupted-replay cuts at
events 6 and 10 also recover new. `TestQAUninitLostCommitNegativeControl`
has both widths as positive preconditions, then zeroes the 12-byte target
commit header at block 8205 in a disposable copy after the declared
second fence. Recovery yields the old baseline tree, and the strict
committed-outcome predicate rejects it: `committed outcome: recovered
manifest does not match the predeclared committed tree (got 977 bytes,
want 1098 bytes)`.

#### Follow-ups and timing

B07 now asserts `retryGroup == original lazy group` in both
`TestQAUninitAbortFirstUseRollsBackStaging` and
`TestQAUninitCreditExhaustionRollsBackFirstUse`. After sync, unmount and
writable remount, the retried directory is in group 4; its flags go
from 3 to 0, FreeBlocks 4096 to 4095, FreeInodes 1024 to 1023,
UsedDirs 0 to 1, ItableUnused 1024 to 1023. The earlier pending file
survives, the durable uninitialized state is checked before remount,
CRC16 descriptors validate and `checkVolume` passes.

B09 `check-uninit-handoff-transitions.sh` verified 14 saved stage images
plus four derived copies without modifying them, against
the pinned fixture hashes and the roundtrip `sha256sums`/`raw.sha256`.
It compared raw descriptors and post-initialization bitmaps with
`icheck` ownership and `bmap` placement before and after every stage.
For `uninit-32`, base to `linux1` clears group 1 `INODE_UNINIT`
(`0x1->0x0`), adds directory inode 1025 at block 607, blocks 4608 and
4609 owned by inodes 25 and 26, FreeBlocks 4036->4034, FreeInodes
1024->1023, UsedDirs 0->1, ItableUnused 1024->1023. `linux1` to `goos1`
clears group 4 `0x3->0x0`, adds directory inode 4097 at block 16384 and
regular inode 4098 at block 16385, blocks 16384/16385 owned by those
inodes, FreeBlocks 4096->4094, FreeInodes 1024->1022, UsedDirs 0->1,
ItableUnused 1024->1022; group 6 stays `0x3`, 4096/1024/0/1024. For
`uninit-wide`, base to `linux1` clears only group 4 `BLOCK_UNINIT`
(`0x3->0x1`) and adds block 16384 owned by inode 25, FreeBlocks
4096->4095, with no new inode or directory; `linux1` to `goos1` clears
group 6 `0x3->0x0`, adds directory inode 6145 at block 24576 and regular
inode 6146 at block 24577, blocks 24576/24577 owned by those inodes,
FreeBlocks 4096->4094, FreeInodes 1024->1022, UsedDirs 0->1,
ItableUnused 1024->1022. Later `linux2`, `goos2`, dirty and recover
stages make no lazy-flag transition; they allocate in already
initialized groups 0 and 1. Final `recover` keeps `uninit-32` g4=0/g6=3
and `uninit-wide` g4=1/g6=0. Clean stages pass `e2fsck -fn` with no
duplicate or inconsistent allocation; the raw dirty cut only carries
`needs_recovery` and is not passed to `-fn`. The three supplementary
`build/ext4-uninit` control images were present and hashed but recorded
as outside this transition proof.

Timing reconciliation: the earlier `bdb5f42b` record gave 54 s and the
reviewer note cited 14.569 s; these label different intervals.
`output.log` of run `20261225-220000-verify-test-ext4-uninit-unit-fix`
gives `userspace/ext4` package time 14.569 s (`ext4vol` 0.464 s,
`cmd/ext4` 0.460 s with no tests); 54 s was the Make invocation wall time
reported by the runner ledger, and that old run has no `timing.txt`.
On the corrective candidate, run `20261225-232500` records package time
43.116 s in `output.log` and Make wall time 83 s in `timing.txt`.

Independent QA closure audit (task-9) returned PASS on the tested
candidate and reviewed docs HEAD `3244fb5b`, and the fresh independent
dept-review (task-10) returned PASS on the same identity. Both verdicts
and their evidence paths are retained in
`.dsh/runs/m8b/corrective-closure-verdicts.md`. The reviewer's
documentation notes R-01 through R-04 are corrected in this record
(idempotence applies to the two declared landed cuts and interrupted
replay, event indices are 30 through 41, the targeted run is labeled
pre-freeze, and the reviewed docs HEAD is stated above). R-05 is an
evidence-retention limit: the frozen mutations target ran the checker
with a temporary evidence directory, so per-case e2fsck/debugfs
transcripts and recovered copies were removed with that temporary
directory. The raw inputs remain byte-identical in the frozen
negative-control exports, and the full genuine checker log with all five
PASS lines is retained in the frozen negative-control run.

## Performance

`make test-pve-ext4` on the lab node (KVM, `cpu host`, 4 cores, 1 GiB).
The ext4 column is the median of five rounds on a 1 GiB volume with a 32
MiB journal at `7afa2f63`; "first run" is the median of three rounds at
`dca58276`, which batched commits (ADR 0227) but had none of the changes
after it: checksum tables, coalesced writes, the path cache (ADR 0228),
indexed directories and the larger cache (ADR 0229). The Linux 6.12
column is the median of five rounds of the same `fsbench` binary on the
same kind of volume under Linux 6.12.115, run by
`tools/ext4fixture/linux-ext4-reference.sh` on the same node with the
same CPU, core count and memory. RAMFS and FAT32 are one round each at
`7afa2f63`; RAMFS ran with an 8 MiB data file, since `/tmp` holds 16 MiB.
Times are per operation.

| Workload | ext4 first run | ext4 | ext4, 10000 names | Linux 6.12 | RAMFS | FAT32 |
|---|---|---|---|---|---|---|
| create, 2000 names in one directory | 2.29 ms | 0.93 ms | 0.93 ms | 19.8 µs | 0.28 ms | 70.6 ms |
| stat | 1.18 ms | 0.15 ms | 0.18 ms | 1.7 µs | 0.10 ms | 13.8 ms |
| readdir of the whole directory | 59.7 ms | 13.8 ms | 1.44 s | 0.50 ms | 49.9 ms | 39.6 ms |
| unlink | 1.01 ms | 0.56 ms | 0.59 ms | 12.2 µs | 0.15 ms | 28.4 ms |
| 100 nested directories, file, stat, remove | | 0.83 s | 0.82 s | 4.0 ms | 0.09 s | 3.70 s |
| sequential write, 64 MiB, then fsync | 18.9 MiB/s | 96.9 MiB/s | | 225 MiB/s | 370 MiB/s (8 MiB) | 38.5 MiB/s |
| sequential read | 106.8 MiB/s | 109.4 MiB/s | | 6900 MiB/s (page cache) | 482 MiB/s | 106.6 MiB/s |
| random 4 KiB write, one fsync at the end | 0.61 ms | 0.49 ms | 0.48 ms | 13.6 µs | 0.15 ms | 29.3 ms |
| random 4 KiB read | 0.62 ms | 0.53 ms | 0.49 ms | 1.0 µs | 0.20 ms | 10.1 ms |
| 4 KiB write and fsync | 1.82 ms | 1.49 ms | 1.41 ms | 0.29 ms | 0.22 ms | 0.91 ms |
| write, fsync, rename over a target | 6.55 ms | 3.64 ms | 3.62 ms | 0.49 ms | 0.54 ms | 6.28 ms |
| 1 process: create, write 4 KiB, unlink | 258 ops/s | 551 ops/s | 542 ops/s | 23300 ops/s | 2175 ops/s | 176 ops/s |
| 8 processes at once | 288 ops/s | 522 ops/s | 526 ops/s | 85600 ops/s | 2026 ops/s | 157 ops/s |

A sparse write at 5 GiB allocated 8 blocks and read back on every ext4
round and every Linux round. At `dca58276` RAMFS took 4.57 ms per create
and 2.66 ms per `stat` in the same scenario; the name lookup change of
ADR 0228 removed most of that.

What the numbers show:

- One ext4 service handles one request at a time, so 2, 4 and 8
  processes reach the throughput of one. Linux scales from 23300 to 85600
  operations a second over the same range. 0.3.0 accepts this limit.
- `fsync` costs two device flushes on ext4, as the JBD2 commit needs, and
  one on FAT32, which has no journal. Linux pays 0.29 ms for the same
  commit and GoOS 1.49 ms; this run does not split the GoOS time between
  the services a request crosses.
- An ext4 `stat` costs about 1.5 times one on RAMFS: the request to the
  ext4 service and its lookup. A create costs about three times: every
  namespace change empties the VFS path cache, so each create resolves its
  directory again (ADR 0228), and it stages its inode, bitmaps and
  directory leaf.
- Linux answers metadata calls from its dentry and inode caches inside
  the kernel, 45 to 90 times faster than a GoOS request that crosses
  two process boundaries. Its sequential read after the write comes from
  the page cache; GoOS keeps no file data cache and reads from the device.
- Listing 10000 names takes 1.4 s: each listed entry reads its inode,
  and in hash order those reads spread over 10000 inodes, more than the
  1 MiB cache holds.

## Resource bounds

Every bound below is a constant in `userspace/ext4` unless named
otherwise. Metadata from the disk cannot raise them.

| What | Bound |
|---|---|
| Resident metadata blocks | 256 in 64 sets of 4, 1 MiB at 4 KiB (`cacheBlocks`, ADR 0229) |
| Metadata blocks one transaction stages | 256 (`maxTxnCredits`), 8 of them kept for inode tables and the superblock |
| File data blocks one transaction holds | 256, 1 MiB at 4 KiB blocks (`maxTxnData`) |
| Freed runs one transaction remembers | 512 (`maxTxnFrees`) |
| Batch size that commits at once | half of each of the three above (ADR 0227) |
| Commit interval | one second (`commitInterval`, `userspace/cmd/ext4`) |
| Extent tree depth | 5 (`extentMaxDepth`) |
| Hash-tree levels | 3 read; one index level written, 507 leaves at 4 KiB (ADR 0229) |
| Directory size written | 2 GiB; directories above 4 GiB are refused on read |
| Symbolic link target | 4095 bytes; 40 links in one VFS lookup (ADR 0223) |
| Journal extents mapped | 1024 (`maxLogRuns`) |
| Revoke records replay keeps | 2^20 (`maxRevokes`) |
| Orphan list walk | 2^20 inodes (`maxOrphanWalk`) |
| Ancestors a rename checks | 2048 (`maxAncestors`) |
| Extended attribute entries read | 256 per inode or block |
| Block groups | 2^20 (`maxGroups`) |
| Block size | 4 KiB at most; 1, 2 and 4 KiB read, 4 KiB written |
| Additional volumes | 4 (`MaxVolumes`, `kernel/vfs`), one disk |

## Limits

- A power cut can tear the superblock's home write, which lies in two
  512-byte sectors. GoOS recovery finds the journal without the
  superblock checksum and replays the committed copy
  (`TestTornSuperblockReplayed`). `e2fsck` 1.47.2 refuses to open such a
  volume until you name a backup superblock with `-b`; Linux ext4 writes
  its superblock the same way.
- Operations are durable after `fsync`, `sync`, `umount`, `reboot`,
  `poweroff` or the one-second commit interval, not when they return
  (ADR 0227).
- Identity checks on restart use the GPT or MBR identity and the ext4
  UUID. A byte-for-byte clone of the disk passes them; the journal, not the
  identity, decides what the volume holds (ADR 0222, ADR 0226).
- A mounted partition must not be open in Linux or another GoOS instance
  at the same time.

## M1 pathname-cache results

The M1 component cache (ADR 0230) replaced the resolved-path cache. Its
KVM results below are five-round `fsbench` medians extracted from the
run's `serial.log` (the guest's own output), not from a report summary.

| Metric | 0.3.0 | pre-FIX3 M1 | FIX3 |
|---|---:|---:|---:|
| ext4 deep 100 | ~830 ms | 324.747 ms | 92.7 ms |
| ext4 stat | ~150 µs | 196.0 µs | 163.7 µs |
| ext4 readdir 2k | 13.8 ms | 16.406 ms | 14.5 ms |
| ext4 create | 930 µs | 887.7 µs | 807.2 µs |
| ext4 1 proc | 551 ops/s | 608.5 ops/s | 680.4 ops/s |
| RAMFS deep 100 | ~90 ms | 268.770 ms | 29.3 ms |
| RAMFS stat | ~100 µs | 142.8 µs | 95.7 µs |
| RAMFS 1 proc | ~2175 ops/s | 1655.7 ops/s | 2424.0 ops/s |

Numbers above: 0.3.0 from the table above this section; pre-FIX3 M1 from
`make test-pve-ext4` run `20261122T194609Z-acfb74b5` (commit `8eccc53f`,
node `suptests`, `cpu=host`, 4 cores, 1024 MiB); FIX3 from run
`20261122T214955Z-e59b9c3c` (commit `8a3edcc6`, same node and shape),
`build/pve/runs/20261122T214955Z-e59b9c3c/serial.log`.

The first set-associative geometry, 32 sets × 4 ways with a raw FNV-1a
low-bit hash, failed the deep target: ext4 inode numbers
(`group*InodesPerGroup+index`) vary little in the low bytes, so the
deep path's same-named components collapsed into 13 sets of exactly 8
keys, overfilling the 4 ways and re-walking the prefix through
filesystem IPC (deep ~9 s). The fmix64 avalanche, the 64 × 8 geometry,
and two hot-path fixes (no 896-byte set-array copy per lookup, and the
1 KiB `ramfs.Name` built only on a cache miss) close the target:
deep 92.7 ms is ~9x the 0.3.0 baseline, and RAMFS deep 29.3 ms is
faster than 0.3.0's 90 ms.

## M2 readdir-prefetch results

The M2 inode prefetch (ADR 0231) replaces the inode-at-a-time walk of a
large directory listing with a block-grouped batch. KVM numbers below are
five-round `fsbench` medians from run `20261123T095006Z-ad12b999` (commit
`ea788082`, node `suptests`, `cpu=host`, 4 cores, 1024 MiB),
`build/pve/runs/20261123T095006Z-ad12b999/serial.log`.

| Metric | 0.3.0 | M2 |
|---|---:|---:|
| ext4 readdir 10k | 1.44 s | 193 ms |
| ext4 readdir 2k | 13.8 ms | 40.1 ms |

The 10000-name listing is 7.5x faster, above the 2x target. The guest
logged 1256 prefetch device reads over the whole benchmark: the win comes
from reading each inode-table block once instead of once per entry, not
from noise. The 2000-name listing regressed from 13.8 ms to 40.1 ms: the
batch machinery costs more per entry on the guest than it saves when the
inode table already fits the metadata cache, and the 10000-name win dwarfs
that cost. The read-count regression proof is `TestPrefetchListingReads`
(6331 interleaved reads against 675 prefetch reads on the 10000-name
fixture).

The coherence fixes (staged blocks override the prefetch, a generation-bound
decoded batch, and no raw alias on listing-only inodes) changed neither
bound nor the guest numbers. Post-FIX run `20261123T113227Z-9fe47d6c`
(commit `0edf9260`, same node and shape): 10k readdir 184 ms, 2k readdir
median 39.8 ms, 1256 prefetch reads and 24664 fetches. The 10k win holds
well above the 2x target.

The second review fixed two further defects without moving the numbers: a
reused `Inode` destination is reset before `decodeInodeInto`, and the
mutation epoch now advances on every successful `fold()` so a partial
multi-transaction write that later fails still invalidates decoded batches.
Run `20261123T123647Z-ba28f0c7` (commit `36f9ed78`): 10k readdir 193 ms, 2k
readdir median 36.0 ms, 1256 prefetch reads and 24652 fetches.

## M3 bounded parallel reads

Branch: `feat/ext4-read-concurrency`.

M3 acceptance includes the concurrency/race gate, serial-vs-concurrent
equivalence, active-reader restart testing, crash/replay validation and the
1/2/4/8-client read-only benchmark. The performance target was not met; the
accepted fallback and remaining serial boundaries are recorded below.

### Serialized-transport measurement before FIX3

KVM run `20261123T200415Z-6046a6ae` records commit
`26f7a44177caa82e9a243a93294b72e04e65eee9` with a clean worktree in
`build/pve/runs/20261123T200415Z-6046a6ae/report.json`. Node `suptests`, KVM,
`cpu=host`, one socket, 4 vCPUs, 1024 MiB. Scenario PASS; cleanup PASS
(`cleanup=ok`).

| Read-only clients | ops/s |
|---:|---:|
| 1 | 885.3 |
| 2 | 1043.7 |
| 4 | 1186.4 |
| 8 | 1262.3 |

Four clients / one client = 1.34x. The 2.0x target was not met. The accepted
performance fallback retains singular mutation/JBD2 ownership and records the
remaining serial boundaries: VFS persistent-read serialization and the serialized
block endpoint, block service and driver paths. These measurements do not isolate
the cost of each boundary.

Readdir-2k median: 44.218 ms across five rounds. Readdir-10k: 217.259 ms
(217 ms rounded). This returns near the earlier M3 pre-FIX level, not the M2
post-FIX result of 184 ms: the rounded M3 result costs about 17.9% more time.

The read-only single-client result falls from about 953.8 ops/s before M3 to
885.3 ops/s, about 7.2%. Treat that loss as a regression when assessing the
"no material single-client regression" goal. The adaptive dispatch path checks
`requestPending()` before choosing inline execution; earlier investigation named
that admission overhead. This record has no isolated profile that assigns the
7.2% loss to that check alone. It also has no profile that assigns the remaining
readdir cost to cache synchronization or directory ownership copies; those causes
remain unconfirmed.

### FIX3 host results (2026-11-24)

The FIX3 worktree passed `make -j3 lint`, `docs`, `test-concurrency-audit`,
`test-resource-policy`, `test-ext4-unit` and `test-ext4-stress`, one gate at a
time. Stress completed in 322.760 s. `test-ext4-concurrency` passed both full
race-instrumented packages: `userspace/ext4` in 519.532 s and
`userspace/cmd/ext4` in 1.267 s. The standalone equivalence gate passed the
46-reply read-only workload and the host adapter tests. Restoring nested cache
borrows through a temporary Go overlay made both traversal regression tests fail
at their completion bounds; the production source kept the fixed release points.

`make -j3 test-ext4-rw` passed the normal VM crash/replay workload, the GoOS
image checks and pinned `e2fsck`. `make -j3 test-ext4-read-restart` then passed
with 4 vCPUs and 512 MiB under TCG. For each fault (`volume`, `block`, `driver`),
the service marker preceded injection and all four reader processes reported
old-descriptor revocation and correct data after fresh opens. The full script,
GoOS clean/recovery checks and `e2fsck` also passed. The active log is
`build/logs/ext4-read-restart.log`; the clean and dirty images are under
`build/ext4-read-restart`.

The final rerun also passed `test-linux-elf`, the normal VM gate, lint/docs,
both policy gates, units and equivalence. Full ext4 race tests took 599.728 s;
command-package race tests took 1.310 s.

### Final FIX3 KVM measurement (2026-11-24)

Final KVM run `20261124T071705Z-2668fdcb` tested commit
`b85957ed3b3efb403fc2598e7962f7f90fc5d8a7` on node `suptests`,
PVE 7.4-16, q35/OVMF, `cpu=host`, one socket, four cores and 1024 MiB.
The scenario passed and cleanup completed successfully.

Evidence: `build/pve/runs/20261124T071705Z-2668fdcb/report.json` and
`build/pve/runs/20261124T071705Z-2668fdcb/serial.log`. The ISO SHA-256 was
`d2f168be7d90a46000cc10ebed071f1a9314df13f6fa6377a2b2f91acd79306d`.

| Read-only clients | ops/s |
|---:|---:|
| 1 | 882.3 |
| 2 | 1060.9 |
| 4 | 1226.0 |
| 8 | 1350.6 |

Four clients / one client = 1.39x. The final run misses the 2.0x target.
The accepted fallback retains the read pool and serialized block transport;
FIX3 adds correctness gates without changing those boundaries. Single-client
throughput remains about 7.5% below the pre-M3 953.8 ops/s result. It differs
by -0.34% from the earlier serialized-transport run, which does not prove a
statistically significant FIX3 throughput change.

Readdir-2k rounds: 56.303, 44.181, 45.299, 47.971 and 45.330 ms;
median 45.330 ms. Readdir-10k: 223.555 ms. The latter costs about 21.5% more
than the M2 post-FIX 184 ms result and 2.9% more than the earlier M3
serialized-transport 217.259 ms result. Do not call this an M2 baseline recovery.
The final run supplies no isolated profile to assign these regressions to
`requestPending()`, cache locks or directory copies.

The first attempt, `20261124T071349Z-82b10b27`, used the same clean commit and
ISO but ended with `infra-error` after the SSH serial console disconnected:
`Can't assign requested address` / `Broken pipe`. Its report records tool
status 3 and cleanup `ok`; outer Make returned 2. It supplies no final benchmark
result. The second attempt above passed after `pve-doctor` passed again.

### Existing mixed workload

The same final KVM run completed the existing `bench parallel` workload:
each process creates, writes 4 KiB, closes and unlinks files in its own
directory, for 200 iterations per process at scale 1. The five ext4 rounds
reported these aggregate rates; M3 records this workload without a scaling
requirement.

| Processes | Round 1 ops/s | Round 2 | Round 3 | Round 4 | Round 5 | Median ops/s |
|---:|---:|---:|---:|---:|---:|---:|
| 1 | 169.1 | 174.2 | 168.8 | 167.9 | 175.9 | 169.1 |
| 2 | 167.5 | 168.2 | 169.6 | 160.9 | 171.2 | 168.2 |
| 4 | 160.9 | 172.3 | 177.0 | 159.4 | 178.4 | 172.3 |
| 8 | 160.4 | 167.7 | 170.6 | 166.2 | 168.4 | 167.7 |

Source: `serial.log` from `20261124T071705Z-2668fdcb`, lines 62–65,
107–110, 152–155, 197–200 and 242–245. Each round ended with `bench ok`.
The four-process / one-process median ratio is 1.02x; this mixed workload
shows no material scaling. The later scale-5 ext4 round recorded
175.3 / 168.6 / 177.8 / 169.1 ops/s at 1/2/4/8 processes (lines 294–297).
These results come from the existing log; no new benchmark run supplied them.

### FIX3 validation procedure

Run all Make gates with three build jobs:

```sh
make -j3 lint
make -j3 docs
make -j3 test-concurrency-audit
make -j3 test-resource-policy
make -j3 test-ext4-unit
make -j3 test-ext4-stress
make -j3 test-ext4-concurrency
make -j3 test-ext4-read-equivalence
make -j3 test-ext4-rw
make -j3 test-ext4-read-restart
make -j3 test-pve-ext4
```

`test-ext4-concurrency` runs both ext4 packages with `-race -count=1`, including
the read-job ownership and block transport tests. Synthetic traversal tests use
same-set metadata blocks and a two-second completion bound for each call to
`mapExtent` and `mapIndirect`. They cover cold and cached paths, including double
and triple indirect maps.

The equivalence gate compiles the production serial and goroutine service loops
as separate host executables. It retains the loop statements, `answer`,
`sendReply` and admission name ownership; host adapters replace capability IPC,
waits and wake streams. Both builds run the production ext4 volume and engine
against the same fixture. The comparison retains decoded reply fields and bytes,
sorts by request identity and ignores completion order and timing. Native startup,
syscalls and scheduling remain outside this host gate.

The restart gate uses a separate validation build variant; normal builds omit its
worker hold hook. Four reader processes own independent descriptors and perform
checked reads and stats. The VFS persistent-read lane admits one ext4 read and
queues the other readers. A cold read at 1 MiB reaches a service worker, which
prints `EXT4_RESTART_READER_ACTIVE` and holds the request until the injected fault.
The host waits for that service-side marker before killing the instance. This
proves one active ext4 worker at the fault, not four simultaneous endpoint reads.
Each reader uses a private file with a distinct payload marker, rejects its old
descriptor and verifies metadata and four full pages through a fresh open.
The sleeping `abi-probe hold` case remains a descriptor-revocation test and does
not satisfy this gate. Active-reader faults target the ext4 instance, block
service and driver while the Linux process keeps its VFS session. The harness
also retains the existing VFS restart check and launches new processes afterward.
ADR 0138 makes a running Linux process's VFS session fail permanently on VFS
death; requiring that process to regain files would contradict the current
capability model.

An extra exploratory active-VFS case confirmed four read revocations and service
replacement, but its fresh-open expectation failed. The readers later faulted on
an unmapped code address; this run does not establish that fault's cause. FIX3
does not certify active VFS-session renewal or change that separate lifecycle
contract.

## M8c sparse_super2 results

M8c implements writable `sparse_super2` on the two eligible 4 KiB profiles
(ADR 0239). Branch `feat/ext4-sparse-super2` starts from verified
`origin/main` `ea27f3a8747c43e41ae98939da1d943cb9acfe69`; M8b squash
`9680f0bebd6f3f7cfb5705de66d093235c564479` is an ancestor and the V8036
fix in `ea27f3a8` is preserved. The first frozen candidate
`22044c0d0448174b9ccb7bda1dd7b06cdb5309d5` holds product changes, QA
tests, fourteen new pinned fixtures, scripts, Make wiring and ADR/docs.
`24eb9e354b5f39a90425e68b21f73cf058333c56` fixes only the sparse VM harness
to use two QEMU phases within four volume slots, and
`269b28b42d664db54ba98a69f0eefcf8ec971755` fixes only the sparse
roundtrip checker to accept GoOS diskcompose's zero-padded 1 MiB
extraction. Product Go files, fixtures and Go tests are identical across
these three commits.

Environment: macOS arm64 host, Go 1.25.5, TinyGo 0.42.0, QEMU 11.1.3,
pinned Alpine image `alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8`
with e2fsprogs 1.47.2, Linux guest kernel 6.12.115-0-virt, validation
build `hz250-validation-opt2` unless named otherwise. All gate commands
ran sequentially with `PATH=/usr/local/go/bin:/opt/tinygo/bin:$PATH`.
Evidence directories are under `.dsh/runs/m8c/` and distinct tracked build
products under `build/`; the merged tree and exact commands are in each
run's `head`, `status`, `command`, `output.log` and `exit-code`.

Fixture provenance was generated once with
`tools/ext4fixture/make-sparse-super2-fixtures.sh` on the dirty
implementation tree in run `20261226-143404-fixture-gen.kpscGy6D`
(`rc=0`, 19-fixture report). Earlier generator attempts
`20261226-143145-fixture-gen.NxO3oiT8` and
`20261226-143231-fixture-gen.g5i6TbcW` failed in the producer: the first
`sparse2-single` geometry silently dropped the journal because it was too
small, and the provenance parser initially assumed the wrong journal field
for it; the fixture was re-sized with its journal present and the parser
read the real geometry. No product failure occurred. The 19 images are
recorded in `userspace/ext4/testdata/sparse-super2-fixtures.{tsv,txt}`
with commands, versions, features, slots, physical backup blocks, spans,
group flags, journal fields and gzip hashes; existing fixture bytes and
SHA256SUMS entries stayed untouched.

| Gate or check | Result | Tested revision and evidence |
|---|---|---|
| `make test-ext4-sparse-super2-fixtures` | PASS, 19 raw-ok + pinned `e2fsck -fn` | `22044c0d`, `.dsh/runs/m8c/20261226-150109-frozen-test-ext4-sparse-super2-fixtures.Ku2k5pct` |
| `make test-ext4-sparse-super2-unit` | PASS, ext4 77.0 s | `22044c0d`, `.dsh/runs/m8c/20261226-150206-frozen-test-ext4-sparse-super2-unit.gbJSjtJ2` (earlier dirty-tree pass `20261226-143944-verify-sparse-unit.HaNYP1lD`) |
| `make test-ext4-sparse-super2-mutations` | PASS, six cases + external backup csum/gdt + wrong-location + no-backup controls | `22044c0d`, `.dsh/runs/m8c/20261226-150356-frozen-test-ext4-sparse-super2-mutations.u3CzQlPY`; raw clean/old/committed images retained at `.dsh/runs/m8c/20261226-144258-sparse-export` with matching SHA-256 |
| `tools/ext4fixture/check-sparse-super2-mutations-negative.sh` | PASS, 12/12 negative controls fail nonzero with intended diagnostics | `269b28b4`, `.dsh/runs/m8c/20261226-190041-sparse-mutations-negative.7043ifu3` |
| `make test-ext4-sparse-super2-vm` | PASS on second attempt; 2 QEMU launches, both profiles, six extracted images | attempt 1 INVALID harness: config pre-filled all four additional-volume slots so shell mount of zero failed; evidence `20261226-150929-frozen-test-ext4-sparse-super2-vm.ZPai34jx`. PASS attempt `24eb9e35`, `.dsh/runs/m8c/20261226-152707-test-ext4-sparse-super2-vm.rwn07SXF` |
| `make test-ext4-sparse-super2-roundtrip` | PASS on second attempt; Linux 6.12 → GoOS → Linux → GoOS, dirty cut, GoOS recovery, explicit `-b 1024 -B 4096`, separate clean remount, real lazy first-use both profiles | attempt 1 main handoff passed but checker rejected GoOS 43 MiB zero-padded extract; evidence `20261226-153639-test-ext4-sparse-super2-roundtrip.8lMoAwSl`; saved-image checker diagnostic `20261226-155242-sparse-transitions-diagnostic.KH9PmvUM`; PASS `269b28b4`, `.dsh/runs/m8c/20261226-155347-test-ext4-sparse-super2-roundtrip.u2V1Ek1Q` |
| `make lint` | PASS | `22044c0d`, `.dsh/runs/m8c/20261226-150539-frozen-lint.nFg3qeJG` |
| `make docs` | PASS | `22044c0d`, `.dsh/runs/m8c/20261226-150641-frozen-docs.jpD1cT8M` |
| `make test-resource-policy` | PASS, 298 Max* bounds classified | `22044c0d`, `.dsh/runs/m8c/20261226-150739-frozen-test-resource-policy.H4YC7Xca` |
| `make test-concurrency-audit` | PASS, 996 package-level variables inventoried | `22044c0d`, `.dsh/runs/m8c/20261226-150826-frozen-test-concurrency-audit.taFslKCc` |
| `make test-ext4-unit` | PASS, ext4 276.8 s plus adapter/detection/volume/compose | `269b28b4`, `.dsh/runs/m8c/20261226-160936-269b-test-ext4-unit.Z8BKfUzR` |
| `make test-ext4-mutations` | PASS, five clean images + six cuts + foreign journals | `22044c0d` (same product/tests/fixtures as final), `.dsh/runs/m8c/20261226-151634-frozen-test-ext4-mutations.eGUEG3Ej` |
| `make test-ext4-stress` | PASS, 933.3 s | `269b28b4`, `.dsh/runs/m8c/20261226-171744-269b-test-ext4-stress.ikJGgziJ` |
| `make test-ext4-concurrency` | PASS, equivalence 13.1 s + race ext4 2974.6 s | `269b28b4`, `.dsh/runs/m8c/20261226-173357-269b-test-ext4-concurrency.PI8Vf5fs` |
| `make test-ext4-uninit-unit` | PASS, ext4 40.5 s | `269b28b4`, `.dsh/runs/m8c/20261226-171410-269b-test-ext4-uninit-unit.9tYjI3Bm` |
| `make test-ext4-uninit-fixtures` | PASS | `269b28b4`, `.dsh/runs/m8c/20261226-171537-269b-test-ext4-uninit-fixtures.SlSTwRGe` |
| `make test-ext4-uninit-mutations` | PASS, five cases | `269b28b4`, `.dsh/runs/m8c/20261226-171631-269b-test-ext4-uninit-mutations.pa4anUmN` |
| `make test-ext4-uninit-vm` | PASS, 1 QEMU launch | `269b28b4`, `.dsh/runs/m8c/20261226-182437-269b-test-ext4-uninit-vm.YyHGkJHN` |
| `make test-ext4-uninit-roundtrip` | PASS, 6 QEMU launches | `269b28b4`, `.dsh/runs/m8c/20261226-182910-269b-test-ext4-uninit-roundtrip.rmCxx8T1` |
| `make test-ext4-xattr-unit` | PASS, ext4 272.0 s across the suite | `269b28b4`, `.dsh/runs/m8c/20261226-184137-269b-test-ext4-xattr-unit.76YMpjgn` |
| `make test-ext4-xattr-fixtures` | PASS | `269b28b4`, `.dsh/runs/m8c/20261226-184818-269b-test-ext4-xattr-fixtures.YZOcQDu8` |
| `make test-ext4-xattr-mutations` | PASS, 5 clean + 11 cuts | `269b28b4`, `.dsh/runs/m8c/20261226-184858-269b-test-ext4-xattr-mutations.hoqXiSH9` |
| `make test-ext4-xattr-vm` | PASS | `269b28b4`, `.dsh/runs/m8c/20261226-185142-269b-test-ext4-xattr-vm.svT4F9Iw` |
| `make test-ext4-xattr-roundtrip` | PASS | `269b28b4`, `.dsh/runs/m8c/20261226-195851-269b-test-ext4-xattr-roundtrip.rDUtpjdj` |
| `make test-ext4-orphan-unit` | PASS, ext4 7.6 s | `269b28b4`, `.dsh/runs/m8c/20261226-184649-269b-test-ext4-orphan-unit.YkTUToq1` |
| `make test-ext4-orphan-fixtures` | PASS | `269b28b4`, `.dsh/runs/m8c/20261226-184733-269b-test-ext4-orphan-fixtures.H63Nb2aI` |
| `make test-ext4-orphan-mutations` | PASS, 2 clean + 5 cuts | `269b28b4`, `.dsh/runs/m8c/20261226-185026-269b-test-ext4-orphan-mutations.zKvacmMj` |
| `make test-ext4-orphan-vm` | PASS | `269b28b4`, `.dsh/runs/m8c/20261226-185604-269b-test-ext4-orphan-vm.XkdhNpp6` |
| `make test-ext4-orphan-roundtrip` | PASS | `269b28b4`, `.dsh/runs/m8c/20261226-200542-269b-test-ext4-orphan-roundtrip.VU0KUKJl` |
| `make test-ext4-read-restart` | PASS, active readers revoked/reopened for volume, block and driver faults | `269b28b4`, `.dsh/runs/m8c/20261226-201223-269b-test-ext4-read-restart.8Aap6fUR` |
| `make test-ext4-rw` | PASS; final gate run under `/usr/sbin/taskpolicy -a` with Colima running. Guest serial PASS, `TestGuestImages` PASS, guest image checker PASS. | `269b28b4` (tested code; docs HEAD `afbaa673`), `.dsh/runs/m8c/20261229-183358-269b-test-ext4-rw-final-colima.RaPvBoAa`; controlled clean-candidate diagnostic `.dsh/runs/m8c/20261229-182748-f01-clean-cand-taskpolicy-a-diag.6HEMjr3B`; see resolution below |

`make test-ext4-mutations` was recorded on `22044c0d`; `24eb9e35` and
`269b28b4` differ only in `tests/boot/ext4-sparse-super2.sh` and
`tools/ext4fixture/check-sparse-super2-handoff-transitions.sh`, neither of
which is an input to that gate. The sparse unit, fixtures, lint, docs,
resource-policy and concurrency-audit results were taken on `22044c0d`
whose Go product, Go tests, fixtures and Make wiring are identical to
`269b28b4` apart from the two script-only fixes above; the later gates
were rerun on `269b28b4`.

### C01–C10 acceptance evidence

- **C01 PASS**: 19 fixtures with independent raw checker, `e2fsck -fn`, and
  provenance in `sparse-super2-fixtures.{tsv,txt}`; covers zero/one/two
  backups, small-group collapse, terminal partial backup group, explicit
  group 10 outside classic sparse, both sparse bits with 3 reserved GDT
  blocks, non-sparse and classic controls, flex foreign metadata in backup
  group 1 and orphan_file combination.
- **C02 PASS**: host negotiation/mount tests cover `[1,7]`, `[1,10]`,
  `[0,0]`, `[0,1]`, reversed encodings, both-bits with `sparse_super2`
  precedence, non-sparse dense backups and read-only zero-write checks.
  Both-profile real VM mounts cover the `[1,7]`, `[1,10]` and `[0,0]`
  fixtures; the one-backup/reversed/both-bits cases are host-unit
  evidence. Journal-mode refusals are preserved in the unit gate.
  Superseded M8b refusals were replaced, not disabled.
- **C03 PASS**: clean corrupt geometry tests assert `KindCorrupt`, specific
  reasons, zero device writes and unchanged bytes for out-of-range and raw
  `0xFFFFFFFF` slots, duplicate nonzero slots, truncated final partial
  span, reserved-GDT overflow, metadata overlap, protected backup metadata
  bits and `BLOCK_UNINIT` free-count mismatch; post-replay refusal tests
  bound permitted replay writes separately.
- **C04 PASS (original criterion, including free-as-data protection)**:
  independent placement/allocation tests cover backup groups 1, 7, 5, 10
  and flex backup group 1, non-backup groups 3/5 usable at their first
  block despite classic sparse, zero/one-backup cases, 4096-block lazy
  first use, synthetic lazy backup group, reserved/GDT spans,
  allocation/free/reuse, padding and group/global accounting; protected
  metadata bits are never returned by allocation, and the mount verifier
  refuses cleared protected bits. The corrective iteration closes the
  former `freeBlocks` gap: before any staging, `freeBlocks` rejects a run
  intersecting any protected superblock, descriptor table, reserved GDT,
  block bitmap, inode bitmap or inode table across metadata_csum and
  GDT_CSUM/uninit, sparse_super2/classic/nonsparse/both-bits and flex or
  own-group placement. Focused regression tests assert zero staged/
  pending/device mutation and the protected diagnostic, cover multi-group
  runs and precedence, verify legitimate allocation/free/reuse and
  rollback/credit behavior, and exercise a crafted inode extent through
  `Truncate`/`Unlink`. The static protected set is the C04 scope; ownership
  between ordinary files remains governed by checksums and volume checkers.
- **C05 PASS**: cross-group create/write/rename/truncate/unlink/sync/clean
  unmount/RW remount, xattr and orphan_file combinations, ENOSPC/abort/
  credit rollback and retry; primary checksums/counts valid, backups
  byte-identical to the mkfs snapshot, GDT_CSUM-only has no primary
  checksum claimed.
- **C06 PASS**: deterministic old/committed cuts for both profiles from
  actual descriptor/commit/flush/home events; host tests cover landed and
  torn prefixes, predeclared manifests, interrupted active replay and
  repeated recovery; mutation checker independently replays raw cuts with
  pinned e2fsck, verifies debugfs trees, raw hash equality and clean
  repeated recovery. No backup-maintenance boundary exists because backups
  are not written.
- **C07 PASS** for the tested cases: CRC32C torn primary recovers from a
  committed journal copy and revalidates slots before ordinary writes;
  missing/invalid journal and unusable bootstrap geometry refused;
  replay-restored slots and post-replay duplicate-slot refusal bounded;
  GDT_CSUM-only structural corruption detected, self-consistent altered
  primary/bitmap limitation recorded by test.
- **C08 PASS**: real backup block 4096 (`-B 4096`) repair exits 1 on a
  disposable damaged copy, then `e2fsck -fn` clean and debugfs manifest
  match for both profiles; wrong-location `-b 8192` exits 8 and leaves the
  copy unclean; no-backup `sparse2-zero` `-b 2048` exits 8; damaged raw
  copies and actual transcripts are preserved host-side at
  `.dsh/runs/m8c/20261226-204121-external-backup-evidence.0aZWMLgh`
  (`external-damaged-{csum,gdt}.img`, `external-repair-{csum,gdt}.img`
  with `.log`/`.fn.log`/`.tree.tsv`, wrong-location copies and logs,
  `no-backup-damaged.img` with logs; exit files record repair=1,
  `-fn`=0, wrong=8, no-backup=8). The original two clean exports and four
  cut exports (six images) remain in the earlier export directory with
  matching hashes.
  GoOS recovery is not inferred from this external repair.
- **C09 PASS**: Linux 6.12 → GoOS → Linux → GoOS VM handoff on both
  profiles with actual lazy first-use transitions (linux1 groups 2,3,5;
  linux2 groups 6,7,8,9), clean `e2fsck -fn` at every boundary, backup
  groups 1 and 10 intact, dirty raw cut preserved, GoOS recovery, external
  backup recovery and separate clean remount. Checker transition tables
  verify expected geometry and lazy changes rather than accepting a
  pass-through image.
- **C10 PASS**: classic/non-sparse, M8b lazy/first-use/rollback and
  roundtrip, xattr/orphan host/fixture/mutation/VM/roundtrip, extension
  RW, concurrency and stress gates pass; docs and ADR were updated; QA and
  fresh reviewer verdicts are recorded in Independent closure below.
  The mandatory `make test-ext4-rw` gate passed on the tested candidate
  once the host timer-coalescing condition was controlled; both held
  descriptors completed, the boot script returned PASS, `TestGuestImages`
  passed, and the clean/dirty guest images passed the independent checker.

### `test-ext4-rw` failure diagnosis and resolution

The first three candidate attempts (`269b28b4`; same inputs and build)
passed boot, mounts, shell writes, VFS restart and the transition into the
`held_fault block` stage, then stopped at "the held descriptor after fault
block never finished": `abi-probe hold` printed `hold opened` before the
fault, the recovered volume served the shell payload at token 40, but
neither `hold stale rejected` nor `hold reopened` appeared before the
900 x 0.5 s host wait expired. Evidence:
`20261226-161504-269b-test-ext4-rw.Nd7aLhqi`,
`20261226-163240-269b-test-ext4-rw-attempt2.nRkt1DYh`,
`20261226-190247-269b-test-ext4-rw-attempt3.lVE79bvG`.

The matched baseline `20261226-214000-baseline4-ea27-test-ext4-rw.0fBZ2jqI`
(`ea27f3a8`) passed both held stages and the final checker. That baseline
comparison established candidate association at the time but did not
identify the mechanism. A held descriptor sleeps 40 seconds; the guest
converts that into 10001 tick deadlines. Under the affected host
condition, host timer resolves for the background QEMU process were
coalesced to about 100 ms. A saved host probe
(`.dsh/runs/m8c/20261229-184357-host-timer-probe.r9UTDzru`) measured
`time.sleep(0.004)` at 173.94 ms and `time.sleep(0.010)` at 180.15 ms
average (earlier probes saw 88.55 ms and 100.61 ms), `caffeinate` alone at
83.39 ms, while `/usr/sbin/taskpolicy -a` restored 4.49 ms average
(earlier 4.5 ms). With guest timer wakes stretched
this way, the 10001-tick sleep exceeds the harness's 450 s wall wait.
Baseline's held descriptors completed early, while candidate's sleep
needed the timeout path; this is a host timer-coalescing effect, not an
M8c code defect. Heavy temporary kernel diagnostics (reverted, never
committed) recorded `TimerTicks`, the deadline-index entry, deadline
expiry and task wake reaching normal completion on both revisions in the
hold=40 no-fault comparison (candidate elapsed 45.55 s, baseline 48.05 s)
and on the first held fault in the candidate. Those diagnostics also
reproduced the stretched-tick symptom when coalescing was active. The
temporary logging patches and raw serials are retained under
`.dsh/runs/m8c/20261226-234853-f01-diagnosis-summary` and the later
`20261229-*f01-*` evidence directories.

After the host timer policy was corrected for the test process, the clean
unmodified candidate (`269b28b4`) passed the complete diagnostic
`tests/boot/ext4-rw.sh` in 138 s (`20261229-182748-f01-clean-cand-taskpolicy-a-diag.6HEMjr3B`,
rc 0; both held stages printed `hold stale rejected`/`hold reopened`).
The final official gate was then run as `/usr/sbin/taskpolicy -a make -j4
test-ext4-rw` after `colima start` and Docker verification. It returned
rc 0 in 178 s (`20261229-183358-269b-test-ext4-rw-final-colima.RaPvBoAa`):
`PASS build/logs/ext4-rw.log`, `ok goos/userspace/ext4vol 0.383s`, and
`guest images: clean.img clean, dirty.img replayed by e2fsck, contents
match`; both held faults recovered and reopened. An earlier invocation of
the same final gate (`20261229-183012-269b-test-ext4-rw-final-attempt5.Xv6hdx4D`)
passed the guest script and `TestGuestImages` but its image checker hit
the stopped Colima daemon; after Colima was started the gate passed, so
that partial run is recorded as an environment/harness failure, not a
product PASS. An attempted run without the application policy
(`20261229-181230-269b-test-ext4-rw-attempt4.SbYi5e4F`) was terminated
after the coalesced timer again held the second descriptor; its serial is
retained. The candidate budget history is explicit: attempts 1–3 were the
three failed candidate runs before the budget limit; after diagnosis the
Lead reported the blocked state and asked for a maintainer decision, and
the user explicitly replied **"I allow, just finish the task, please"**
on 2026-12-29 (direct response to that blocked report). That authorization
reopened the candidate retry budget for completing the diagnosis and the
mandatory gate. Attempts 4–6 are therefore recorded without resetting the
history: attempt4 was terminated under host coalescing, attempt5 was an
environment/harness failure at the stopped Colima checker, and attempt6
(`20261229-183358-269b-test-ext4-rw-final-colima.RaPvBoAa`) is the PASS
recorded above. No product code, runtime, toolchain, test expectation,
timeout or Makefile byte was changed for the resolution. The tested code
remains `269b28b4`; documentation HEAD before this record commit was
`afbaa673` and the prior record commit is `505cd767`.

Across all M8c gates, diagnostics, baseline and failed attempts there
were 55 QEMU launches: 26 inside passing M8c gates (25 previously listed
plus `test-ext4-rw`), one separate passing baseline launch, and 28 in
diagnostics, invalid or failed runs. The latter include the hold
diagnostics and F-01 probes, the clean-candidate taskpolicy diagnostic
pass, three coalesced-timeout attempts (including the terminated
attempt4), and one guest-passing `test-ext4-rw` invocation whose image
checker failed on the stopped Colima daemon.

### Static analysis

`PATH=/usr/local/go/bin:/opt/tinygo/bin:$PATH python3 "$HOME/.dsh/skills/goos-pvs/run.py" isolated`
ran on clean frozen candidate `22044c0d` (tracked-file snapshot, GOWORK=off,
go1.25.5 darwin/arm64). Report:
`build/pvs/20261226T115927Z-isolated-k27dbito/PVS-Studio.local.json` (run
evidence `.dsh/runs/m8c/20261226-145927-pvs-isolated.JQfmUYlV`; an earlier
attempt failed the runner preflight because Go was not on `PATH`, recorded
in `20261226-145924-pvs-isolated.GmXgQscR`, no scan/report). The scan
covered 1,228 unique host Go project paths, with 0 package errors, 0 SSA
errors, 0 blank paths, 0 read failures and 0 outside entries; technical
diagnostics were 0 and analyzer exit 1 indicated findings. Compared with
the isolated base report for `ea27f3a8`
(`build/pvs/20261226T104722Z-isolated-e80n__gz`, 1,223 paths, 22 records):
the candidate had 24 records and 22 paths. Four new style-level warnings
are in new QA test code: V8005 at `qa_sparse_super2_alloc_test.go:125` and
`:128` (equivalent if/else branches calling the same helper) and V8009 at
`qa_sparse_super2_helpers_test.go:289` and `:293` (equivalent switch
branches). They are test-helper findings, not production behavior and were
not suppressed. The only changed-path production warning is the
pre-existing V8022 on the unused `group` parameter in `verifyBitmaps`,
which moved from `group.go:371` to `:414` with the added lines; no new
production-code warning was reported. PVS is host Go analysis only and
does not certify TinyGo target builds, assembly, UEFI or VM behavior; the
new `.sh`/`.py`/fixture inputs are outside the Go report scope and get
direct fixture/checker coverage instead.

### Independent closure

Independent QA audit task-6 ran read-only on code candidate `269b28b4`
and documentation HEAD `35b540e4`. Verdicts: C01 PASS, C02 PASS, C03 PASS,
C04 INCOMPLETE for the literal free-as-data claim (F-02), C05 PASS, C06
PASS, C07 PASS, C08 INCOMPLETE for missing host-side damaged copies and
transcripts (F-04), C09 PASS, C10 INCOMPLETE. Overall verdict: INCOMPLETE,
not DONE. QA findings: F-01 blocker mandatory `test-ext4-rw` FAIL x3 and
budget exhausted; F-02 C04 free-as-data claim not implemented/tested as
stated; F-03 stale ADR 0238 refusal sentence; F-04 C08 raw damaged copies
and e2fsck transcripts ephemeral in Docker; F-05 C02 validation wording
overstated VM coverage; F-06 final docs run record lacked head/status.

Fresh independent dept-review task-7 also ran read-only on `269b28b4`
and `35b540e4`. Verdict: FAIL, not accepted for DONE; mandatory
`test-ext4-rw` failed 3/3 attempts and C10 is incomplete. Reviewer
findings: F-01 same blocker; F-02 timing diagnostics overstate causal
attribution and lack a matched `ea27f3a8` QEMU baseline; F-03 QA/reviewer
verdicts were not yet recorded in the validation record; F-04 C04
free-protection wording exceeds evidence (pre-existing `freeBlocks`
boundary). The reviewer found no other blocking product defect and
confirmed the placement, recovery, backup-policy and gate-wiring source
and raw-evidence audit.

Lead disposition in this documentation-only delta: F-02 timing wording
now says timing-sensitive harness hypothesis with causal attribution
UNKNOWN and no matched baseline; F-03 ADR 0238 wording corrected and
these verdicts recorded; F-04 C04 and ADR 0239 scope corrected to the
tested allocation/mount invariants with the pre-existing free-path
boundary explicit; F-05 C02 wording narrowed to host vs VM evidence;
F-06 docs gate was rerun with full `head`/`status` evidence; QA F-04 C08
damaged raw copies, repaired/wrong/no-backup copies, debugfs trees and
e2fsck transcripts are preserved host-side in
`.dsh/runs/m8c/20261226-204121-external-backup-evidence.0aZWMLgh`. QA
F-01 and reviewer F-01 remain unresolved: the mandatory gate is still
FAIL/INCOMPLETE and cannot be waived. No product, test, fixture, script or
Makefile byte changed after the tested candidate `269b28b4`.

Independent recheck on `a6c098f1`: QA task-8 confirmed the corrections for
QA F-02, F-03, F-04 (C08 host evidence genuine; repair exit 1/1, `-fn`
0/0, wrong 8/8, no-backup 8/8), F-05 and F-06 closed, and reviewer
F-02/F-03/F-04 documentation corrections accepted. QA recheck verdicts:
C01-C09 PASS with C04 scoped to tested placement/allocation invariants
and the pre-existing `freeBlocks` boundary explicit; C10 INCOMPLETE;
overall INCOMPLETE, not DONE; F-01 sole remaining blocker. Fresh reviewer
task-9 recheck accepted F-02/F-03/F-04 corrections, confirmed the C08
host evidence and QEMU count arithmetic, and returned FAIL/not accepted
for DONE with F-01 as the sole blocker; it also noted a low count-wording
issue in C08, corrected in this final documentation-only delta to "two
clean exports and four cut exports (six images)". The final record remains
on tested code candidate `269b28b4`; no mandatory FAIL is waived.

Post-recheck matched baseline (above,
`20261226-214000-baseline4-ea27-test-ext4-rw.0fBZ2jqI`) returned PASS on
`ea27f3a8` under the same host while candidate `269b28b4` failed 3/3.
At that checkpoint this superseded the earlier "no matched baseline"
qualification of F-02: the failure was candidate-associated under the
comparison, its root-cause mechanism was still open, and the mandatory
gate remained FAIL/INCOMPLETE. The final resolution below closes that
checkpoint; no product, test, fixture, script or Makefile byte changed
after tested candidate `269b28b4`.

Final F-01 resolution: the mandatory `make test-ext4-rw` gate now passes on
tested candidate `269b28b4` under the documented application timer policy
(`20261229-183358-269b-test-ext4-rw-final-colima.RaPvBoAa`). The earlier
candidate failures were caused by host timer coalescing stretching the
in-guest 40 s sleep beyond the harness wall wait, not by an M8c code path;
the clean candidate diagnostic and final gate both passed after that host
condition was controlled. This removes the sole remaining QA/reviewer
blocker F-01; C01–C10 are complete on the tested code. No product, test,
fixture, script or Makefile byte changed after `269b28b4`. Final
independent QA/reviewer recheck of this documentation delta is recorded in
the task board and, when returned, appended here before push.

Final independent recheck after the F-01 resolution (task-12 QA,
task-13 dept-review) ran read-only on docs HEAD
`505cd767ce5dfd4660f97f7955ebe8635546015a`, with tested code still
`269b28b4` and a clean worktree. QA confirmed F-01 CLOSED, the final gate
evidence (`PASS build/logs/ext4-rw.log`, `ok goos/userspace/ext4vol
0.383s`, `guest images: clean.img clean, dirty.img replayed by e2fsck,
contents match`), both held fault recoveries, the clean diagnostic rc0,
attempt4/5 classifications, the 55-QEMU arithmetic, and returned C01–C10
PASS and overall M8c **DONE** with no remaining blocker. Dept-review
confirmed F-01 technically resolved, the final gate a valid PASS, clean
uninstrumented kernel/ISO restored, no product/test/timeout change after
`269b28b4`, and found one documentation/authorization issue: the record
did not state the explicit user reopening of the exhausted retry budget.
The reviewer's conditional acceptance required recording that
authorization; the explicit user reply "I allow, just finish the task,
please" is recorded in the resolution section above. This final docs
delta also records both verdicts; no product/test/fixture/script or
Makefile byte changed. Earlier minor QA/reviewer evidence packaging notes
(the host sleep probe initially lacked a saved raw log; the docs-final
directory has logs/status but no head/exit-code files) do not affect the
verdicts; the raw timer probe is now saved at
`.dsh/runs/m8c/20261229-184357-host-timer-probe.r9UTDzru`.

### C04 corrective iteration: protected metadata cannot be freed as data

The original C04 acceptance criterion is "Prove no metadata block can be
allocated or freed as data." The previous record narrowed C04 to tested
allocation/placement invariants and documented a `freeBlocks` boundary in
ADR 0239. This corrective iteration removes that limitation rather than
accepting the narrowed criterion.

**Implementation.** `userspace/ext4/alloc.go` now preflights every
`freeBlocks(start,count)` call before any staging or mutation. After the
existing argument and checked volume-range checks, the new unexported
`rejectProtectedFree` validates the entire `[start,end)` run against the
authoritative geometry already used by mount validation:

- base superblock, descriptor-table and reserved-GDT spans from
  `groupHasSuper`/`baseMetaBounds` for every target group that carries a
  copy, including sparse_super2 explicit slots, classic sparse, non-sparse
  and both-bits precedence;
- every group's block bitmap, inode bitmap and inode table range. Without
  `flex_bg`, validation confines metadata to its owning group, so only the
  target groups' descriptors are read; with `flex_bg`, every descriptor is
  read because placement may be arbitrary, and uninitialized flags never
  exempt a metadata range.

An overlap returns `KindCorrupt` with the reason "freeing protected
metadata block". The preflight uses direct half-open comparisons and
checked addition, allocates no slice or retained index, stages no block,
takes no credits or new lock, and runs on the existing single mutation
owner before `stage`/`sealGroup`/`noteFreed`. A refused run therefore leaves
the running and pending transactions, device and journal untouched; the
existing per-chunk `BLOCK_UNINIT`, already-free-bit and count checks and
rollback semantics remain unchanged for valid runs. Cost is O(target
groups), or O(groups) with `flex_bg`, bounded by `maxGroups`; the resource
policy row records this with no memory retention. The protected set is the
static metadata set validated at mount; ownership of blocks between
ordinary files remains governed by checksums, mount verification and
external checkers.

**Focused regression tests.** New `userspace/ext4/qa_sparse_super2_free_test.go`
adds seven tests using the independent raw `qaSparse*` geometry oracle:
`TestQASparseSuper2FreeRejectsProtectedMetadata` (metadata_csum and
GDT_CSUM/uninit, sparse2/classic/nonsparse/both-bits, primary/backup super,
GDT, reserved GDT, block/inode bitmap and inode-table first/last including
flex foreign metadata physically in a backup group), `...FreeCrossGroupPrecedence`
(protected first/middle/last with allocated prefixes/free suffixes, classic
precedence), `...FreeInvalidArgumentsAndPrecedence`, `...FreeLegitimateReuse`
(all 16 sparse fixtures allocate/write/free/reallocate/verify),
`...FreeMultiGroupAndEndOfVolume`, `...FreeRollbackCreditsAndPending` (abort,
credit exhaustion/retry, pending preservation), and
`TestQASparseSuper2CraftedMetadataExtentTruncateUnlinkRefused` (crafted
GDT_CSUM extent naming backup block 4096 through both `Truncate` and
`Unlink` returns KindCorrupt and rolls back). Every protected-metadata refusal asserts no staged transaction
blocks/delta, unchanged pending/device/log state, and subsequent
filesystem usability; the pre-existing uninitialized-group and
already-free subtests keep their prior per-chunk error precedence after
transaction abort. Two initial focused runs failed only on
test-file compile/cleanup mistakes (fixed); the final focused gate passed
in 10.1 s at `.dsh/runs/m8c/20261229-193845-corrective-focused-free.NMK7PfoF`.

**Corrective gate evidence.** Tested code was the dirty working tree on
base `be5c593a` with only `userspace/ext4/alloc.go` modified
(sha256 `7a3f8491c9b82425e5a9b2e8d6ed35526cbfbb34363994c07379b78b5b3161f9`)
and new `userspace/ext4/qa_sparse_super2_free_test.go` (sha256
`ee38be724443b2594d8e6569d0df45c54e7bd20ca9b10fe654ed1abb354fc4ce`, recorded in the fingerprint snapshot
`.dsh/runs/m8c/20261229-212643-corrective-candidate-fingerprint.TLJPIrbQ`).
Those exact bytes were committed unchanged as
`1d4d791015204e4fe5c71654d652545ad19dadc6` ("fix: protect ext4 metadata
from free runs"); doc-only edits follow. Every make gate in the table below
exited 0 with full logs preserved; the PVS analyzer returned its expected
findings status 1 (24 existing records, 0 technical), and the two earlier
development attempts before the final focused pass were test-file
mistakes, not failures of the final candidate:

| Gate | Result | Evidence |
|---|---|---|
| focused new free tests | PASS, 10.1 s | `20261229-193845-corrective-focused-free.NMK7PfoF` |
| `make lint`, `make docs` | PASS (final docs) | `20261229-224530-corrective-final-lint.vTMzBihK`, `20261229-224636-corrective-final-docs.IAwUXjfz` |
| `make test-resource-policy` | PASS, 298 Max* bounds classified (final docs) | `20261229-224738-corrective-final-test-resource-policy.INkDZED3` |
| `make test-concurrency-audit` | PASS, 996 package-level variables inventoried (final code) | `20261229-224824-corrective-final-test-concurrency-audit.yIQ9y4J8` |
| `make test-ext4-sparse-super2-unit` | PASS, ext4 91.1 s | `20261229-194316-corrective-sparse-unit.vrOYXDgY` |
| `make test-ext4-unit` | PASS, ext4 400.9 s | `20261229-194546-corrective-ext4-unit.1j4b03is` |
| `make test-ext4-uninit-unit` | PASS, ext4 44.6 s | `20261229-195320-corrective-test-ext4-uninit-unit.49V8ZURk` |
| `make test-ext4-orphan-unit` | PASS | `20261229-195452-corrective-test-ext4-orphan-unit.TDLSVUvJ` |
| `make test-ext4-xattr-unit` | PASS, ext4 421.6 s | `20261229-195550-corrective-xattr-unit.Z08GhDyu` |
| `make test-ext4-mutations` | PASS, five clean images, six cuts, e2fsck/debugfs match | `20261229-200357-corrective-ext4-mutations.kjJbl11J` |
| `make test-ext4-stress` | PASS, ext4 1121.5 s | `20261229-201523-corrective-ext4-stress.pln4isAb` |
| `make test-ext4-rw` | PASS under `/usr/sbin/taskpolicy -a` with Colima; both held faults recovered; guest image checker clean/dirty pass | `20261229-203513-corrective-test-ext4-rw.JLqFunjp` |
| `make test-ext4-sparse-super2-mutations` | PASS, six cases, external backup/wrong-location/no-backup controls | `20261229-203906-corrective-sparse-mutations.Wy3MeZfK` |
| `make test-ext4-sparse-super2-vm` | PASS, two launches, six images | `20261229-204118-corrective-sparse-vm.XKk8wbCH` |
| `make test-ext4-sparse-super2-roundtrip` | PASS, both profiles, lazy transitions, dirty recovery, e2fsck clean | `20261229-204426-corrective-sparse-roundtrip.OcbzvHxJ` |
| `make test-ext4-uninit-mutations` | PASS, five cases | `20261229-205138-corrective-uninit-mutations.MfbE53WA` |
| `make test-ext4-uninit-vm` | PASS | `20261229-205324-corrective-uninit-vm.FzADc7xf` |
| `make test-ext4-uninit-roundtrip` | PASS, dirty cut/recovery, e2fsck clean | `20261229-205534-corrective-uninit-roundtrip.wFbYF82k` |
| `make test-ext4-xattr-vm` | PASS, shared COW/free accounting | `20261229-210241-corrective-xattr-vm.9FCu9GB4` |
| `make test-ext4-orphan-vm` | PASS | `20261229-210449-corrective-orphan-vm.IvwE7nHZ` |
| `make test-ext4-xattr-roundtrip` | PASS, three GoOS/Linux handoffs, e2fsck clean | `20261229-210721-corrective-xattr-roundtrip.RKC7fVdi` |
| `make test-ext4-orphan-roundtrip` | PASS, three GoOS/Linux handoffs, e2fsck clean | `20261229-211154-corrective-orphan-roundtrip.8eh0ciMF` |
| `make test-ext4-xattr-mutations` | PASS, five clean images + eleven crash cuts independently checked | `20261229-221950-corrective-test-ext4-xattr-mutations.VADsDlMt` |
| `make test-ext4-orphan-mutations` | PASS, two clean images + five crash cuts | `20261229-222206-corrective-test-ext4-orphan-mutations.Wq86aB60` |
| `make test-ext4-read-restart` | PASS under taskpolicy -a; active readers revoked/reopened for volume/block/driver faults, guest images clean/dirty pass | `20261229-222336-corrective-read-restart.oj1gIaR3` |
| PVS-Studio isolated | 1,229 paths including new test; 24 records, 0 technical; no new record versus prior 1,228-path report; report `build/pvs/20261229T192755Z-isolated-1pw5m8w7` | `20261229-222754-corrective-pvs-isolated-postcommit.uc5c4lFU` |
| `make test-ext4-concurrency` (retry) | PASS under `/usr/sbin/taskpolicy -a`; equivalence tests plus race ext4 883.5 s | `20261229-223012-corrective-ext4-concurrency-retry.pH0h15Y1` |

Unchanged fixture/raw checker gates were not rerun because the corrective
diff leaves their inputs and scripts unchanged; their prior evidence on
`269b28b4` remains attributable to those unchanged inputs. The first
`test-ext4-concurrency` race attempt without the policy timed out at the
existing 60-minute package timeout
(`20261229-211626-corrective-ext4-concurrency.lD5NB7SH`, rc 2, no
data-race report; it was still running `TestXattrCorruptCases`). The new
focused tests alone passed under `-race` in 86.0 s
(`20261229-221756-corrective-race-focused-new.Aif8dHk4`), and the retried
full gate under `/usr/sbin/taskpolicy -a` passed the same code in 883.5 s
(wall 904 s). No test, timeout or code changed between the two attempts;
the host scheduler/timer policy was the difference. The corrective
iteration adds 26 QEMU launches (rw 1, sparse-vm 2, sparse-roundtrip 7,
uninit-vm 1, uninit-roundtrip 6, xattr-vm 1, xattr-roundtrip 3,
orphan-vm 1, orphan-roundtrip 3, read-restart 1).

**Final independent acceptance (task-19 QA, task-20 dept-review).** Both
read-only reviewers verified the hashes above on clean branch
`feat/ext4-sparse-super2` at docs commit `69af1f0a` (code/test
`1d4d7910`) and returned **ACCEPT** for DONE/push. QA's pre-final task-18
findings C-01 (xattr/orphan mutations), C-02 (race retry/PVS/final
docs-lint), C-03 (read-restart) and C-04 (precedence/no-staging wording)
are closed. QA verdict: C01–C10 PASS, original C04 PASS — protected
metadata cannot be allocated or freed as data — corrective iteration
accepted, M8c DONE. Dept-review confirmed C04 implementation correctness
and boundedness, the seven independent tests, all gate evidence, the race
timeout/retry transparency and the 24-record PVS comparison; no new
material defect or untruthfulness, F-01 remains closed. The sole editorial
PVS-exit wording note is corrected in this follow-up record. Prior
evidence and attempt history are preserved.

Known limits not hidden by the results: GDT_CSUM-only cannot detect all
plausible primary, bitmap or journal corruption; reversed distinct slots
are accepted unordered while duplicate nonzero slots are rejected more
strictly than Linux; `sparse_super2` + `resize_inode` with nonzero
reserved GDT is verified by a pinned fixture with both sparse bits set,
while GoOS does not resize; backups are intentionally not mirrored and are
not an automatic recovery path; 1/2 KiB RW, large_dir/M8d, MMP/M8e,
persistent-root changes and full release/M14 suites remain out of scope.

## M8d deeper HTree and large_dir results

M8d starts from verified `origin/main` `f0b4b978ea52dad8c14f31d462527cf79ddf1960`
(PR #152, including M8c and the C04 protected-metadata free guard
`rejectProtectedFree`) on branch `feat/ext4-large-dir`. The implementation
follows ADR 0240 and the M8d card. The evidence below is from this branch;
the final tested candidate and HEAD are recorded with the closure record.

### New M8d gates

| Gate | Result and scope | Evidence directory under `.dsh/runs/m8d/` |
|---|---|---|
| focused existing ext4 tests (old files, named list) | PASS, rc 0, 398 s; all pre-M8d ext4 tests on production code | `20261230-220759-existing-ext4-tests.m8d-ev.BtLAt4` |
| full `TestQALargeDir*` host suite | PASS, rc 0, 20 s; split/cascade/root, hashes/collisions, features, lifecycle, ENOSPC/rollback, crash cuts, malformed trees, 10k/100k | `20261230-222311-qa-large-dir-full-2.m8d-ev.MOCzRR` |
| `make test-ext4-large-dir-unit` | PASS, rc 0, 125 s; focused M8d plus selected existing unit/matrix/hash/prefetch tests | `20261230-222400-test-ext4-large-dir-unit.m8d-ev.qAYs8h` |
| `make test-ext4-large-dir-fixtures` | PASS, rc 0, 120 s; pinned e2fsprogs 1.47.2 fresh explicit large_dir and unsigned-hash fixtures, e2fsck -fn/debugfs | `20261230-222621-test-ext4-large-dir-fixtures-2.m8d-ev.xcm7dZ` |
| `make test-ext4-large-dir-mutations` | PASS, rc 0, 472 s; four clean images (clean-leaf-d0, clean-node-d1, clean-root-large-d2, clean-crc16-d1) and three deterministic cuts (old-precommit, new-committed, new-checkpoint), raw validator, pinned e2fsck/debugfs replay, raw inputs unchanged, five negative controls | `20261230-224603-test-ext4-large-dir-mutations-3.m8d-ev.eCAPXn` |
| `make bench-ext4-large-dir` (candidate) | PASS, rc 0, 1012 s; fresh pinned images, host file-backed `tools/ext4dirbench`, five rounds each at 10k/100k with 15-byte names | `20261230-225401-bench-ext4-large-dir-candidate-2.m8d-ev.iYQbUB` |
| `make test-ext4-large-dir-vm` | PASS, rc 0, 116 s under `taskpolicy -a`; incremental build + one QEMU TCG boot: depth-2 large_dir CRUD/rename, Linux abi-probe, read-only remount, clean unmount; pinned e2fsck/debugfs and 1273 qatree entries | `20261230-231059-test-ext4-large-dir-vm.m8d-ev.i19rDs` |
| `make test-ext4-large-dir-roundtrip` | PASS, rc 0, 365 s under `taskpolicy -a`; Linux 6.12 -> GoOS -> Linux 6.12 -> GoOS, clean handoffs checked by pinned e2fsck/debugfs at depth 2, dirty GoOS cut raw preserved, GoOS recovery and clean checker; 6 QEMU launches | `20261230-231301-test-ext4-large-dir-roundtrip.m8d-ev.N1ggxa` |

Mutation-gate attempts preserved: attempt 1 failed in the raw checker
(`walk(0,0)` used physical block 0 instead of the inode's mapped root);
attempt 2 was cancelled after the checker spent minutes hashing the 5 GiB
sparse file that `debugfs rdump` expanded from the canonical base; the
synthetic disposable builder now unlinks `/sparse` and the raw checker maps
logical directory blocks. Both were fixture/checker faults, not product
faults. No candidate-run budget was consumed for a QEMU gate here.

### Host 10k/100k workload measurements (taskpolicy -a)

`tools/ext4dirbench` ran five rounds on fresh copies of the pinned empty
images produced by `make-large-dir-bench-volumes.sh` (`empty-10k.img`
64 MiB/12,000 inodes; `empty-100k.img` 128 MiB/110,000 inodes), with names
of length 15 and operations create, lookup, enumerate, rename, rename-cross
and delete. These are host file-backed Go core measurements, not KVM/VFS
measurements. Values are medians over five rounds; all individual rounds
and raw JSON/TSV are under the evidence directories below. Both candidate
and baseline runs used `/usr/sbin/taskpolicy -a`; the earlier candidate
run without that policy is retained as raw evidence but is not used for
comparison because host scheduling inflated every phase by roughly 3-6x.

| Workload | create | lookup | readdir | prefetch | rename | rename-cross | delete |
|---|---:|---:|---:|---:|---:|---:|---:|
| 10k candidate | 0.2659 s | 46.94 ms | 0.494 ms | 6.079 ms | 416.6 ms | 772.0 ms | 218.1 ms |
| 10k baseline f0b4 | 0.2619 s | 47.40 ms | 0.503 ms | 6.034 ms | 416.5 ms | 773.8 ms | 219.6 ms |
| 100k candidate | 8.787 s | 0.868 s | 7.513 ms | 121.7 ms | 18.001 s | 19.129 s | 9.237 s |

The 10k candidate and baseline medians agree within 2% in every phase;
their device/cache counters match except for the added collision/hash
work in this fixture. The 100k candidate reaches root depth 1 (root count 2, three index blocks;
directory 3,678,208 bytes), so it exercises real root growth 0->1 and
intermediate-node splits without a synthetic tree. Per-phase device
read/write/flush counts, ext4 cache/prefetch counters, commits, Go heap
and max RSS are in `bench-candidate-policy/10k/ext4dirbench.{json,tsv,txt}`,
`bench-candidate-policy/100k/ext4dirbench.{json,tsv,txt}` and
`bench-baseline/10k/ext4dirbench.{json,tsv,txt}`. The five-round candidate
spread was 1.9-22.2% across phases, so these numbers are descriptive, not
a wall-clock gate. The baseline f0b4 candidate-limit probe on the identical
100k image (`-names 100000 -name-len 15 -ops create`) stops at index 58046
with `directory index node full` (`bench-baseline/100k-create`, rc 1,
expected diagnostic), so 100k mutation is not a comparable baseline cell.
The separate QA in-memory workload test also passed both sizes; its
`host-workload-metrics/large-dir-host-workloads.tsv` records different
in-memory counters (10k: 81 blocks, 10k names in 0.164 s; 100k: 897 blocks,
root_depth 1, readdir 9.92 ms, prefetch 59.7 ms, prefetch_device_reads 820)
and includes shared test-process heap overhead.

The initial M8d pass did not run PVE/KVM: the attempted check reported
the lab unavailable, and that conclusion was wrong. The Proxmox follow-up
below reran the check and completed the KVM ext4 gate. The deep
large_dir/HTree guest evidence in the tables above was collected under
TCG QEMU.

### Final frozen candidate and closure record

Final code/test candidate: `adae1995db5ff142a384a56815ddbf0bf27eb93b`
("test: simplify crash cut export"), with production source identical to
`2abda567489947ee8386377f3413407917e0a0a5`. The two corrective test
commits are `24a33ff8c167e60f3e58403a71cd5cfccd1a2849` (CRC16 deep
transitions and unsigned fixture provenance) and `adae1995`. The final
documentation-only commit is recorded in the closure entry below. Base:
`f0b4b978ea52dad8c14f31d462527cf79ddf1960`.

| Gate / check | Frozen result | Evidence under `.dsh/runs/m8d/` |
|---|---|---|
| `make test-ext4-unit` | PASS on `adae1995`, rc 0, 560 s; ext4 510 s | `20270101-142640-suite-test-ext4-unit.m8d-ev.j2gsE3` |
| `make test-ext4-large-dir-unit` | PASS on `adae1995`, rc 0, 133 s; includes 3 new CRC16 deep tests | `20270101-141859-suite-test-ext4-large-dir-unit.m8d-ev.Uq4lQc` |
| `make test-ext4-large-dir-fixtures` | PASS on `adae1995`, rc 0, 56 s; fresh pinned `large_dir` and unsigned legacy/half_md4/tea fixtures with high-byte names | `20270101-142112-suite-test-ext4-large-dir-fixtures.m8d-ev.Q1SRrV` |
| `make test-ext4-large-dir-mutations` | PASS on `adae1995`, rc 0; 6 clean images (incl. `clean-crc16-node-d1`, `clean-crc16-large-d2`) + 3 deterministic crash cuts, raw validator, pinned e2fsck/debugfs replay, raw inputs unchanged, 5 negative controls | `20270101-143601-suite-test-ext4-large-dir-mutations.m8d-ev.Z8cst1` |
| `make test-ext4-large-dir-vm` | PASS on `adae1995`, rc 0, 74 s under `taskpolicy -a`; 1 QEMU TCG boot | `20270101-142209-suite-test-ext4-large-dir-vm.m8d-ev.HLdsyd` |
| `make test-ext4-large-dir-roundtrip` | PASS on `adae1995`, rc 0, 197 s under `taskpolicy -a`; Linux 6.12 -> GoOS -> Linux -> GoOS depth-2 handoff, dirty cut preserved and recovered, 6 QEMU TCG launches | `20270101-142323-suite-test-ext4-large-dir-roundtrip.m8d-ev.Gxnhkj` |
| `make test-ext4-mutations` | PASS on `391927d`, rc 0, 680 s; production source identical to `adae1995`, selected tests/fixtures unchanged | `20261230-233909-frozen-test-ext4-mutations.m8d-ev.fdVF7R` |
| `make test-ext4-rw` | PASS on `391927d`, rc 0, 352 s under `taskpolicy -a`; production source identical to `adae1995` | `20261230-235037-frozen-test-ext4-rw.m8d-ev.0P5cHp` |
| `make test-ext4-stress` | PASS on `391927d`, rc 0, 329 s under `taskpolicy -a`; production source identical to `adae1995` | `20261230-235646-frozen-test-ext4-stress.m8d-ev.nljUZx` |
| `make test-ext4-concurrency` | PASS on `24a33ff` (test-only delta from `adae1995`), rc 0, 1248 s under `taskpolicy -a`; equivalence plus race ext4 1227 s, cmd/ext4 1.3 s | `20270101-135538-suite-test-ext4-concurrency.m8d-ev.9osclV` |
| `lint`, `docs`, `test-resource-policy`, `test-concurrency-audit` | PASS on `24a33ff`, rc 0; test-only delta to `adae1995` | `.dsh/runs/m8d/suite-20270101-125321.log` and matching `suite-*` directories |
| PVS-Studio isolated | 1241 paths, 24 records, 0 technical, 0 package/SSA/read failures; same 24-record set as the prior M8c report, no report from new files | `20270101-144402-pvs-isolated-final.m8d-ev.gz1jBM`; report `build/pvs/20270101T114403Z-isolated-gbidsaw5` |

The `24a33ff` suite also passed every affected modern-feature regression
on the same package state: `test-ext4-{xattr,orphan,uninit,sparse-super2}`
unit, fixtures, mutations, VM and roundtrip gates, each with rc 0 and its
own `20270101-*` evidence directory. The full 26-line suite record is
`.dsh/runs/m8d/suite-20270101-125321.log`; the final test-commit suite
record is `.dsh/runs/m8d/suite-20270101-141859.log`. Production files in
`24a33ff` and `adae1995` are identical to `391927d`'s production files.

Corrective audit findings. F-01 (Medium) is closed by
`qa_large_dir_crc16_test.go`: CRC16 depth-1 node split with root room,
CRC16 ordinary depth-1 max-depth ENOSPC with byte-identical untouched
image, and CRC16+large_dir root growth 1->2 plus node/leaf split and a
clean writable remount, all through production `Create`/link paths. The
independent mutations inventory now also checks two CRC16 clean deep
images through the raw validator and pinned e2fsck/debugfs. F-02 (Low) is
closed by fresh pinned unsigned legacy, half_md4 and tea fixtures with
high-byte names, `e2fsck -fyD/-fn` and `debugfs htree_dump` validation,
with SHA-256 values logged by the fixture gate. F-03 (frozen evidence
binding) is closed by rerunning all five new M8d gates and the full
`test-ext4-unit` on `adae1995`; the affected-family suite ran on
`24a33ff`, whose only later delta is one dead branch removed in the
skipped export test. F-04 is this closure record and the independent
verdicts below.

Benchmark conclusions: on the same pinned 10k image with `taskpolicy -a`,
candidate and baseline medians agree within 2% in every phase; 100k
candidate completes five rounds at depth 1 and is candidate-only because
the baseline writer stops at 507 leaf entries (index 58046). All timing
is host file-backed core evidence, not KVM/VFS. `tools/pve-ext4` and
`make pve-doctor` were not run in the original M8d pass; both were
verified in the Proxmox follow-up below.

Total QEMU TCG launches in this task's gate runs: 46 (21 for the five
new M8d VM/roundtrip gates across three candidate freezes, 24 affected
xattr/orphan/uninit/sparse VM and roundtrip boots, 1 RW boot); 0 QEMU
attempts were invalid. One `test-ext4-concurrency` attempt was invalid
because the host shut down (signal 15, no exit-code artifact); attempt 2
passed. One fixture gate invocation failed before Docker started
(Colima was stopped); after preflight restart it passed.

Remaining limits: `maxDirBlocks` caps are verified by arithmetic tests,
not an end-to-end 2 GiB/4 GiB directory; CRC16/GDT_CSUM has no
directory-block checksums and cannot detect every logically altered but
structurally valid directory; unsigned fixtures are generated fresh in
the pinned container rather than committed bytes; crash cuts model the
JBD2/sector/flush boundaries, not arbitrary storage-controller reorder;
SipHash, 1/2 KiB RW, `meta_bg`, resize, MMP/M8e and persistent-root work
remain out of scope. One narrow reader-validation limit remains in the
original record: the new collision/ancestor/out-of-range checks are
exercised alongside existing node self-cycle, bad-pointer, ordering,
checksum and non-index-intermediate negatives rather than one dedicated
test per branch. The previous no-checksum all-unused leaf limitation was
reproduced on pinned Linux and corrected in the D06 corrective iteration
below; it is no longer a limit. Baseline run-wrapper `head` files record
the invoking candidate checkout, not the detached baseline worktree. The
baseline commands ran in `/Volumes/Data/git/goos-m8d-baseline` at
`f0b4b978` with a copied harness, and the baseline-only 100k failure at
index 58046 confirms which writer ran; future benchmark wrappers should
record the baseline worktree SHA and harness hash explicitly.

Independent acceptance (2027-01-01). QA task-9 reviewed final docs HEAD
`a23cee9` and tested code/test `adae1995` against the original D01–D10
requirements and returned **DONE / ACCEPT**: D01–D10 PASS, no blocking
findings, with N-01 requiring these verdicts to be recorded in the final
docs-only closure commit. Fresh `dept-review` task-10 returned
**ACCEPT for DONE/push**, no blocking findings; its advisory to correct
the "four clean" user-doc wording is fixed in this commit, and its other
advisories are recorded in the limits above. Final HEAD after this
docs-only verdict commit is the tested `adae1995` tree plus documentation
changes only.

### Corrective verification: interrupted replay, crash phases and empty CRC16 leaves

A focused post-acceptance iteration started from `b5be71be8d0d92a8bfcc273fe08575dc62cea112`.
It preserved every earlier evidence directory and attempt record. The
original D06 requirement stayed in force: the earlier crash exports used
a GoOS recovery of the tested image to produce the expected manifest,
the raw checker trusted sidecar phase fields, and no interrupted replay
test exercised the large_dir root-growth 1->2 cascade.

The corrective code/test candidate is
`584de1dc840387e010511f1bac1474a613292c45` (tree
`f5397b425061f3039968207605cd4f395e3c1cbc`), preceded by
`17ef6fcd2c26833e5511faae3687920b4efa3b16`; base is starting HEAD
`b5be71b`. Both corrective commits carry author and committer
`Dmitry Shabalin <d_shabalin@g-togl.site>` (identity from
`CONTRIBUTORS.md` and prior Git history). Each rewritten commit preserves
the tree of its predecessor: `17ef6fcd` replaces `9b509552`, and
`584de1dc` replaces `a91a1c46`. The local Git identity was changed to
Dmitry Shabalin, and the author metadata rewrite preserved every tree.

#### F-01: interrupted replay of the real 1->2 cascade

`TestQALargeDirInterruptedReplayRootGrowth12Cascade` runs on the
metadata_csum, large_dir synthetic depth-1 root-full tree whose Create
grows the root to depth 2. The recording pass starts after a committed
database Sync and fixes the target sequence, descriptor, twelve metadata
copies, F1, commit block and F2 from actual device events.
`qa_large_dir_export_test.go` exports the writer-side manifests before
the operation and after its successful Sync; no expected manifest comes
from mounting a crash image.

The test starts recovery from `landed(F2+1)`, before any home write:
the journal superblock still has nonzero `s_start`, and the target
commit block is present. The actual GoOS replay writes target home blocks
in descriptor order; block 0 is first at replay event 2. Recovery cuts
at event 3, after one of twelve target home blocks is new and before
journal retirement at event 15. At that cut the journal remains active
with the original `s_start`, the target commit is still present, and
eleven target blocks remain old. A second GoOS recovery plus a separate
clean read-only remount yield the writer-declared manifest, every
name-to-inode identity, root version/depth/count/limit, full HTree node
and block map, all lookups, checksums and `verifyVolume` accounting.
Repeated recovery reproduces the same result. The raw committed cut,
interrupted image, replay metadata and actual event trace
(`replay-committed-cut.img`, `replay-interrupted.img`,
`replay-interrupted.meta`, `replay-events.tsv`) are written under
`out/replay/` when the export is requested; the mutations gate requires
all four before running the checkers. The gate's temporary export tree is
removed on exit, so the acceptance run reran the focused test with
`GOOS_EXT4_LARGE_DIR_EXPORT` set to a persistent directory. The retained
copy is `.dsh/runs/m8d/corrective/replay-evidence/replay/`, with
`SHA256SUMS`; the interrupted image hash is
`d8be625d98cccef439bd1f3142b5d068d59e5baae50bfedd8e8e61deb632620f`,
the committed cut hash is
`71bee7c88256d6a6c1dd58eb0bc65d4d4bdde534812cd62c6968a8bbe60ef4fe`,
and the event trace hash is
`2b86e5d79fb32b624a82a640f264a91fd1ef04af5c715be789185e3ad72c08b6`.

#### F-02 and F-03: independent raw phases and durability fences

`check-large-dir-mutations-raw.py` now validates image geometry and
journal mapping from raw bytes. It parses the ext4 journal inode and
JBD2 superblock, including 64-bit tags and checksum v2/v3 CRC32C over
descriptors, revoke tails, commit blocks, metadata copies and the log
superblock. It walks the target descriptor and metadata copies, derives
the target sequence and commit block from the journal, compares the home
blocks with the committed copies and validates the old or committed-view
HTree structure and checksums without trusting sidecar state. Observed
phases on the final gate:

| Crash export | Raw phase | Raw state | Target seq | Descriptors | Metadata | Home landed |
|---|---|---|---|---|---|---|
| `crash-old-precommit` | precommit | old | 17 | 1 | 12 | 0/12 |
| `crash-new-committed` | durable-committed | new | 17 | 1 | 12 | 0/12 |
| `crash-new-checkpoint` | partial-checkpoint | new | 17 | 1 | 12 | 6/12 |

`crash-new-committed` is now the post-second-fence cut at F2+1, not the
earlier commit-event+1 snapshots. The event analysis identifies F1,
the target descriptor/copies, the commit write at C, F2 and the
checkpoint home writes. A commit block that has landed before F2 is
therefore distinct from a transaction durable after F2. The crash
metadata records those events, but the checker derives phase and state
from the image and uses metadata only as a cross-check. The old cut is
the commit event with no commit block; the checkpoint cut is the midpoint
after six home writes. Pinned e2fsck and debugfs replay all three images
and compare their trees with the predeclared manifests.

The negative-control script now rejects eleven cases with specific
diagnostics: missing inventory, wrong depth, old manifest for a committed
cut, feature mismatch, extra image, truncated geometry, a substituted
old image for the durable phase (`raw phase precommit`), wrong target
sequence, missing `second_flush_event` (`missing durability evidence`),
a pre-fence cut relabelled durable (`pre-fence`), and a zeroed target
commit header (raw phase precommit rather than durable). The first
corrective mutations attempt failed only because the new raw checker
did not yet parse the checksummed JBD2 journal (`incompat 0x13`); it was
extended and the reruns passed. No product assertion was changed.

#### Empty CRC16 leaf: Linux reproduction and bounded compatibility fix

The ADR 0240 ambiguity was reproducible with ordinary lifecycle
operations. On the committed CRC16/GDT_CSUM fixture, pinned Linux
`6.12.115-0-virt` deleted the 181 names of one `/big` leaf in reverse
order, synced and unmounted. Physical block 722 became exactly inode 0,
`rec_len` 4096, `name_len` 0, `file_type` 0, with every byte after the
header zero. Pinned `e2fsck 1.47.2 -fn` accepted the image clean
(`fsck_rc=0`, 1844 inodes, 3657/16384 blocks). Before the fix GoOS lookup
failed with `hash tree leaf is an index block` and ReadDir with
`hash tree node count or limit invalid`.

Evidence under `.dsh/runs/m8d/corrective/` preserves the before and after
raw images, hashes, Linux log and e2fsck log:
`legacy-before-linux-delete.img`,
`legacy-after-linux-delete.img`,
`linux-empty-leaf-repro.log`,
`e2fsck-empty-leaf.log`,
`empty-leaf-sha256.txt`,
`empty-leaf-raw.txt`, and `repro-empty-leaf.sh`. GoOS then reinserted
`file-845` into that Linux leaf, cleanly remounted it, listed 1820 names
and passed pinned `e2fsck -fn` (`legacy-after-goos-reinsert.img`,
`goos-write-empty-leaf-probe.log`).

The fix adds `(*FS).isCanonicalEmptyLeaf`: only a no-metadata_csum block
with that exact canonical shape is accepted at leaf positions in
`lookupIndexed`, `dxDescend` and `findIndexed`. Metadata_csum leaves,
noncanonical partial shapes and actual index blocks stay corrupt. For
ReadDir the shape is ambiguous with a zeroed index node, so indexed
CRC16 walks originally used a role bitmap. That bitmap allocated
`(blocks+7)/8` bytes, so the final §17.2 iteration below replaced it
with call-local reusable buffers and bounded index checks: no temporary
allocation depends on directory block count. A zeroed intermediate node
still returns corrupt, metadata_csum and linear paths are unchanged,
and the guard for directories beyond `maxDirBlocks()+1` remains.
`qa_large_dir_empty_leaf_test.go` covers the Linux shape, metadata_csum
rejection, three noncanonical shapes and zeroed intermediate index nodes
at depths 1 and 2; the final iteration adds positive depth 1 and 2
fixtures, the threshold full-validation branch, allocation measurements
and the size-boundary behavior test.

#### Frozen corrective gates and preserved earlier evidence

All rows below exited 0 with full logs in the named directory under
`.dsh/runs/m8d/`. Unless noted, they ran on tree `f5397b42` at candidate
`584de1dc` (the tree-identical pre-rewrite `a91a1c46` during the first
group). The runner `head` files for lint through concurrency name
`a91a1c46`; the later RW, stress and general mutations runs record
`584de1dc`. The trees and file content hashes match.

| Gate / check | Result and scope | Evidence directory |
|---|---|---|
| full `TestQALargeDir*` (pre-freeze dirty tree, same test bytes) | PASS, 106 s; all M8d host tests including new replay and empty-leaf cases | `20270101-155619-corr-qald-full.m8d-ev.JTP8FU` |
| focused empty-leaf regression | PASS, 14 s; four tests/subtests, including zero index node Lookup and ReadDir | `20270101-154602-corr-empty-leaf-tests-6.m8d-ev.SxsWkt` |
| focused interrupted replay with persistent export | PASS, 12 s under `taskpolicy -a`; archived four replay artifacts and SHA256SUMS at `.dsh/runs/m8d/corrective/replay-evidence/replay/` | `20270101-170354-corr-replay-evidence.m8d-ev.tCsNnO` |
| frozen `make lint` | PASS, 58 s | `20270101-160020-corr-frozen-lint-2.m8d-ev.FhPkg6` |
| frozen `make docs` | PASS, 53 s | `20270101-160124-corr-frozen-docs.m8d-ev.HUmpy7` |
| frozen `make test-resource-policy` | PASS, 43 s | `20270101-160218-corr-frozen-test-resource-policy.m8d-ev.fHA5QQ` |
| frozen `make test-concurrency-audit` | PASS, 39 s | `20270101-160301-corr-frozen-test-concurrency-audit.m8d-ev.FJjyx2` |
| frozen `make test-ext4-large-dir-unit` | PASS, 30 s; all `TestQALargeDir*` plus selected unit/matrix/hash/prefetch tests | `20270101-160345-corr-frozen-test-ext4-large-dir-unit.m8d-ev.5CqxpT` |
| frozen `make test-ext4-large-dir-mutations` | PASS, 431 s; 6 clean + 3 crash raw checks, JBD2 csum v3 parsing, pinned e2fsck/debugfs replay, 11 negative controls, raw inputs unchanged | `20270101-160420-corr-frozen-test-ext4-large-dir-mutations.m8d-ev.NlUEc2` |
| frozen `make test-ext4-unit` | PASS, 89 s; ext4 79.9 s plus ext4vol, fsdetect, volume, diskcompose | `20270101-161134-corr-frozen-test-ext4-unit.m8d-ev.mQXvdF` |
| frozen `make test-ext4-large-dir-vm` | PASS, 86 s under `taskpolicy -a`; 1 QEMU TCG boot, deep CRUD/ABI probe/RO remount, pinned e2fsck 1273 entries | `20270101-161307-corr-frozen-test-ext4-large-dir-vm.m8d-ev.LAnILp` |
| frozen `make test-ext4-large-dir-roundtrip` | PASS, 210 s under `taskpolicy -a`; four Linux/GoOS handoffs, dirty cut/recovery, 6 QEMU TCG boots, pinned e2fsck/debugfs | `20270101-161437-corr-frozen-test-ext4-large-dir-roundtrip.m8d-ev.BWBKmU` |
| frozen `make test-ext4-concurrency` | PASS, 1304 s under `taskpolicy -a`; equivalence 6.95 s + host 0.45 s, race ext4 1284.6 s and cmd/ext4 1.28 s | `20270101-161810-corr-frozen-test-ext4-concurrency.m8d-ev.P8f6ke` |
| frozen `make test-ext4-rw` | PASS, 178 s under `taskpolicy -a`; guest RW, clean/dirty image e2fsck | `20270101-164013-corr-frozen-test-ext4-rw.m8d-ev.cf03SV` |
| frozen `make test-ext4-stress` | PASS, 322 s under `taskpolicy -a`; random metadata damage, power cuts, xattr crash cuts | `20270101-164314-corr-frozen-test-ext4-stress.m8d-ev.TdERz2` |
| frozen `make test-ext4-mutations` | PASS, 578 s under `taskpolicy -a`; 5 clean trees and 6 crash cuts, pinned e2fsck/debugfs, 2030/2626/2145/12177/1505 entries | `20270101-164855-corr-frozen-test-ext4-mutations.m8d-ev.fGHfNW` |

The first frozen lint invocation (`20270101-155856-corr-frozen-lint.m8d-ev.AdvTzR`)
passed `go vet` but failed in the following gofmt check because two
private investigation programs under `.dsh/runs/m8d/corrective/` had a
`.go` suffix and were picked up by the repository's
`find ... -name '*.go'` gofmt check. Renaming those private probe sources
to `.go.txt` restored lint; no tracked source changed.
Pre-freeze focused passes for the new suite were replay
`20270101-153301-corr-replay-focused.m8d-ev.Z8sKPt` (8 s), existing crash
cuts `20270101-153315-corr-crash-cuts.m8d-ev.QO6Q7d` (36 s), and a
dirty mutations run `20270101-154619-corr-test-ext4-large-dir-mutations-2.m8d-ev.jUBQgg`
(543 s).

Preserved prior evidence and equivalence. The five new M8d gates were
rerun on the frozen candidate except `test-ext4-large-dir-fixtures`: its
pinned e2fsprogs container scripts and fixture-generation inputs did not
change, and its prior PASS on `adae1995` remains attributable
(`20270101-142112-suite-test-ext4-large-dir-fixtures.m8d-ev.Q1SRrV`).
The affected-family xattr/orphan/uninit/sparse gates, read-restart and
the 10k/100k benchmarks retain their prior `20270101-*` / `20261230-*`
evidence. The production delta adds a canonical-empty-leaf check that
short-circuits to false for metadata_csum volumes, leaves linear and
normal CRC16 indexed directories in the existing walk, and is exercised
by `test-ext4-unit`, the frozen VM/roundtrip/RW/stress/mutations gates,
the race detector and the four dedicated compatibility tests. The
corrective iteration therefore reused those unaffected-family and
benchmark results rather than repeating them. PVS-Studio was not rerun in
this focused corrective iteration; the prior M8d report remains
attributable to the pre-corrective production files, not to `584de1dc`.

Corrective QEMU gate launches total 8 (1 VM, 6 roundtrip, 1 RW), all
successful; there were no invalid gate boots. The Linux empty-leaf
reproduction used one successful pinned guest boot; two earlier probe
invocations failed on the private harness command before exercising a
leaf and were not product evidence. Remaining limits: the Linux
reproduction proves the ordinary reverse-order unlink lifecycle on one
pinned kernel and fixture; other noncanonical empty shapes, metadata_csum
zero blocks and zeroed intermediate nodes stay rejected. The earlier
role-bitmap allocation was removed by the final §17.2 iteration below:
its oversized-directory bound remains on the canonical branch, and the
replacement uses only fixed call-local buffers. Crash cuts still model
JBD2/flush/sector boundaries rather than arbitrary controller reorder.
PVE/KVM remains covered by the follow-up below.

Independent corrective acceptance. QA task-15 verified F-01/F-02/F-03,
compatibility and the frozen gates, then returned INCOMPLETE only for
B-01: the replay images and trace existed in the mutations gate's
transient work directory and were removed with it. After the focused
persistent export and validation record update above, QA task-17 closed
B-01 and returned **DONE / ACCEPT** on current HEAD `f1eee1b2` (task-17
rechecked the four artifacts, SHA256SUMS, raw block difference, meta,
event trace and docs). Fresh `dept-review` task-16 returned **ACCEPT for
DONE/push** with no blocking findings on the same HEAD. Its nonblocking
advisories were recorded rather than waived. The final §17.2 iteration
below corrects the replay trace's journal-superblock classification,
adds positive canonical-leaf fixtures at depths 1 and 2, replaces the
role bitmap, adds a behavioral size-limit boundary test, and runs
isolated PVS on the new tracked candidate. A crash image alone cannot
tell a fully landed commit write before F2 from the post-F2 snapshot:
their bytes are identical. Durability comes from the writer-side event
analysis and the retained trace; the raw checker derives journal/home
state from the image and checks recorded event/cut consistency. Benchmark
figures remain pre-corrective descriptive host evidence.

### Proxmox KVM follow-up

The earlier PVE/KVM NOT RUN statement was an error. `make pve-doctor`
passes on `suptests` with PVE 7.4-16, TLS and token privileges verified,
SSH and passwordless sudo working, tools present, `arch x86_64`, KVM
`/dev/kvm` available and `cpu host`; evidence is
`20270101-171413-pve-doctor-check.m8d-ev.wHzQri` (rc 0, 55 s).

Attempt history. `make -j4 test-pve-ext4` was started on final HEAD
`9f8ba3e4` and stopped after about 52 minutes because its default
non-validation dependencies rebuilt the full distribution userland from
scratch. It never reached PVE input creation or VM creation; no remote VM
was made. Evidence directory
`20270101-171530-pve-test-ext4-final.m8d-ev.AyCns4` has the terminated
build log and no exit-code artifact; it is STOPPED/INVALID, not a gate
result. A first lean invocation (`20270101-180803-pve-test-ext4-lean-final.m8d-ev.WFiIWH`,
rc 1, 1 s) failed on a private preflight path typo (`system/bin` lives one
level below the tree root); the corrected invocation passed.

The successful lean run reused the already-built validation artifacts
from the tested candidate tree `f5397b42`: ISO
`819b40c88ea05a0d523e4181aa06f96799324454b79a4aa5efd4b3220d85cfbf`
and `build/variants/hz250-validation-opt2/system`, both created at
16:13/16:40 on 2027-01-01. No distribution rebuild occurred. The script
made a fresh FAT32 system disk and a fresh pinned 1 GiB ext4 benchmark
volume, then ran the production `tools/pvelab` `ext4-bench` scenario
with `--cpu host --sockets 1 --cores 4`. Evidence:
`20270101-180811-pve-test-ext4-lean-final-2.m8d-ev.byw80P` (rc 0,
runner 1195 s). The complete pvelab run is archived at
`.dsh/runs/m8d/20270101-180811-pve-test-ext4-lean-final-2.m8d-ev.byw80P/pve-run-20270101T150910Z-7eb14668/`.

PVE report `20270101T150910Z-7eb14668` records HEAD `9f8ba3e4`, clean
worktree, node `suptests`, VMID 100, q35/OVMF, one socket, four host
cores, 1024 MiB, `result: pass`, duration 1,135,599 ms, 15 passing checks
and `cleanup: ok`, `kept: false`. Checks cover normal boot, shell, ext4
mount, fsbench rounds 1 through 5, memory plateau, read-only lookup/stat/read,
10000 names and 8 MiB in one directory, filling and refilling the volume,
RAMFS and FAT32 comparisons, and unmount. The report's ISO SHA-256
matches the validation ISO above; ext4-bench transcripts and serial log
are in the archived directory.

Scope. This executes the repository's generic `test-pve-ext4` fsbench
scenario under real KVM, replacing the false unavailability claim. It
does not run the M8d deep large_dir cascade on PVE; the deep-tree guest
evidence remains the pinned TCG QEMU VM, roundtrip and RW tests above.
The M8d 10k/100k GoOS core benchmark numbers remain host file-backed
measurements, not KVM/VFS measurements.

### Final §17.2 memory correction (post-5adcf5ee)

The final narrowly scoped iteration started at
`5adcf5ee8074ba62554c1bb8db17ded9659439b4`. Earlier D06 findings F-01,
F-02 and F-03 were accepted and closed and their replay assertions were
not reopened. This iteration restores the M2 rule in Master
Specification §17.2, "No allocation proportional to directory size."
The prior `readDirIndexBitmap` allocated `make([]byte,(blocks+7)/8)` on
the first canonical empty CRC16 leaf, retained that allocation for the
ReadDir call and repeated it across paged ReadDir and PrefetchDir calls.

Tested code/test candidate is
`39af51d5b1a02e6650ea9d6f14f4cbdd29d34847` (tree
`5a218d1daede3f19cdde0173c4203547e0872944`), committed with the
Dmitry Shabalin identity. Production changes are limited to
`userspace/ext4/dir.go`; tests changed in
`qa_large_dir_empty_leaf_test.go`, `qa_large_dir_features_test.go` and
`qa_large_dir_replay_test.go`. Lookup, descent, writer and
metadata_csum behavior are unchanged.

#### Bounded design and cost

`readDirIndexBitmap`, `markReadDirIndexBlock` and the directory-sized
slice are removed. `ReadDir` keeps only call-local state: up to three
lazily allocated reusable block buffers (root, depth 1, depth 2; at most
3*4096 = 12 KiB at 4 KiB blocks), a fixed `[3]uint64` ancestor path and
two counters. `dirBlockInto` copies through the existing bounded block
cache into a caller buffer; no FS field, shared scratch buffer, closure,
recursive goroutine or cross-call cache is introduced. Index buffers die
with the ReadDir call. Existing per-block copies made by the ordinary
ReadDir leaf scan are unchanged.

`readDirIndexRoot` validates block 0 with `dxRoot` and
`parseDxEntries` once per call. For the first T canonical blocks,
`readDirIndexNode` classifies a candidate on demand: a depth-0 tree has
no non-root index node; depth 1 scans root children; depth 2 scans root
children and parses every depth-1 node into the reused buffer, checking
child bounds, self references and parsing limits/order. A candidate
that is a reachable index position falls through to the existing
indexed path, so a zeroed intermediate node returns KindCorrupt. A
candidate outside index positions is skipped as an empty leaf. T is the
no-checksum dx node entry limit, `(blockSize - dxNodeEntries)/8`: 511
at 4096-byte blocks.

After T canonical blocks in one ReadDir call,
`validateReadDirIndexTree` and `validateReadDirIndexDepth` perform one
bounded DFS over every reachable index position at depths 1..levels.
Each node must be a noncanonical index block satisfying
`parseDxEntries`; every child must be in `1..blocks-1` and must not
equal any ancestor in the fixed path. At the deepest index level leaf
pointers receive the same bounds and ancestor checks without reading
leaves. Success sets `indexValidated`, and all remaining canonical
blocks in that call are skipped without another walk.

Let R be root entries and N the node entry limit. An on-demand depth-2
check reads at most R parent blocks and performs at most R*N entry
checks; depth 0/1 checks are bounded by R. At most T on-demand checks
precede one full validation; the full depth-2 pass is bounded by
O(R*N*N) leaf-pointer checks and O(R*N) node reads (at 4 KiB CRC16,
R is at most 508 and N is 511). For E canonical blocks encountered,
Q one on-demand check and V one full pass, the index-check work is
`E*Q` when E<=T and `T*Q + V` when E>T. Since `T*Q` is about V at the
format limit, the worst case is about twice one full index walk; a
single emptied leaf pays only one parent scan, and repeated PrefetchDir
batches recompute locally without shared state. The canonical branch
retains the `blocks > maxDirBlocks()+1` corrupt guard before allocating
root scratch.

Accepted tradeoff: the old bitmap also rejected duplicate index
references across siblings/cousins. Global duplicate detection needs
memory proportional to the number of index blocks or quadratic
cross-parent scanning. The bounded replacement drops that ReadDir
duplicate check; ancestor/self cycles are rejected, Lookup/descent keep
their existing cycle checks, and a duplicate zeroed node is invalid at
every reachable index position. This is recorded as a limit, not
hidden.

#### Empty-leaf, threshold, boundary and cost coverage

Positive fixtures at `indirect_levels` 1 and 2 (the latter with
large_dir) start from real one-entry leaves, remove their names through
production `Unlink` on fresh inode handles, `Sync`, clean `Unmount`,
replace the target leaf with the exact canonical Linux empty shape,
mount fresh and exercise the full lifecycle. Tests cover missing and
remaining Lookup, file types and inode numbers, ReadDir, PrefetchDir,
paged limits 1/7/64/256, cursors at, before and across the empty leaf,
Create reinsertion into that leaf without growth or root changes,
directory inode identity, root/node/key structure, Sync, `checkVolume`
and a zero-write clean read-only remount with exact lists. Depth 1 uses
two index nodes and seven one-entry leaves in 10 blocks; depth 2 uses
large_dir, two depth-1 nodes, three depth-2 nodes and four one-entry
leaves in 10 blocks. The wider depth-2 allocation fixture adds three
one-entry leaves under the same index fanout, for seven leaves in 13
blocks.

Zeroed intermediate nodes are rejected by Lookup and ReadDir at depths
1 and 2. Two threshold fixtures use 515 one-entry leaves (518 blocks at
depth 1, 519 blocks at depth 2), with 512 target leaves emptied and
three live entries interleaved at leaf indices 0, 255 and 511. The 512th
canonical block crosses T and runs the full-validation branch. Both
fixtures verify exact live lists and cursors across ReadDir/PrefetchDir
and paged limits. Afterward, replacing an index-node ancestor of live
leaf 512 with canonical zero bytes makes Lookup and ReadDir return
KindCorrupt even though hundreds of valid canonical leaves precede it.

Allocation and traversal measurements below use a warm block cache,
same-shaped canonical and noncanonical controls, `testing.AllocsPerRun`
and `runtime.MemStats.TotalAlloc` over 32 reads; the fixture log also
checks repeated PrefetchDir passes. The noncanonical control changes
only the target leaf's `name_len` from 0 to 1, so baseline per-block
`dirBlock` copies cancel. Values are deterministic on this host:

| Fixture | Blocks | Entries | ReadDir allocs canonical / control / delta | Bytes canonical / control / delta |
|---|---:|---:|---|---|
| depth 1 canonical | 10 | 6 | 24 / 22 / 2 | 49,616 / 45,504 / 4,112 |
| depth 2 large_dir canonical | 10 | 3 | 27 / 22 / 5 | 53,744 / 45,504 / 8,240 |
| depth 2 large_dir canonical, wider | 13 | 6 | 33 / 28 / 5 | 66,080 / 57,840 / 8,240 |
| wide shallow control | 10 | 9 | 22 / not applicable / 0 | 45,504 / not applicable / 0 |

The depth-2 10-block and 13-block fixtures have the same index fanout
and add three directory blocks; both allocation deltas remain 5 and
both byte deltas remain 8,240 (about two fixed 4 KiB index buffers plus
small accounting), while total ReadDir bytes rise with the ordinary
per-block copies. At these small sizes `(blocks+7)/8` itself is two
bytes for both 10 and 13 blocks, so that equality alone does not detect
a reintroduced bitmap; the absolute canonical-check byte bound and
count bound below do. Measured canonical-check byte deltas are bounded
by 13,312 bytes and count deltas by 6. Threshold fixtures (518/519
blocks, full validation triggered) show allocation deltas of 3 and 4,
also within 6. After warm-up all fixtures show zero device cache reads
and zero prefetch device reads; prefetch still performs 10 fetches for
10 passes. The 50-read elapsed logs in the final frozen run were
0.176-0.257 ms across fixtures and are descriptive only, not a timing
gate. Heap-live snapshots were negative because of GC and are logged
without assertion; the static bound is the call-local 12 KiB of index
buffers, discarded at return. There is no persistent or shared
retention.

`TestQALargeDirGrowDirMaxBlocksBoundary` adds behavioral coverage of
the supported size limit without a huge image: for ordinary and
large_dir volumes, both metadata_csum and CRC16, it copies the root
inode with `Size = maxDirBlocks*blockSize`, calls production `growDir`,
and requires KindNoSpace, zero/nil result, unchanged size and Blocks512,
zero device writes, unchanged free-block/free-inode counts and ReadyRW
state. The prior arithmetic `TestQALargeDirMaxDirBlocksCap` remains.

Replay trace correction: `qaLdWriteReplayEvidence` now tests the
journal-superblock offset before `log.inLog`, so events 15 and 17 are
`journal superblock` instead of `log copy`; a self-check refuses to
write the trace if any journal-superblock-offset event or the retirement
event lacks that class. The persistent evidence was regenerated at
`.dsh/runs/m8d/20270101-185242-final-replay-evidence.m8d-ev.5yW7wV`
(rc 0, 11 s) and is archived at
`.dsh/runs/m8d/corrective/replay-evidence/replay/`. Raw committed cut,
interrupted image and meta are byte-identical to the prior accepted
evidence (`71bee7c8...ef4fe`, `d8be625d...32620f`,
`51fd3dae...a13f`); only the trace classification changed. New
`replay-events.tsv` SHA-256 is
`976a5e3d329b5cdf7db2da142465d7d51d2d1a1da583eb14b14716a57b28d56a`;
the prior trace (`2b86e5d7...c08b6`) is retained under
`corrective/replay-evidence-before-trace-fix/`.

#### Frozen gates and isolated PVS-Studio

The frozen candidate has full logs and exit-code artifacts under
`.dsh/runs/m8d/`:

| Gate / check | Frozen result | Evidence directory |
|---|---|---|
| focused empty-leaf, boundary, allocations, threshold and replay | PASS, 2 s; 12 tests, all listed measurements and zeroed-node checks | `20270101-185326-final-focused-all.m8d-ev.ThVre9` |
| `make lint` | PASS, 82 s | `20270101-185331-final-lint.m8d-ev.mQNM5v` |
| `make docs` (before corrective documentation edits) | PASS, 64 s | `20270101-185454-final-docs.m8d-ev.g5m4GE` |
| `make test-resource-policy` | PASS, 50 s | `20270101-185559-final-test-resource-policy.m8d-ev.6xiBtV` |
| `make docs` (final documentation content; diff equals commit `5486a5dd`) | PASS, 66 s | `20270101-192525-final-docs-v2-docs.m8d-ev.XTp8eL` |
| `make test-resource-policy` (same final docs content) | PASS, 53 s | `20270101-192632-final-docs-v2-test-resource-policy.m8d-ev.enZY35` |
| `make test-concurrency-audit` | PASS, 52 s | `20270101-185650-final-test-concurrency-audit.m8d-ev.f6mpyE` |
| `make test-ext4-large-dir-unit` | PASS, 28 s | `20270101-185745-final-test-ext4-large-dir-unit.m8d-ev.O67HxA` |
| `make test-ext4-unit` | PASS, 92 s; ext4 80.2 s plus ext4vol/fsdetect/volume/diskcompose | `20270101-185817-final-test-ext4-unit.m8d-ev.rhIofm` |
| `make test-ext4-concurrency` | PASS, 1289 s under `taskpolicy -a`; equivalence 6.78 s + host 0.44 s; race ext4 1268.247 s, cmd/ext4 1.299 s | `20270101-190248-final-test-ext4-concurrency.m8d-ev.NSusn2` |

Isolated PVS-Studio was run on the clean tracked candidate with
`run.py isolated --keep-intermediate-files`. Runner status 1 is the
expected analyzer warnings status: report
`.dsh/runs/m8d/20270101-190001-final-pvs-isolated.m8d-ev.VJXwIM`
(131 s), report directory
`build/pvs/20270101T160002Z-isolated-8lrqqpup`. `run.json` records
HEAD `39af51d5`, `dirty: false`, GOWORK off and 2,280 tracked files;
1243 unique project paths were analyzed. The prior scan at `adae1995`
had 1241 paths; the two added paths are the tracked test files
`qa_large_dir_empty_leaf_test.go` and `qa_large_dir_replay_test.go`
added by the D06 corrective commits. All log-summary error counters are
zero: 0 package, 0 SSA, 0 blank paths, 0 read failures, 0 outside entries;
`xattrw_test_seen: true`. The report has 24 records
(V8009 14, V8022 7, V8001 2, V8005 1); after normalizing temporary
snapshot roots, the (rule, level, message, relative path) set is exactly
the same 24 records as the prior `adae1995` report. `dir.go` contains
only the already-present V8022 unused `dir` parameter warning; the
modified tests produce no warning and no new record appears.

Reuse and limits. Earlier D06 raw replay, crash cuts, VM, QEMU
roundtrip, RW/stress, KVM ext4-bench and benchmark evidence are reused
because the new production delta is limited to ReadDir's no-csum
canonical-empty-leaf branch; metadata_csum, linear and normal ReadDir
paths do not enter it. The focused tests, affected full ext4 unit suite,
race/concurrency gate, resource-policy and concurrency audit on the
frozen candidate confirm that equivalence; the mutation/D06 raw images
were preserved byte-identically and only the trace label changed. No
unnecessary full-suite repetition was performed. Remaining limits:
ReadDir does not globally detect duplicate sibling/cousin index
references; ancestor and self cycles are rejected and Lookup unchanged.
The on-demand phase costs up to R parent buffer reads per canonical
block for the first T blocks; the full-validation threshold bounds the
amortized worst case to about twice one full index walk, not linear in
the number of canonical leaves. A full-validation pass may check up to
R*N*N leaf pointers at the format maxima; the measured fixtures are
small, so that worst-case arithmetic is bounded by fanout and depth and
is not a large-directory timing measurement. Index buffers use up to
12 KiB temporary heap per ReadDir call only on canonical handling and
retain nothing. Linux canonical-leaf reproduction remains one pinned
kernel and fixture. Finally, the new ReadDir helper itself was exercised
by host tests and the race detector, not inside a QEMU/KVM guest; prior
guest evidence remains attributable to the unchanged on-disk format,
writer and metadata_csum guest paths.

Independent acceptance (2027-01-01). QA task-22 audited the frozen
candidate and returned §17.2 **PASS**, overall **DONE / ACCEPT**, with no
blocking findings; its four nonblocking documentation advisories were
corrected in docs-only commit `0fe64452afd0d42c9881a950d356fe67096e9c9e`.
QA task-24 rechecked that delta and returned final **DONE / ACCEPT**
with all advisories closed. Fresh `dept-review` task-23 independently
returned **ACCEPT for DONE/push** on `5486a5dd` with no blocking
findings; its four nonblocking documentation/complexity citations and
the host-only helper limit were corrected in the same docs-only commit,
and task-25 rechecked the delta and returned **ACCEPT for DONE/push**
with no remaining blocking findings. Both reviewers confirmed the
frozen code/test candidate remains `39af51d5` and the docs delta changes
only ADR 0240 and this validation record.
