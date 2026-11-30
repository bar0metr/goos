//go:build goos_userspace

package main

import (
	"goos/internal/capability"
	"goos/internal/validation"
	"goos/kernel/clock"
	"goos/kernel/handle"
	"goos/kernel/ipc"
	"goos/kernel/kcall"
	"goos/kernel/ramfs"
	"goos/kernel/vfs"
	configproto "goos/userspace/config"
	execproto "goos/userspace/exec"
	"goos/userspace/identity"
	"goos/userspace/identityproto"
	supervisor "goos/userspace/init"
	syslog "goos/userspace/log"
	"goos/userspace/remoteapi"
	"goos/userspace/remotepolicy"
	"goos/userspace/runtime/sys"
	"goos/userspace/startup"
	userwait "goos/userspace/wait"
)

const remoteServiceName = "remoted"

// remotePrincipal is the bounded account principal a worker is bound to at
// admission. Identity is data, never authority: it selects the scoped grants
// and launch credentials, but a worker- or client-supplied name, key, or
// AccountID never widens them. It carries exactly what the launch and VFS
// session need; the database revision is retained for the admission record.
type remotePrincipal struct {
	AccountID  uint64
	Epoch      [16]byte
	Revision   uint64
	UID        uint32
	GID        uint32
	Groups     [identity.MaxSupplementaryGroups]uint32
	GroupCount uint8
	Home       [identity.MaxHome]byte
	HomeLen    uint8
	Name       [identity.MaxName]byte
	NameLen    uint8
}

// Worker slots are not supervisor services. A slot is reused only after its
// shell, jobs, processes, mappings, streams, and endpoints have been released.
type remoteWorker struct {
	id, owner             uint64
	process               handle.ID
	pid                   uint64
	control               handle.ID
	input, output, policy handle.ID
	limit                 uint8
	session               terminalSession
	tty                   handle.ID
	fill                  pendingFill
	opening               bool
	requestCorrelation    uint64
	mode                  remoteapi.ExecutionMode
	command               []byte
	commandSize           int
	sftpRoot              [remoteapi.MaxSFTPRoot]byte
	sftpRootSize          uint8
	grace                 supervisor.RemoteGrace
	// principal is the validated account principal bound at admission, and
	// principalBound says one is present. Every account session uses it.
	principal      remotePrincipal
	principalBound bool
	// pending is the bounded, one-use admission record an allowed handshake
	// probe issues. The signed OperationAuthenticate must present its token,
	// name and key; PID 1 consumes it exactly once.
	pending remoteAdmission
}

// remoteAdmission is PID 1's outstanding handshake authorization record. It is
// bound to this worker, the probed identity, and the one-use token, and it is
// cleared on teardown and on the first matching signed authentication.
type remoteAdmission struct {
	valid    bool
	token    uint64
	username [remoteapi.MaxUsername]byte
	userSize uint8
	key      [32]byte
	epoch    [16]byte
	account  uint64
}

// remoteAdmissionTokens is PID 1's monotone one-use token counter. A token is
// never reused, so a replayed or stale token cannot match an outstanding
// record.
var remoteAdmissionTokens uint64

var (
	remoteRegistry       supervisor.RemoteRegistry
	remoteWorkers        [remoteapi.MaxWorkers]remoteWorker
	remoteCommands       [remoteapi.MaxWorkers][remoteapi.MaxCommand]byte
	remoteOwner          uint64
	remoteControl        handle.ID
	remoteProcess        handle.ID
	remoteCountsPending  bool
	remoteCountsDeadline uint64
	// remoteStopPending delays stopping the service after the VFS died, so that
	// SSH workers can close their SFTP channels properly. It ends by this
	// deadline even if a peer never answers.
	remoteStopPending  bool
	remoteStopDeadline uint64
)

func remoteSession(session *terminalSession) *remoteWorker {
	for index := range remoteWorkers {
		worker := &remoteWorkers[index]
		if worker.id != 0 && &worker.session == session {
			return worker
		}
	}
	return nil
}

func startRemote(ticks uint64) {
	if boot.Mode() != supervisor.ModeNormal {
		return
	}
	if _, found := manager.Snapshot(netServiceName); !found {
		return
	}
	if manager.Register(supervisor.Definition{Name: remoteServiceName, Executable: supervisor.ServicePath(remoteServiceName, boot.Mode()),
		Dependencies: []string{"vfs", "config", netServiceName}, Restart: supervisor.RestartAlways,
		Capabilities: []supervisor.Capability{{Name: "log", Handle: logDeviceHandle, Type: handle.TypeDevice, Rights: capability.Write}}}) != supervisor.StatusOK {
		return
	}
	manager.StartReady(ticks+supervisor.RestartBackoff, launchService)
}

// Each listener launch receives new brokers and a control endpoint. Only the
// listener has this endpoint; workers get independently created channels.
func prepareRemoteGrants(spec *supervisor.LaunchSpec) bool {
	resetRemoteKeyGuard()
	closeRemoteWorkers()
	closeOpen(remoteControl)
	remoteControl = 0
	var control [2]uint64
	if !createChannel(&control) {
		return false
	}
	files, reason := openRemoteAuthority()
	if reason != "" {
		closePair(control)
		return false
	}
	settings, ok := openConfigSession("system.remote.", configproto.Read)
	if !ok {
		closePair(control)
		closeOpen(files)
		return false
	}
	tcp, ok := openTCPSession()
	if !ok {
		closePair(control)
		closeOpen(files)
		closeOpen(settings)
		return false
	}
	grants := []supervisor.Capability{
		{Name: "control", Handle: handle.ID(control[1]), Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true},
		{Name: "vfs", Handle: files, Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true},
		{Name: "config", Handle: settings, Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true},
		{Name: "tcp", Handle: tcp[0], Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true},
		{Name: "tcp-tx", Handle: tcp[1], Type: handle.TypeMemory, Rights: capability.Read | capability.Write, Consume: true},
		{Name: "tcp-rx", Handle: tcp[2], Type: handle.TypeMemory, Rights: capability.Read, Consume: true},
	}
	for _, grant := range grants {
		spec.Capabilities[spec.CapabilityCount] = grant
		spec.CapabilityCount++
	}
	remoteControl = handle.ID(control[0])
	return true
}

func abortRemoteGrants(spec *supervisor.LaunchSpec) {
	for index := 1; index < int(spec.CapabilityCount); index++ {
		closeOpen(spec.Capabilities[index].Handle)
	}
	closeOpen(remoteControl)
	remoteControl = 0
}

func pollRemoteListener() {
	message, status := receiveNow(remoteControl)
	if status == ipc.StatusNotFound || status == ipc.StatusTimeout {
		return
	}
	if status != ipc.StatusOK {
		closeRemoteWorkers()
		closeOpen(remoteControl)
		remoteControl = 0
		return
	}
	if remoteKeyControl(&message) {
		return
	}
	var request remoteapi.WorkerRequest
	if !remoteapi.DecodeWorkerRequest(&message, &request) {
		closeMessageHandles(&message)
		return
	}
	if request.Operation == remoteapi.WorkerAuthority {
		remoteAuthority(&request, message.Correlation)
		return
	}
	if request.Operation == remoteapi.WorkerClose {
		for index := range remoteWorkers {
			if remoteWorkers[index].id == request.Worker {
				closeRemoteWorker(&remoteWorkers[index])
				replyWorker(request.Operation, request.Worker, remoteapi.ResultOK, message.Correlation)
				return
			}
		}
		replyWorker(request.Operation, request.Worker, remoteapi.ResultNotFound, message.Correlation)
		return
	}
	worker := freeRemoteWorker()
	if worker == nil || remoteStopPending || remoteTasks()+1 > supervisor.RemoteTaskLimit {
		closeMessageHandles(&message)
		replyWorker(request.Operation, 0, remoteapi.ResultLimit, message.Correlation)
		return
	}
	var sftpRoot [remoteapi.MaxSFTPRoot]byte
	policy, limit, sftpRootSize, valid := copyRemotePolicy(message.Handles[0], &sftpRoot)
	closeOpen(message.Handles[0])
	message.Handles[0] = 0
	if !valid {
		closeMessageHandles(&message)
		replyWorker(request.Operation, 0, remoteapi.ResultInvalidArgument, message.Correlation)
		return
	}
	if remoteOwner == ^uint64(0) {
		closeOpen(policy)
		closeMessageHandles(&message)
		replyWorker(request.Operation, 0, remoteapi.ResultLimit, message.Correlation)
		return
	}
	remoteOwner++
	id, result := remoteRegistry.Admit(remoteOwner, uint64(policy))
	if result != remoteapi.ResultOK {
		closeOpen(policy)
		closeMessageHandles(&message)
		replyWorker(request.Operation, 0, result, message.Correlation)
		return
	}
	*worker = remoteWorker{id: id, owner: remoteOwner, policy: policy, limit: limit, requestCorrelation: message.Correlation, sftpRoot: sftpRoot, sftpRootSize: sftpRootSize}
	notifyRemoteCounts()
	if !beginRemoteImage(worker, []byte(supervisor.ServicePath("remoted-worker", boot.Mode()))) {
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
	}
}

func freeRemoteWorker() *remoteWorker {
	for index := range remoteWorkers {
		if remoteWorkers[index].id == 0 {
			return &remoteWorkers[index]
		}
	}
	return nil
}

func replyWorker(operation remoteapi.WorkerOperation, id uint64, result remoteapi.Result, requestCorrelation uint64) bool {
	var message ipc.Message
	return remoteControl != 0 && remoteapi.EncodeWorkerReply(&remoteapi.WorkerReply{Operation: operation, Worker: id, Result: result}, requestCorrelation, &message) && sendMessage(uint64(remoteControl), message)
}

func closeMessageHandles(message *ipc.Message) {
	for index := 0; index < int(message.HandleCount) && index < len(message.Handles); index++ {
		closeOpen(message.Handles[index])
		message.Handles[index] = 0
	}
}

func beginRemoteImage(worker *remoteWorker, path []byte) bool {
	if worker.fill.session != 0 {
		return false
	}
	fill, status := beginSource(path)
	if status != supervisor.LaunchOK {
		return false
	}
	worker.fill = fill
	return true
}

func completeRemoteFill(worker *remoteWorker) {
	pending := worker.fill
	worker.fill = pendingFill{}
	message, status := receiveNow(pending.session)
	executable, result := finishSource(pending, message, status)
	if result != supervisor.LaunchOK {
		syslog.Warn("remote executable preparation failed", syslog.Uint("status", uint64(result)), syslog.Uint("session", worker.id))
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	if worker.opening && worker.mode == remoteapi.ModeSFTP {
		launchRemoteSFTP(worker, executable)
	} else if worker.opening {
		launchRemoteShell(worker, executable)
	} else {
		launchRemoteWorker(worker, executable)
	}
	closeExecutable(executable)
}

func launchRemoteWorker(worker *remoteWorker, executable supervisor.Executable) {
	var pair [2]uint64
	if !createChannel(&pair) {
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	worker.control = handle.ID(pair[0])
	defer closeOpen(handle.ID(pair[1]))
	var signer [2]uint64
	if !createChannel(&signer) {
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	defer closeOpen(handle.ID(signer[0]))
	defer closeOpen(handle.ID(signer[1]))
	var input, output [2]uint64
	if !createStream(&input) {
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	if !createStream(&output) {
		closePair(input)
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	worker.input, worker.output = handle.ID(input[0]), handle.ID(output[1])
	defer closeOpen(handle.ID(input[1]))
	defer closeOpen(handle.ID(output[0]))
	grants := []supervisor.Capability{
		{Name: "control", Handle: handle.ID(pair[1]), Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true},
		{Name: "input", Handle: worker.input, Type: handle.TypeStream, Rights: capability.Read | capability.Wait, Consume: true},
		{Name: "output", Handle: worker.output, Type: handle.TypeStream, Rights: capability.Write | capability.Wait, Consume: true},
		{Name: "policy", Handle: worker.policy, Type: handle.TypeMemory, Rights: capability.Read, Consume: true},
		{Name: "signer", Handle: handle.ID(signer[1]), Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true},
		{Name: "log", Handle: logDeviceHandle, Type: handle.TypeDevice, Rights: capability.Write},
	}
	event, result := launchRemoteExecutable(executable, "remoted-worker", grants, false, nil, nil)
	if result != supervisor.LaunchOK {
		closeOpen(handle.ID(pair[1]))
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	worker.process, worker.pid = event.ProcessHandle, event.Process
	worker.input, worker.output, worker.policy = 0, 0, 0
	var reply ipc.Message
	if !remoteapi.EncodeWorkerLaunchReply(&remoteapi.WorkerReply{Operation: remoteapi.WorkerLaunch, Worker: worker.id, Result: remoteapi.ResultOK}, []handle.ID{handle.ID(input[1]), handle.ID(output[0]), handle.ID(signer[0])}, worker.requestCorrelation, &reply) || !sendMessage(uint64(remoteControl), reply) {
		closeRemoteWorker(worker)
	}
	worker.requestCorrelation = 0
	notifyRemoteCounts()
}

// consumeAdmission accepts exactly the outstanding record for this worker and
// clears it, so a second Authenticate with the same token fails. A mismatched
// token, name or key also clears the record: an uncertain admission never
// leaves a reusable authorization behind.
func (worker *remoteWorker) consumeAdmission(token uint64, username []byte, key [32]byte) (remoteAdmission, bool) {
	pending := worker.pending
	worker.pending = remoteAdmission{}
	if !pending.valid || token == 0 || token != pending.token || key != pending.key ||
		int(pending.userSize) != len(username) {
		return remoteAdmission{}, false
	}
	for index := 0; index < len(username); index++ {
		if username[index] != pending.username[index] {
			return remoteAdmission{}, false
		}
	}
	return pending, true
}

// resolveRemotePrincipal revalidates the username+key against the current
// committed identity snapshot and returns the full principal candidate. It
// never mutates the worker: the caller installs the candidate only after the
// registry Authenticate commits. A disabled, missing, removed-key, recreated,
// corrupt or unavailable account fails closed, and a worker-supplied name or
// AccountID never chooses the grant: the whole decision is re-derived from the
// identity database at admission.
func resolveRemotePrincipal(username []byte, key [32]byte, pendingEpoch [16]byte, pendingAccount uint64) (remotePrincipal, remoteapi.Result) {
	// One coherent authorize-and-resolve: the key authorization and the
	// principal record come from the same committed snapshot, so a concurrent
	// key removal or account change cannot authorize one state and bind another.
	record, result := identityAuthorizeAndResolve(username, key)
	if result != identityproto.ResultOK {
		if result == identityproto.ResultUnavailable || result == identityproto.ResultUnprovisioned {
			return remotePrincipal{}, remoteapi.ResultUnavailable
		}
		return remotePrincipal{}, remoteapi.ResultPermissionDenied
	}
	// The probed record must still be the same identity in the same database
	// epoch; a changed epoch or AccountID means deletion and recreation, which
	// fails the outstanding admission even if the same key was re-added.
	if record.Epoch != pendingEpoch || record.AccountID != pendingAccount {
		return remotePrincipal{}, remoteapi.ResultPermissionDenied
	}
	if record.Kind != identityproto.RecordAccount || !record.Enabled || record.AccountID == 0 ||
		record.UID == 0 || record.GID == 0 || len(record.Name) == 0 || len(record.Home) == 0 ||
		len(record.Name) > identity.MaxName || len(record.Home) > identity.MaxHome ||
		len(record.Groups) > identity.MaxSupplementaryGroups ||
		!remotepolicy.ValidSFTPRoot(string(record.Home)) {
		return remotePrincipal{}, remoteapi.ResultPermissionDenied
	}
	principal := remotePrincipal{
		AccountID:  record.AccountID,
		Epoch:      record.Epoch,
		Revision:   record.Revision,
		UID:        record.UID,
		GID:        record.GID,
		GroupCount: uint8(len(record.Groups)),
	}
	copy(principal.Groups[:], record.Groups)
	principal.HomeLen = uint8(copy(principal.Home[:], record.Home))
	principal.NameLen = uint8(copy(principal.Name[:], record.Name))
	return principal, remoteapi.ResultOK
}

// principalSessionIdentity is the trusted immutable VFS principal a session
// carries. It stays separate from the scoped authority; the UID/GID grant
// nothing by themselves.
func principalSessionIdentity(principal *remotePrincipal) vfs.SessionIdentity {
	return vfs.SessionIdentity{AccountID: principal.AccountID, UID: principal.UID, PrimaryGID: principal.GID, Epoch: principal.Epoch}
}

// remoteShellAuthority is the restricted VFS authority of a shell or exec
// session: the validated account home read-write (its root), the program tree
// read-only so the shell can read the command index and resolve programs, and
// an explicitly granted additional storage path read-write when extra is
// non-empty (ADR 0234). No other writable subtree is granted; the extra grant
// is assigned by local administration and is empty by default.
func remoteShellAuthority(home, extra []byte) (vfs.Authority, bool) {
	authority, ok := vfs.RootedAuthority(home)
	if !ok {
		return authority, false
	}
	authority.Positives[0].Rights = vfs.Read
	authority.Positives[0].Size = uint8(copy(authority.Positives[0].Path[:], []byte("/system")))
	authority.PositiveCount = 1
	if len(extra) != 0 {
		if len(extra) > vfs.MaxRootPath || !vfs.ValidRootPath(extra) {
			return vfs.Authority{}, false
		}
		authority.Positives[1].Rights = vfs.Read | vfs.Write
		authority.Positives[1].Size = uint8(copy(authority.Positives[1].Path[:], extra))
		authority.PositiveCount = 2
	}
	return authority, true
}

// remoteAccountGrant returns the additional storage grant for an admitted
// account. Production grants nothing: the default is empty. The validation
// build assigns each account the bounded per-account path /mnt/w/<name> so the
// identity-session gate can exercise ext4 ownership without a production-wide
// writable default.
func remoteAccountGrant(principal *remotePrincipal) []byte {
	if !validation.Enabled || principal == nil || principal.NameLen == 0 {
		return nil
	}
	path := make([]byte, 0, len("/mnt/w/")+int(principal.NameLen))
	path = append(path, "/mnt/w/"...)
	path = append(path, principal.Name[:principal.NameLen]...)
	return path
}

// openAccountSession asks the VFS for a session with a scoped authority and a
// trusted principal. It is the account-aware equivalent of
// openRemoteAuthoritySession and installs the SessionIdentity the kernel uses
// for creation metadata (ADR 0234).
func openAccountSession(authority vfs.Authority, identity vfs.SessionIdentity) (handle.ID, string) {
	var pair [2]uint64
	if !createChannel(&pair) {
		return 0, "REMOTE_ACCOUNT_CHANNEL_FAILED"
	}
	correlation++
	request, ok := vfs.AddIdentitySessionRequest(handle.ID(pair[1]), authority, identity, correlation)
	if !ok {
		closePair(pair)
		return 0, "REMOTE_ACCOUNT_SEND_FAILED"
	}
	result, status, sent := filesystemRequests.Control(handle.ID(vfsControlHandle), &request, vfsSessionDeadline)
	if !sent {
		closePair(pair)
		return 0, "REMOTE_ACCOUNT_SEND_FAILED"
	}
	if status != ipc.StatusOK || result != vfs.StatusOK {
		closeOpen(handle.ID(pair[0]))
		return 0, "REMOTE_ACCOUNT_REFUSED"
	}
	return handle.ID(pair[0]), ""
}

func launchRemoteExecutable(executable supervisor.Executable, name string, grants []supervisor.Capability, shell bool, command []byte, principal *remotePrincipal) (supervisor.LifecycleEvent, supervisor.LaunchStatus) {
	slot, staging := stagingSlot()
	variables := 0
	if shell {
		variables = 2
	}
	account := principal != nil
	if account {
		variables += 3
	}
	arguments := 1
	if len(command) != 0 {
		arguments = 3
		if !shell {
			arguments = 2
		}
	}
	writer := startup.NewWriter(staging, arguments, variables, len(grants))
	writer.Command([]byte(name))
	// An account shell is rooted at its home, so its working directory must be
	// inside that root for the shell's own initial VFS check to pass.
	cwd := []byte("/")
	if account {
		cwd = principal.Home[:principal.HomeLen]
	}
	writer.CWD(cwd)
	writer.Argument([]byte(name))
	if len(command) != 0 {
		if shell {
			writer.Argument([]byte("-c"))
		}
		writer.Argument(command)
	}
	if shell {
		writer.Variable([]byte("PATH"), []byte(supervisor.SearchPath(boot.Mode())))
		writer.Variable([]byte("GOOS_SESSION"), []byte("remote"))
	}
	if account {
		writer.Variable([]byte("HOME"), principal.Home[:principal.HomeLen])
		writer.Variable([]byte("USER"), principal.Name[:principal.NameLen])
		writer.Variable([]byte("LOGNAME"), principal.Name[:principal.NameLen])
		credentials := startup.Credentials{UID: principal.UID, GID: principal.GID, AccountID: principal.AccountID, Epoch: principal.Epoch, GroupCount: principal.GroupCount}
		copy(credentials.Groups[:], principal.Groups[:principal.GroupCount])
		writer.Credentials(credentials)
	}
	for _, grant := range grants {
		writer.Handle([]byte(grant.Name), 0)
	}
	data, ok := writer.Finish()
	if !ok {
		return supervisor.LifecycleEvent{}, supervisor.LaunchArgumentsTooLong
	}
	return requestLaunch(executable, name, grants, supervisor.ProfileNormal, slot, uint32(len(data)))
}

func pollRemoteWorker(worker *remoteWorker) {
	message, status := receiveNow(worker.control)
	if status == ipc.StatusNotFound || status == ipc.StatusTimeout {
		return
	}
	if status != ipc.StatusOK {
		closeRemoteWorker(worker)
		return
	}
	var request remoteapi.Request
	if !remoteapi.DecodeRequest(&message, &request) {
		closeMessageHandles(&message)
		closeRemoteWorker(worker)
		return
	}
	defer closeMessageHandles(&message)
	result := remoteapi.ResultInvalidArgument
	switch request.Operation {
	case remoteapi.OperationAuthorizeKey:
		// Key authorization during the SSH handshake. The reply is only a
		// decision, never a session or a grant; admission revalidates against
		// the same committed snapshot at OperationAuthenticate. The reply
		// codec carries only OK or PermissionDenied, so an unavailable store
		// denies (fail closed) here and is reported at admission. The account
		// database is the sole authority: the legacy import is an explicit
		// local command, never triggered by an incoming connection.
		if record, resolved := identityAuthorizeAndResolve(request.Username[:request.UserSize], request.Key); resolved == identityproto.ResultOK {
			remoteAdmissionTokens++
			worker.pending = remoteAdmission{valid: true, token: remoteAdmissionTokens, userSize: request.UserSize,
				key: request.Key, epoch: record.Epoch, account: record.AccountID}
			copy(worker.pending.username[:], request.Username[:request.UserSize])
			result = remoteapi.ResultOK
		} else {
			worker.pending = remoteAdmission{}
			result = remoteapi.ResultPermissionDenied
		}
	case remoteapi.OperationAuthenticate:
		// Accept only the matching outstanding record, consume it once, then
		// revalidate the same identity against the current committed snapshot.
		// The probe's allowed reply is never sufficient for admission. The
		// principal is installed exactly once, only after the registry
		// Authenticate commits, so a rejected transition never leaves a
		// partially admitted worker.
		pending, ok := worker.consumeAdmission(request.Token, request.Username[:request.UserSize], request.Key)
		if !ok {
			result = remoteapi.ResultPermissionDenied
			break
		}
		principal, resolve := resolveRemotePrincipal(request.Username[:request.UserSize], request.Key, pending.epoch, pending.account)
		if resolve != remoteapi.ResultOK {
			result = resolve
			break
		}
		result = remoteRegistry.Authenticate(worker.id, worker.owner, int(worker.limit))
		if result != remoteapi.ResultOK {
			break
		}
		worker.principal = principal
		worker.principalBound = true
		notifyRemoteCounts()
	case remoteapi.OperationOpen:
		if !worker.principalBound {
			result = remoteapi.ResultPermissionDenied
			break
		}
		result = remoteRegistry.CheckOpen(worker.id, worker.owner, request.Mode, request.Geometry)
		if result != remoteapi.ResultOK {
			break
		}
		if remoteTasks()+1 > supervisor.RemoteTaskLimit {
			result = remoteapi.ResultLimit
			break
		}
		if request.Mode == remoteapi.ModeExec && !copyRemoteCommand(worker, &request) {
			closeMessageHandles(&message)
			result = remoteapi.ResultInvalidArgument
			break
		}
		closeMessageHandles(&message)
		result = remoteRegistry.BeginOpenMode(worker.id, worker.owner, request.Mode, request.Geometry)
		if result == remoteapi.ResultOK {
			worker.mode = request.Mode
			if request.Mode == remoteapi.ModeTerminal {
				remoteGeometry(&worker.session, request.Geometry)
			}
			worker.opening = true
			worker.requestCorrelation = message.Correlation
			image := "shell"
			if request.Mode == remoteapi.ModeSFTP {
				image = "sftpd"
			}
			if !beginRemoteImage(worker, []byte(supervisor.ServicePath(image, boot.Mode()))) {
				failRemoteOpen(worker, remoteapi.ResultUnavailable)
			}
			return
		}
	case remoteapi.OperationGeometry:
		if request.Session != worker.id {
			result = remoteapi.ResultNotFound
			break
		}
		result = remoteRegistry.Resize(worker.id, worker.owner, request.Geometry)
		if result == remoteapi.ResultOK {
			remoteGeometry(&worker.session, request.Geometry)
		}
	case remoteapi.OperationClose:
		if request.Session != worker.id {
			result = remoteapi.ResultNotFound
			break
		}
		replyRemote(worker, request.Operation, remoteapi.ResultOK, nil, message.Correlation)
		closeRemoteWorker(worker)
		return
	}
	if !replyRemote(worker, request.Operation, result, nil, message.Correlation) {
		closeRemoteWorker(worker)
	}
}

func replyRemote(worker *remoteWorker, operation remoteapi.Operation, result remoteapi.Result, attachments []handle.ID, requestCorrelation uint64) bool {
	var reply ipc.Message
	mode := remoteapi.ModeTerminal
	if operation == remoteapi.OperationOpen {
		mode = worker.mode
	}
	session := worker.id
	token := uint64(0)
	if operation == remoteapi.OperationAuthorizeKey {
		session = 0
		if result == remoteapi.ResultOK {
			token = worker.pending.token
		}
	}
	return remoteapi.EncodeReply(&remoteapi.Reply{Operation: operation, Result: result, Session: session, Mode: mode, Token: token}, attachments, requestCorrelation, &reply) && sendMessage(uint64(worker.control), reply)
}

func launchRemoteShell(worker *remoteWorker, executable supervisor.Executable) {
	session := &worker.session
	session.execMode = worker.mode == remoteapi.ModeExec
	var tty, exec [2]uint64
	if !createStream(&session.output) || !createChannel(&exec) || worker.mode == remoteapi.ModeTerminal && !createChannel(&tty) || worker.mode == remoteapi.ModeExec && (!createStream(&session.input) || !createStream(&session.errorOutput)) {
		syslog.Warn("remote shell channel allocation failed", syslog.Uint("session", worker.id))
		closePair(tty)
		closePair(exec)
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	worker.tty = handle.ID(tty[1])
	session.execClient, session.execServer = handle.ID(exec[0]), exec[1]
	page, status := sys.MemoryCreate(execproto.AreaSize / 4096)
	if status != kcall.StatusOK {
		syslog.Warn("remote shell page allocation failed", syslog.Uint("status", uint64(status)), syslog.Uint("session", worker.id))
		closeOpen(handle.ID(tty[0]))
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	session.pageHandle = page
	base, size, status := sys.MemoryMapAnywhere(page, true)
	if status != kcall.StatusOK || size < execproto.AreaSize {
		syslog.Warn("remote shell page mapping failed", syslog.Uint("status", uint64(status)), syslog.Uint("session", worker.id))
		if status == kcall.StatusOK {
			sys.VMUnmap(base, size)
		}
		closeOpen(handle.ID(tty[0]))
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	session.page = sys.Window(base, execproto.AreaSize)
	session.pageBase, session.pageSize = base, size
	// The shell's VFS session is root-confined to the validated account home
	// with the additional-volume root as the only shared writable grant, so
	// one account cannot name another account's files. Program execution is
	// delegated to PID 1 through the exec channel. The trusted SessionIdentity
	// makes the shell's own creations use the account's UID and GID.
	home := worker.principal.Home[:worker.principal.HomeLen]
	authority, valid := remoteShellAuthority(home, remoteAccountGrant(&worker.principal))
	if !valid {
		syslog.Warn("remote shell home root invalid", syslog.Uint("session", worker.id))
		closeOpen(handle.ID(tty[0]))
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	files, reason := openAccountSession(authority, principalSessionIdentity(&worker.principal))
	if reason != "" {
		syslog.Warn("remote shell filesystem session failed", syslog.Str("reason", reason), syslog.Uint("session", worker.id))
		closeOpen(handle.ID(tty[0]))
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	settings, _ := openConfigSession("", configproto.Read|configproto.HostsRead)
	grants := []supervisor.Capability{
		{Name: "stdout", Handle: handle.ID(session.output[1]), Type: handle.TypeStream, Rights: capability.Write | capability.Wait},
		{Name: "log", Handle: logDeviceHandle, Type: handle.TypeDevice, Rights: capability.Read},
		{Name: "vfs", Handle: files, Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true},
		{Name: "exec", Handle: session.execClient, Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true},
		{Name: "execpage", Handle: page, Type: handle.TypeMemory, Rights: capability.Read | capability.Write},
	}
	if session.execMode {
		grants = append(grants, supervisor.Capability{Name: "stdin", Handle: handle.ID(session.input[0]), Type: handle.TypeStream, Rights: capability.Read | capability.Wait}, supervisor.Capability{Name: "stderr", Handle: handle.ID(session.errorOutput[1]), Type: handle.TypeStream, Rights: capability.Write | capability.Wait})
	} else {
		grants = append(grants, supervisor.Capability{Name: "tty", Handle: handle.ID(tty[0]), Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true})
	}
	if settings != 0 {
		grants = append(grants, supervisor.Capability{Name: "config", Handle: settings, Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true})
	}
	event, result := launchRemoteExecutable(executable, "shell", grants, true, worker.command[:worker.commandSize], &worker.principal)
	if result != supervisor.LaunchOK {
		syslog.Warn("remote shell launch failed", syslog.Uint("status", uint64(result)), syslog.Uint("session", worker.id))
		closeOpen(files)
		closeOpen(settings)
		closeOpen(handle.ID(tty[0]))
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	session.shellProcess, session.shellPID = event.ProcessHandle, event.Process
	session.execClient = 0
	session.principal, session.principalBound = worker.principal, true
	session.active = true
	attachments := []handle.ID{worker.tty, handle.ID(session.output[0])}
	if session.execMode {
		attachments = []handle.ID{handle.ID(session.input[1]), handle.ID(session.output[0]), handle.ID(session.errorOutput[0])}
	}
	if remoteRegistry.CommitOpen(worker.id, worker.owner) != remoteapi.ResultOK || !replyRemote(worker, remoteapi.OperationOpen, remoteapi.ResultOK, attachments, worker.requestCorrelation) {
		closeRemoteWorker(worker)
		return
	}
	worker.tty = 0
	session.output[0] = 0
	if session.execMode {
		session.input[1] = 0
		session.errorOutput[0] = 0
	}
	clear(worker.command[:])
	worker.commandSize = 0
	worker.opening = false
	worker.requestCorrelation = 0
}

// launchRemoteSFTP starts the fixed sftpd image with its two streams and a VFS
// session rooted at the admitted account home. It grants no terminal,
// launcher, configuration, network, or signing authority. The process is the
// session's "shell" for reaping, so every path that ends a connection ends it
// too.
func launchRemoteSFTP(worker *remoteWorker, executable supervisor.Executable) {
	session := &worker.session
	session.execMode = true
	// SFTP is rooted exactly at the validated account home; it never accepts
	// a worker-, client- or legacy-configuration-chosen root.
	root := worker.principal.Home[:worker.principal.HomeLen]
	authority, valid := vfs.RootedAuthority(root)
	if !valid || !createStream(&session.output) || !createStream(&session.input) {
		syslog.Warn("remote SFTP stream allocation failed", syslog.Uint("session", worker.id))
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	files, reason := openAccountSession(authority, principalSessionIdentity(&worker.principal))
	if reason != "" {
		syslog.Warn("remote SFTP filesystem session failed", syslog.Str("reason", reason), syslog.Uint("session", worker.id))
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	stat, ok := callSession(files, vfs.Request{Operation: vfs.OperationStat, Path: root})
	if !ok || stat.Status != vfs.StatusOK || stat.Kind != ramfs.KindDirectory {
		syslog.Warn("remote SFTP root is not a directory", syslog.Uint("session", worker.id))
		closeOpen(files)
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	grants := []supervisor.Capability{
		{Name: "stdin", Handle: handle.ID(session.input[0]), Type: handle.TypeStream, Rights: capability.Read | capability.Wait},
		{Name: "stdout", Handle: handle.ID(session.output[1]), Type: handle.TypeStream, Rights: capability.Write | capability.Wait},
		{Name: "vfs", Handle: files, Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true},
		{Name: "log", Handle: logDeviceHandle, Type: handle.TypeDevice, Rights: capability.Write},
	}
	event, result := launchRemoteExecutable(executable, "sftpd", grants, false, root, &worker.principal)
	if result != supervisor.LaunchOK {
		syslog.Warn("remote SFTP launch failed", syslog.Uint("status", uint64(result)), syslog.Uint("session", worker.id))
		closeOpen(files)
		failRemoteOpen(worker, remoteapi.ResultUnavailable)
		return
	}
	session.shellProcess, session.shellPID = event.ProcessHandle, event.Process
	session.active = true
	attachments := []handle.ID{handle.ID(session.input[1]), handle.ID(session.output[0])}
	if remoteRegistry.CommitOpen(worker.id, worker.owner) != remoteapi.ResultOK || !replyRemote(worker, remoteapi.OperationOpen, remoteapi.ResultOK, attachments, worker.requestCorrelation) {
		closeRemoteWorker(worker)
		return
	}
	session.input[1], session.output[0] = 0, 0
	worker.opening = false
	worker.requestCorrelation = 0
}

func failRemoteOpen(worker *remoteWorker, result remoteapi.Result) {
	if worker.opening {
		replyRemote(worker, remoteapi.OperationOpen, result, nil, worker.requestCorrelation)
	} else {
		replyWorker(remoteapi.WorkerLaunch, 0, result, worker.requestCorrelation)
	}
	closeRemoteWorker(worker)
}

// releaseRemoteShell reaps every command before dropping the output writer.
// The worker retains the reader until all queued output has been sent.
func releaseRemoteShell(worker *remoteWorker) uint64 {
	session := &worker.session
	releaseSessionResize(session)
	if session.shellProcess != 0 {
		remoteKill(session.shellProcess)
	}
	for index := range execJobs {
		job := &execJobs[index]
		if !job.active || job.session != session {
			continue
		}
		job.orphaned = true
		remoteKill(job.launcher.child)
		if job.preparing {
			dropFill(&job.fill)
			releasePrepared(job)
			closeLauncher(&job.launcher)
			resetRemoteJob(job)
			continue
		}
		for _, process := range job.job.Processes() {
			if process != 0 {
				remoteKill(process)
			}
		}
	}
	// Kill all stages before waiting for any one of them.
	for index := range execJobs {
		job := &execJobs[index]
		if !job.active || job.session != session {
			continue
		}
		for {
			process, pending := job.job.Next()
			if !pending {
				break
			}
			job.job.Complete(remoteWait(process))
		}
		closeLauncher(&job.launcher)
		resetRemoteJob(job)
	}

	code := uint64(0)
	if session.shellProcess != 0 {
		code = remoteWait(session.shellProcess)
	}
	resources := supervisor.RemoteResources{Mapping: session.pageBase, MappingSize: session.pageSize,
		Handles: [10]handle.ID{handle.ID(session.execServer), session.execClient, handle.ID(session.output[0]), handle.ID(session.output[1]), worker.tty, session.pageHandle, handle.ID(session.input[0]), handle.ID(session.input[1]), handle.ID(session.errorOutput[0]), handle.ID(session.errorOutput[1])}}
	if !resources.Release(nativeRemoteReleaser{}) {
		fatal("INIT_REMOTE_RELEASE_FAILED\n")
	}
	*session = terminalSession{}
	worker.tty = 0
	return code
}

func closeRemoteWorker(worker *remoteWorker) {
	if worker.id == 0 {
		return
	}
	// Teardown clears any outstanding admission token so a closed connection
	// can never be resumed.
	worker.pending = remoteAdmission{}
	remoteRegistry.BeginClose(worker.id, worker.owner)
	remoteKill(worker.process)
	releaseRemoteShell(worker)
	if worker.process != 0 {
		remoteWait(worker.process)
	}
	if worker.fill.session != 0 {
		dropFill(&worker.fill)
	}
	resources := supervisor.RemoteResources{Handles: [10]handle.ID{worker.control, worker.input, worker.output, worker.policy}}
	if !resources.Release(nativeRemoteReleaser{}) {
		fatal("INIT_REMOTE_RELEASE_FAILED\n")
	}
	remoteRegistry.FinishClose(worker.id, worker.owner)
	clear(worker.command)
	*worker = remoteWorker{}
	notifyRemoteCounts()
	if remoteStopPending && !remoteSFTPActive() {
		remoteStopDeadline, _ = sys.ClockRead()
	}
}

func remoteSFTPActive() bool {
	for index := range remoteWorkers {
		if remoteWorkers[index].id != 0 && remoteWorkers[index].mode == remoteapi.ModeSFTP {
			return true
		}
	}
	return false
}

// remoteVFSExited ends SFTP sessions whose filesystem session has just died. A
// request in progress fails, an idle one would learn nothing, and neither may
// keep running against old handles. Each worker sees its sftpd exit and closes
// the SSH channel, and the service stops once they have finished.
func remoteVFSExited() {
	if !remoteSFTPActive() {
		stopRemoteService()
		return
	}
	for index := range remoteWorkers {
		worker := &remoteWorkers[index]
		if worker.id != 0 && worker.mode == remoteapi.ModeSFTP && worker.session.shellProcess != 0 {
			remoteKill(worker.session.shellProcess)
		}
	}
	now, _ := sys.ClockRead()
	remoteStopPending, remoteStopDeadline = true, now+5*clock.TicksPerSecond
}

func injectRemoteSignerFault() bool {
	if !validation.Enabled {
		return false
	}
	for index := range remoteWorkers {
		worker := &remoteWorkers[index]
		if worker.id == 0 || worker.process == 0 || worker.control == 0 || worker.session.shellProcess == 0 {
			continue
		}
		if !sendMessage(uint64(worker.control), remoteapi.SignerFaultNotice()) {
			return false
		}
		mark("REMOTE_SIGNER_FAULT_INJECTED\n")
		return true
	}
	return false
}

// injectRemoteWorkerFault kills the worker of the first running SFTP session, in
// the validation build only. The normal exit path then has to reclaim sftpd.
func injectRemoteWorkerFault() bool {
	if !validation.Enabled {
		return false
	}
	for index := range remoteWorkers {
		worker := &remoteWorkers[index]
		if worker.id == 0 || worker.process == 0 || worker.mode != remoteapi.ModeSFTP || worker.session.shellProcess == 0 {
			continue
		}
		if sys.ProcessKill(worker.process) != 0 {
			return false
		}
		mark("REMOTE_WORKER_FAULT_INJECTED\n")
		return true
	}
	return false
}

func closeRemoteWorkers() {
	for index := range remoteWorkers {
		closeRemoteWorker(&remoteWorkers[index])
	}
}

func remoteExited(pid, code uint64) bool {
	if snapshot, found := manager.Snapshot(remoteServiceName); found && snapshot.PID == pid {
		closeRemoteWorkers()
		closeOpen(remoteControl)
		remoteControl = 0
		if remoteProcess != 0 {
			remoteWait(remoteProcess)
			remoteProcess = 0
		}
		return false
	}
	for index := range remoteWorkers {
		worker := &remoteWorkers[index]
		if worker.id == 0 {
			continue
		}
		if worker.pid == pid {
			closeRemoteWorker(worker)
			return true
		}
		if worker.session.shellPID == pid {
			beginRemoteShellClose(worker, code)
			return true
		}
	}
	return false
}

func remoteInterests(interests *[userwait.MaxObjects]userwait.Interest, count int, owners *[remoteapi.MaxWorkers*3 + 1]int, kinds *[remoteapi.MaxWorkers*3 + 1]uint8, tokens *[remoteapi.MaxWorkers*3 + 1]uint64) int {
	start := count
	add := func(id handle.ID, index int, kind uint8) {
		if id == 0 {
			return
		}
		interests[count] = userwait.Interest{Handle: id, Events: kcall.WaitReadable | kcall.WaitPeerClosed}
		owners[count-start], kinds[count-start] = index, kind
		if index < 0 {
			tokens[count-start] = uint64(remoteControl)
		} else {
			tokens[count-start] = remoteWorkers[index].id
		}
		count++
	}
	add(remoteControl, -1, 0)
	for index := range remoteWorkers {
		worker := &remoteWorkers[index]
		if worker.id == 0 {
			continue
		}
		add(worker.control, index, 1)
		add(worker.fill.session, index, 2)
		add(handle.ID(worker.session.execServer), index, 3)
	}
	return count
}

func pollRemoteInterest(index int, kind uint8, token uint64) {
	if kind == 0 {
		if uint64(remoteControl) != token {
			return
		}
		pollRemoteListener()
		return
	}
	worker := &remoteWorkers[index]
	if worker.id == 0 || worker.id != token {
		return
	}
	switch kind {
	case 1:
		pollRemoteWorker(worker)
	case 2:
		if worker.fill.session != 0 {
			completeRemoteFill(worker)
		}
	case 3:
		if worker.session.execServer != 0 {
			pollExec(&worker.session)
		}
	}
}

func remoteTasks() int {
	tasks := 0
	for index := 0; index < supervisor.MaxServices; index++ {
		_, snapshot, found := manager.At(index)
		if !found {
			break
		}
		if snapshot.State == supervisor.StateRunning {
			tasks++
		}
	}
	for index := range remoteWorkers {
		worker := &remoteWorkers[index]
		if worker.id != 0 {
			tasks++
			if worker.opening || worker.session.active {
				tasks++
			}
		}
	}
	for index := range execJobs {
		job := &execJobs[index]
		if job.active {
			tasks += int(job.request.Count)
			if job.launcher.child != 0 || remoteSession(job.session) != nil {
				tasks++
			}
		}
	}
	return tasks
}

func remoteJobAllowed(session *terminalSession, request *execproto.Request) bool {
	if remoteSession(session) == nil {
		return true
	}
	jobs := 0
	for index := range execJobs {
		if execJobs[index].active && remoteSession(execJobs[index].session) != nil {
			jobs++
		}
	}
	return supervisor.RemoteJobAllowed(jobs, remoteTasks(), int(request.Count), true)
}

func remoteFillDeadline(earliest uint64, pending bool) (uint64, bool) {
	if remoteCountsPending && (!pending || remoteCountsDeadline < earliest) {
		earliest, pending = remoteCountsDeadline, true
	}
	if remoteStopPending && (!pending || remoteStopDeadline < earliest) {
		earliest, pending = remoteStopDeadline, true
	}
	for index := range remoteWorkers {
		grace := &remoteWorkers[index].grace
		if grace.Session != 0 {
			deadline := grace.Deadline
			if grace.NoticePending && grace.Retry < deadline {
				deadline = grace.Retry
			}
			if !pending || deadline < earliest {
				earliest, pending = deadline, true
			}
		}
		fill := &remoteWorkers[index].fill
		if fill.session != 0 && (!pending || fill.deadline < earliest) {
			earliest, pending = fill.deadline, true
		}
	}
	return earliest, pending
}
func expireRemoteFills(now uint64) {
	if remoteStopPending && now >= remoteStopDeadline {
		stopRemoteService()
	}
	if remoteCountsPending && now >= remoteCountsDeadline {
		flushRemoteCounts()
	}
	for index := range remoteWorkers {
		worker := &remoteWorkers[index]
		if worker.grace.Expired(worker.id, now) {
			closeRemoteWorker(worker)
			continue
		}
		if worker.id != 0 && worker.grace.NoticePending && now >= worker.grace.Retry {
			sendRemoteTerminalEnd(worker)
		}
		if worker.id != 0 && worker.fill.session != 0 && now >= worker.fill.deadline {
			failRemoteOpen(worker, remoteapi.ResultUnavailable)
		}
	}
}

// stopRemoteAfterStorage leaves a stop already bounded by its deadline alone.
// The VFS's death takes the filesystem service with it, and neither may cut off
// the SSH channels the workers are closing.
func stopRemoteAfterStorage() {
	if !remoteStopPending {
		stopRemoteService()
	}
}

func stopRemoteService() {
	remoteStopPending = false
	closeRemoteWorkers()
	if remoteProcess != 0 {
		remoteKill(remoteProcess)
		remoteWait(remoteProcess)
		remoteProcess = 0
	}
	closeOpen(remoteControl)
	remoteControl = 0
}
func remoteDependencyExited(pid uint64) {
	for _, name := range [...]string{"vfs", "config", netServiceName, filesystemName, "block", driverName} {
		snapshot, found := manager.Snapshot(name)
		if found && snapshot.State == supervisor.StateRunning && snapshot.PID == pid {
			if name == "vfs" {
				remoteVFSExited()
			} else {
				stopRemoteAfterStorage()
			}
			return
		}
	}
}

type nativeRemoteReleaser struct{}

func (nativeRemoteReleaser) Close(id handle.ID) bool { return sys.HandleClose(id) == 0 }
func (nativeRemoteReleaser) Unmap(base, size uint64) bool {
	return sys.VMUnmap(base, size) == kcall.StatusOK
}

func resetRemoteJob(job *execJob) {
	closeResize(&job.resize)
	closeResize(&job.launcher.resize)
	job.resizeReleased, job.resizeParent = false, false
	job.active, job.orphaned, job.preparing, job.cancelled = false, false, false, false
	job.session = nil
	job.request = execproto.Request{}
	job.job = supervisor.Job{}
	clear(job.data[:])
}

// ProcessWait does not consume the kernel's lifecycle notification. Drain it
// between kills so a bulk disconnect cannot overflow the endpoint/retry queues.
func remoteKill(process handle.ID) {
	if process != 0 {
		sys.ProcessKill(process)
		drainRemoteLifecycle()
	}
}
func remoteWait(process handle.ID) uint64 {
	code := waitApplicationExit(process)
	drainRemoteLifecycle()
	return code
}

func openRemoteAdmin() handle.ID {
	if remoteControl == 0 {
		return 0
	}
	var pair [2]uint64
	if !createChannel(&pair) {
		return 0
	}
	notice, ok := remoteapi.AdminSessionNotice(handle.ID(pair[1]))
	if !ok || !sendMessage(uint64(remoteControl), notice) {
		closePair(pair)
		return 0
	}
	return handle.ID(pair[0])
}
func notifyRemoteCounts() { remoteCountsPending = true; flushRemoteCounts() }
func flushRemoteCounts() {
	if remoteControl == 0 {
		remoteCountsPending, remoteCountsDeadline = false, 0
		return
	}
	var pending, authenticated uint8
	for index := range remoteWorkers {
		worker := &remoteWorkers[index]
		if worker.id == 0 {
			continue
		}
		record, result := remoteRegistry.Snapshot(worker.id, worker.owner)
		if result != remoteapi.ResultOK {
			continue
		}
		if record.Authenticated {
			authenticated++
		} else {
			pending++
		}
	}
	if notice, ok := remoteapi.AdminCountsNotice(pending, authenticated); ok && sendMessage(uint64(remoteControl), notice) {
		remoteCountsPending, remoteCountsDeadline = false, 0
		return
	}
	now, _ := sys.ClockRead()
	remoteCountsDeadline = now + 1
}

func beginRemoteShellClose(worker *remoteWorker, code uint64) {
	if worker.id == 0 || worker.grace.Session != 0 {
		return
	}
	if worker.process == 0 || worker.control == 0 {
		closeRemoteWorker(worker)
		return
	}
	now, _ := sys.ClockRead()
	if !worker.grace.Begin(worker.id, code, now, 5*clock.TicksPerSecond) {
		closeRemoteWorker(worker)
		return
	}
	remoteRegistry.BeginClose(worker.id, worker.owner)
	worker.grace.Code = releaseRemoteShell(worker)
	sendRemoteTerminalEnd(worker)
	notifyRemoteCounts()
}

func sendRemoteTerminalEnd(worker *remoteWorker) {
	if !worker.grace.NoticePending {
		return
	}
	notice, ok := remoteapi.TerminalEndNotice(worker.id, worker.grace.Code)
	if ok && sendMessage(uint64(worker.control), notice) {
		worker.grace.Delivered(worker.id)
		return
	}
	now, _ := sys.ClockRead()
	worker.grace.Retry = now + 1
}

// Copy the command before unmapping or exposing it to shell startup. The
// worker cannot smuggle a program name, grants, or mutable startup references.
func copyRemoteCommand(worker *remoteWorker, request *remoteapi.Request) bool {
	// Keep 4KiB buffers outside worker literals and resets on the native heap.
	for index := range remoteWorkers {
		if &remoteWorkers[index] == worker {
			worker.command = remoteCommands[index][:]
			break
		}
	}
	base, size, status := sys.MemoryMapAnywhere(request.Command, false)
	if status != kcall.StatusOK {
		return false
	}
	defer sys.VMUnmap(base, size)
	if size != 4096 || request.CommandSize == 0 || int(request.CommandSize) > len(worker.command) {
		return false
	}
	command := sys.Window(base, uint64(request.CommandSize))
	worker.commandSize = copy(worker.command[:], command)
	for _, value := range worker.command[:worker.commandSize] {
		if value == 0 {
			worker.commandSize = 0
			return false
		}
	}
	return true
}
