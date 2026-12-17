# ADR 0234: Session credentials and creation metadata

## Status

Accepted.

## Context

GoOS 0.4.0 introduces stable account identities (ADR 0233). This card delivers
the next step: a trusted immutable principal on VFS sessions, per-process Linux
credentials, creation metadata, and account-aware remote admission. The
security model does not change. Identity is data, not authority. A UID, GID,
group, account name, or key never widens a native capability, a VFS scope, or
an administrative grant.

## Decision

### 1. Trusted session identity

`kernel/vfs.SessionIdentity` holds the trusted principal a session carries:
the stable `AccountID`, the Unix `UID`, the `PrimaryGID`, and the 128-bit
database `Epoch`. It is separate from `Authority` and from native handles.

PID 1 installs it over the trusted control path. `GVFSCTL1` version 12 adds an
identity block to the `AddSession` control request
(`AddIdentitySessionRequest`); the ordinary data protocol has no field that can
set it. A zero identity is the identity-free system session: creation keeps the
legacy fixed ownership of UID 0 and GID 0 and the caller's documented default
mode. The account's supplementary groups, home, and name travel elsewhere, in
the root confinement, the environment, and the Linux credential snapshot.

The namespace stores identities per owner, parallel to authorities, and the
kernel VFS derives a creation context from the owner's identity when a session
creates an object.

### 2. Creation metadata

Creation carries a resolved context: the mode's low 12 bits and the owning UID
and primary GID. The Linux process computes the requested permission bits after
its umask; native callers use a documented default (0644 files, 0755
directories) or an explicit mode. Only trusted backend IPC carries the resolved
context; ordinary client wire never accepts UID or GID.

The context flows through four layers:

- `GVF1` version 17 adds a `Mode` field to open, create, and mkdir requests,
  with a flag that marks it authoritative.
- The kernel `Backend` gains an optional `CreationBackend` interface whose
  create, mkdir, and symlink methods take a `ramfs.CreateContext`. Backends that
  persist Unix metadata (ext4) implement it; FAT32 and RAMFS keep the legacy
  methods and present synthesized modes, never claiming persisted ownership.
- `GFSPRT01` version 15 carries the resolved context in create, mkdir, and
  symlink requests.
- ext4 computes final GID and directory SGID inheritance inside the same
  mutation: a child of a set-group-ID directory inherits the parent's GID, and
  a new directory also inherits the set-group-ID bit. No extra stat-then-create
  race exists.

Hard links and rename preserve existing ownership. `O_CREAT` on an existing
file never reassigns metadata; open, create, exclusive, and truncate stay one
atomic intent.

### 3. Linux credentials

`userspace/startup.Credentials` is the bounded credential snapshot: the
real/effective/saved UID/GID (equal at launch), the supplementary GIDs, the
stable account ID, and the database epoch. GST4 version 5 carries this block
after the string area. The kernel reads it at launch and stores it
in `ProcessState`, inherited across fork and exec and shared across threads.

`getuid`, `geteuid`, `getgid`, `getegid` report the snapshot.
`getgroups(0, NULL)` returns the required count, a short buffer fails EINVAL
without writing, and the supplementary GIDs copy out with validated pointers.
`setuid` and `setgid` are self no-ops and fail EPERM otherwise. The auxv
`AT_UID`, `AT_EUID`, `AT_GID`, `AT_EGID` carry the same numbers. An
identity-free legacy launch reports the explicit legacy identity, 1000:1000,
matching the pre-account behavior.

`umask` now applies at creation: the Linux bridge masks the requested mode
before it reaches the VFS. No double application happens because native
callers pass a resolved mode directly.

### 4. Account-aware remote admission

PID 1 holds a persistent identity lookup session. A worker authorizes a key
during the SSH handshake by asking PID 1 over the worker control channel; the
worker receives no lookup session, no identity-admin, and no wider grant.
Proof of possession stays in the pinned SSH library, which verifies the
signature after the callback.

At admission PID 1 revalidates the key and fetches the account from the current
committed snapshot, then binds the principal to the supervisor-controlled
session record. A disabled, missing, recreated, or revoked account fails
closed. A worker-supplied username or account ID never chooses grants.

Shell, exec, and SFTP share one account principal. SFTP roots at the validated
account home. Shell and exec receive a root-confined VFS authority carrying the
account's trusted `SessionIdentity`: the home is read-write and the program
tree is read-only so the shell can read the command index and resolve programs.
No other writable subtree is granted by default; additional storage is an
explicit trusted grant, empty by default, never a worker or client request.
Admission requires canonical directory entries below `/home` on one mount.
While an account VFS session is open, VFS refuses to move or remove its root
or an ancestor, including through another name for the same object. It also
refuses mount changes that overlap the root. PID 1 checks proposed homes
against homes retained by other admitted accounts, even after an account edit.
One account therefore cannot name another account's files
through the shell, its launched commands, or SFTP. A launched command's grants
are capped at the remote allowlist — scoped VFS, the terminal, and ordinary
networking roles — before any handle or service session opens, so an account
shell can never obtain identity, remote, hostname, block-check, network-admin,
resolver-admin, launch, or name-based grants. Program execution is
delegated to PID 1 through the exec channel. The remote shell can read
`system.shell.prompt` and the hosts table. It cannot change either or read
other configuration keys. Mount and unmount requests are local-only. Validation builds may grant `/mnt/w/<account>` while `/mnt/w` is
mounted as writable ext4. PID 1 closes the remote connections when that volume
is lost or before attaching or detaching it.

For legacy cutover, the local administrator passes the intended account name,
home and key file to `migrate NAME HOME AUTHORIZED_KEYS_PATH`. One identityd
commit records the account, home, validated keys and import marker. A connection
never triggers import. A repeat import reports `MIGRATE_EXISTS_OK` and leaves
the committed account unchanged. After the marker commits, the account
database is the sole account and key authority: listener startup and reload
neither read nor parse the legacy key file, the worker policy carries the
empty key set, GWORKER1 version 4 carries no legacy key path, and the
retired `KeyBegin`/`KeyCheck`/`KeyEnd` lease is denied without side effects, and legacy `remote key add/remove/list` is
retired with a non-success directing the administrator to `user key add/remove`
and `user show`. The obsolete PID 1 `KeySync` mirror is unsupported and has no
side effects.

### 5. Invariants

Identity is never authority. One mutation owner per writable filesystem holds.
Protocol changes bump versions, update history, and reject the previous
version in codec tests. Every new count, length, and allocation is bounded.

## Consequences

Account-backed creation writes real ownership and mode into ext4 and reports
them through `stat`; FAT32 and RAMFS keep presenting synthesized metadata.
Linux processes see credentials derived from their launch identity. Remote
sessions admit only accounts the identity database currently authorizes, and
their filesystem access stays scoped to the account home plus the bounded
positive grants (program tree read-only; extra storage is an explicit trusted
grant, empty by default).
