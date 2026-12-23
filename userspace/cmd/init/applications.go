//go:build goos_userspace

package main

// Launching a command: the VFS session its manifest asks for, its standard
// streams, and the startup block that binds them (ADR 0080).

import (
	"goos/internal/capability"
	"goos/internal/validation"
	"goos/kernel/handle"
	"goos/kernel/ipc"
	"goos/kernel/kcall"
	"goos/kernel/vfs"
	blockproto "goos/userspace/block"
	"goos/userspace/commands"
	configproto "goos/userspace/config"
	execproto "goos/userspace/exec"
	supervisor "goos/userspace/init"
	syslog "goos/userspace/log"
	"goos/userspace/netapi"
	"goos/userspace/partition"
	"goos/userspace/runtime/sys"
	shellcmd "goos/userspace/shell"
	"goos/userspace/startup"
	"goos/userspace/tcpapi"
	"goos/userspace/tty"
	"goos/userspace/udpapi"
	"goos/userspace/utility"
)

// openVFSSession asks VFS for a new session and returns the client endpoint the
// child will be given. PID 1 keeps no copy of either end: the server end moves
// to VFS in the request and the client end is consumed into the child's
// manifest, so no two processes ever share one session queue.
//
// The second result is empty on success and otherwise names the step that
// failed, which the caller records.
func openVFSSession() (handle.ID, string) {
	var pair [2]uint64
	if !createChannel(&pair) {
		return 0, "APP_CHANNEL_CREATE_FAILED"
	}
	correlation++
	control, ok := vfs.AddSessionRequest(handle.ID(pair[1]), correlation)
	if !ok {
		closePair(pair)
		return 0, "APP_VFS_REQUEST_FAILED"
	}
	vfsStatus, status, sent := filesystemRequests.Control(handle.ID(vfsControlHandle), &control, vfsSessionDeadline)
	if !sent {
		closePair(pair)
		return 0, "APP_VFS_REQUEST_FAILED"
	}
	if status != ipc.StatusOK || vfsStatus != vfs.StatusOK {
		sys.HandleClose(handle.ID(pair[0]))
		if status == kcall.StatusCorruptData {
			return 0, "APP_VFS_REPLY_INVALID"
		}
		if status != ipc.StatusOK {
			return 0, "APP_VFS_RECEIVE_STATUS"
		}
		return 0, "APP_VFS_RESOURCE_EXHAUSTED"
	}
	return handle.ID(pair[0]), ""
}

// openMetadataAdminVFSSession asks VFS for a local session whose ordinary
// path/scope policy is unchanged but which may additionally change numeric
// ownership. Only a trusted installed command manifest reaches this path.
func openMetadataAdminVFSSession() (handle.ID, string) {
	return openAdminVFSSession(true, false)
}

// openAdminVFSSession asks VFS for a local session whose ordinary path/scope
// policy is unchanged but which may additionally use the administrative
// permissions the launch requested. Only a trusted installed command
// manifest reaches this path.
func openAdminVFSSession(metadataAdmin bool, xattrAdmin bool) (handle.ID, string) {
	var pair [2]uint64
	if !createChannel(&pair) {
		return 0, "APP_CHANNEL_CREATE_FAILED"
	}
	correlation++
	control, ok := vfs.AddSessionWithAuthorityRequest(handle.ID(pair[1]), vfs.Authority{MetadataAdmin: metadataAdmin, XattrAdmin: xattrAdmin}, correlation)
	if !ok {
		closePair(pair)
		return 0, "APP_VFS_REQUEST_FAILED"
	}
	vfsStatus, status, sent := filesystemRequests.Control(handle.ID(vfsControlHandle), &control, vfsSessionDeadline)
	if !sent {
		closePair(pair)
		return 0, "APP_VFS_REQUEST_FAILED"
	}
	if status != ipc.StatusOK || vfsStatus != vfs.StatusOK {
		sys.HandleClose(handle.ID(pair[0]))
		if status == kcall.StatusCorruptData {
			return 0, "APP_VFS_REPLY_INVALID"
		}
		if status != ipc.StatusOK {
			return 0, "APP_VFS_RECEIVE_STATUS"
		}
		return 0, "APP_VFS_RESOURCE_EXHAUSTED"
	}
	return handle.ID(pair[0]), ""
}

// diskCommandSeen records that an installed command has been launched.
var diskCommandSeen bool

// launch, when not nil, is the record of a job whose only stage may be given a
// launch channel (ADR 0130); a child launched through one gets none. session is
// the trusted launch context: nil for a local-console/system launch, otherwise
// the admitted account session whose principal and authority bound the child.
func launchApplication(accountSession *terminalSession, path, command, cwd []byte, arguments, environment execproto.List, streams supervisor.Streams, launch *launcher) (uint64, handle.ID, supervisor.LaunchStatus) {
	// A command that cannot be found or read is reported before a session or
	// a stream is committed to it.
	var executable supervisor.Executable
	var name string
	var located supervisor.LaunchStatus
	if accountSession != nil && accountSession.principalBound {
		var prepared bool
		if launchingJob != nil && launchingJob.session == accountSession {
			executable, located, prepared = takePrepared(path)
		}
		if !prepared {
			return 0, 0, supervisor.LaunchCapabilityDenied
		}
		name = processName(path)
	} else {
		executable, name, located = openExecutable(path)
	}
	// Grants are for the commands a trusted index describes, launched from
	// the origin that index belongs to: the archive's from the archive, the
	// installed system's from the protected volume. Any other program gets
	// its standard streams and nothing more, whatever it is called
	// (ADR 0097, ADR 0175). A remote account session is capped at the remote
	// allowlist before any handle or service session is opened.
	granted, grantable := trustedGrants(path, executable.Image == systemImageHandle)
	if accountSession != nil && accountSession.principalBound {
		granted &= commands.RemoteGrantAllowlist
	}
	process, processHandle, launched := launchExecutable(accountSession, executable, name, located, grantable, granted, command, cwd, arguments, environment, streams, launch)
	closeExecutable(executable)
	// The validation markers stay as few as they were before the system moved
	// to the volume: one per program from outside it, and one the first time
	// an installed command runs, so the console does not fill with them.
	if launched == supervisor.LaunchOK && executable.Image != systemImageHandle {
		if !execproto.InSystem(path) {
			mark("FILE_EXEC_OK\n")
		}
		if grantable && !diskCommandSeen {
			diskCommandSeen = true
			mark("SYSTEM_COMMAND_FROM_DISK_OK\n")
		}
	}
	return process, processHandle, launched
}

func launchExecutable(accountSession *terminalSession, executable supervisor.Executable, processName string, located supervisor.LaunchStatus, grantable bool, granted commands.Grant, command, cwd []byte, arguments, environment execproto.List, streams supervisor.Streams, launch *launcher) (uint64, handle.ID, supervisor.LaunchStatus) {
	if located != supervisor.LaunchOK {
		// The kernel used to record this when it did the lookup; the record
		// moved with the lookup, so a failed command still leaves a trace.
		if located == supervisor.LaunchNotFound {
			syslog.Info("launch failed", syslog.Str("command", bytesString(command)), syslog.Uint("status", uint64(located)))
		} else {
			syslog.Warn("launch failed", syslog.Str("command", bytesString(command)), syslog.Uint("status", uint64(located)))
		}
		return 0, 0, located
	}
	var pair [2]uint64
	linuxProcess := executable.Format == supervisor.ExecutableLinuxX8664
	grantsRequested := commands.Grant(0)
	if grantable && !linuxProcess {
		grantsRequested = granted
	}
	localLaunch := accountSession == nil || !accountSession.principalBound
	useMetadataAdmin := grantable && localLaunch && grantsRequested&commands.GrantMetadataAdmin != 0
	useXattrAdmin := grantable && localLaunch && grantsRequested&commands.GrantXattrAdmin != 0
	useVFS := linuxProcess || grantable && grantsRequested&commands.GrantVFS != 0
	remoteAdmin := handle.ID(0)
	if grantable && grantsRequested&commands.GrantRemote != 0 {
		remoteAdmin = openRemoteAdmin()
	}
	useRemote := remoteAdmin != 0
	identityAdmin := handle.ID(0)
	if grantable && grantsRequested&commands.GrantIdentityAdmin != 0 {
		identityAdmin = openIdentityAdmin()
	}
	useIdentity := identityAdmin != 0
	identityLookup := handle.ID(0)
	if grantable && grantsRequested&commands.GrantIdentityLookup != 0 {
		identityLookup = openIdentityLookup()
	}
	useLookup := identityLookup != 0
	var hostnameConfig handle.ID
	if grantsRequested&commands.GrantHostname != 0 {
		scope, valid := configproto.MakeExactScope(configproto.HostnameKey)
		if valid {
			hostnameConfig, _ = openScopedConfigSession(scope, configproto.Read|configproto.DurableWrite)
		}
	}
	useHostname := hostnameConfig != 0
	useBlockCheck := grantable && grantsRequested&commands.GrantBlockCheck != 0
	useLaunch := grantable && launch != nil && grantsRequested&commands.GrantLaunch != 0 && streams.Input.Type == handle.TypeStream
	// A command asks for one network role; one asking for both gets the
	// narrower, so no session can both ping and reload. Without a network
	// service the command runs without a session and reports it.
	var netSession handle.ID
	switch {
	case grantable && grantsRequested&commands.GrantNetworkPing != 0:
		netSession, _ = openNetSession(netapi.RightsPingStatus)
	case grantable && grantsRequested&commands.GrantNetworkAdmin != 0:
		netSession, _ = openNetSession(netapi.RightsAdminStatus)
	}
	useNetwork := netSession != 0
	// A resolver session is separate from the network one: resolving names
	// grants no echo, and pinging grants no name resolution.
	var resolveSession handle.ID
	switch {
	case grantable && grantsRequested&commands.GrantResolve != 0:
		resolveSession, _ = openResolverSession(netapi.RightsResolveStatus)
	case grantable && grantsRequested&commands.GrantResolveAdmin != 0:
		resolveSession, _ = openResolverSession(netapi.RightsAdminStatus)
	}
	useResolver := resolveSession != 0
	// A UDP session is its own grant: neither ping nor name resolution
	// carries the authority to send datagrams.
	var udpSession [3]handle.ID
	switch {
	case grantable && grantsRequested&commands.GrantUDPRing != 0:
		udpSession, _ = openUDPSessionQuota(netapi.OrdinarySessionQuota, udpapi.Version3)
	case grantable && grantsRequested&commands.GrantUDP != 0:
		udpSession, _ = openUDPSession()
	}
	useUDP := udpSession[0] != 0
	var tcpSession [3]handle.ID
	switch {
	case grantable && grantsRequested&commands.GrantTCPRing != 0:
		tcpSession, _ = openTCPSessionQuota(netapi.OrdinarySessionQuota, tcpapi.Layout4)
	case grantable && grantsRequested&commands.GrantTCPBulk != 0:
		tcpSession, _ = openTCPSessionQuota(netapi.OrdinarySessionQuota, tcpapi.Layout3)
	case grantable && grantsRequested&commands.GrantTCP != 0:
		tcpSession, _ = openTCPSession()
	}
	useTCP := tcpSession[0] != 0
	// goprobe logwait parks goroutines on a log cursor and writes the record
	// that wakes them. Only the validation build's system goprobe gets the log,
	// by name, so the command index format stays as it is.
	useLog := validation.Enabled && !linuxProcess && grantable && (accountSession == nil || !accountSession.principalBound) && equalBytes(command, "goprobe")
	if useBlockCheck && boot.Mode() != supervisor.ModeRecovery {
		// The running system starts its programs from the volume, so the
		// volume is never taken from it for a check (ADR 0175).
		syslog.Warn("volume check refused in normal mode")
		closeOpen(hostnameConfig)
		closeOpen(remoteAdmin)
		closeOpen(identityAdmin)
		closeOpen(identityLookup)
		closeOpen(netSession)
		closeOpen(resolveSession)
		closeUDP(udpSession)
		closeUDP(tcpSession)
		return 0, 0, supervisor.LaunchVolumeBusy
	}
	var checkBlock handle.ID
	if useBlockCheck {
		var reason string
		checkBlock, reason = openCheckBlock()
		if reason != "" {
			syslog.Error(reason)
			closeOpen(hostnameConfig)
			closeOpen(remoteAdmin)
			closeOpen(identityAdmin)
			closeOpen(identityLookup)
			closeOpen(netSession)
			closeOpen(resolveSession)
			closeUDP(udpSession)
			closeUDP(tcpSession)
			return 0, 0, supervisor.LaunchCapabilityInstallFailed
		}
	}
	if useVFS {
		var session handle.ID
		var reason string
		if accountSession != nil && accountSession.principalBound {
			principal := &accountSession.principal
			authority, valid := remoteShellAuthority(principal.Home[:principal.HomeLen], remoteAccountGrant(principal))
			if !valid {
				// An account launch whose home cannot form a rooted authority
				// is denied, never widened to an unrestricted session.
				syslog.Error("APP_VFS_AUTHORITY_INVALID")
				closeOpen(hostnameConfig)
				closeOpen(remoteAdmin)
				closeOpen(identityAdmin)
				closeOpen(identityLookup)
				closeOpen(netSession)
				closeOpen(resolveSession)
				closeUDP(udpSession)
				closeUDP(tcpSession)
				sys.HandleClose(checkBlock)
				if useBlockCheck {
					manager.CancelStop(filesystemName)
				}
				return 0, 0, supervisor.LaunchCapabilityInstallFailed
			}
			session, reason = openAccountSession(authority, principalSessionIdentity(principal))
		} else if useMetadataAdmin || useXattrAdmin {
			session, reason = openAdminVFSSession(useMetadataAdmin, useXattrAdmin)
		} else {
			session, reason = openVFSSession()
		}
		if reason != "" {
			syslog.Error("APP_VFS_SESSION_FAILED")
			syslog.Error(reason)
			closeOpen(hostnameConfig)
			closeOpen(remoteAdmin)
			closeOpen(identityAdmin)
			closeOpen(identityLookup)
			closeOpen(netSession)
			closeOpen(resolveSession)
			closeUDP(udpSession)
			closeUDP(tcpSession)
			if reason == "APP_CHANNEL_CREATE_FAILED" {
				return 0, 0, supervisor.LaunchResourceExhausted
			}
			return 0, 0, supervisor.LaunchCapabilityInstallFailed
		}
		pair[0] = uint64(session)
	}
	// A launcher's input is granted as a copy, so PID 1 keeps the reader
	// to give its children.
	var launchPair [2]uint64
	inputBorrowed := streams.Input.Shared
	if useLaunch {
		if !createChannel(&launchPair) {
			closeOpen(hostnameConfig)
			closeOpen(remoteAdmin)
			closeOpen(identityAdmin)
			closeOpen(identityLookup)
			closeOpen(netSession)
			closeOpen(resolveSession)
			closeUDP(udpSession)
			closeUDP(tcpSession)
			sys.HandleClose(handle.ID(pair[0]))
			sys.HandleClose(checkBlock)
			if useBlockCheck {
				manager.CancelStop(filesystemName)
			}
			return 0, 0, supervisor.LaunchResourceExhausted
		}
		streams.Input.Shared = true
	}
	useResize := launchingResize != nil && !linuxProcess && grantable && grantsRequested&commands.GrantTerminal != 0
	var resizePair [2]uint64
	var terminalEnvironment shellcmd.TerminalEnvironment
	var terminalEntries [][]byte
	if useResize {
		if !createStream(&resizePair) {
			closePair(launchPair)
			closeOpen(hostnameConfig)
			closeOpen(remoteAdmin)
			closeOpen(identityAdmin)
			closeOpen(identityLookup)
			closeOpen(netSession)
			closeOpen(resolveSession)
			closeUDP(udpSession)
			closeUDP(tcpSession)
			sys.HandleClose(handle.ID(pair[0]))
			sys.HandleClose(checkBlock)
			if useBlockCheck {
				manager.CancelStop(filesystemName)
			}
			return 0, 0, supervisor.LaunchResourceExhausted
		}
		if geometry, valid := launchingResizeSession.geometry.Current(); valid {
			message, _ := tty.GeometryStateReply(geometry, 1)
			terminalEnvironment.Store(message.Payload[1:message.PayloadSize])
			terminalEntries = terminalEnvironment.Entries(nil)
		}
	}
	// The only stage of a foreground job, when it is a Linux program, gets a
	// terminal: the kernel joins its standard streams and this control
	// stream into one. The first record is in the stream before the program
	// starts, so its first TIOCGWINSZ already sees the session's size.
	linuxTerminal := linuxProcess && launchingLinuxTerminal != nil && streams.Input.Type == handle.TypeStream
	var ttyPair [2]uint64
	var linuxEntries [][]byte
	var linuxStorage [32]byte
	if linuxTerminal {
		if !createStream(&ttyPair) {
			closePair(launchPair)
			closeOpen(hostnameConfig)
			closeOpen(remoteAdmin)
			closeOpen(identityAdmin)
			closeOpen(identityLookup)
			closeOpen(netSession)
			closeOpen(resolveSession)
			closeUDP(udpSession)
			closeUDP(tcpSession)
			sys.HandleClose(handle.ID(pair[0]))
			sys.HandleClose(checkBlock)
			return 0, 0, supervisor.LaunchResourceExhausted
		}
		sendLinuxGeometry(ttyPair[1], &launchingLinuxTerminal.session.geometry)
		linuxEntries = [][]byte{linuxTerminalEntry(&launchingLinuxTerminal.session.geometry, &linuxStorage)}
	}
	// A Linux launch gets a family session for its sockets while linuxsockd
	// runs, after vfs and the optional linux-tty; without one its sockets
	// fail with ENETDOWN.
	var linuxNet linuxNetSession
	useLinuxNet := false
	if linuxProcess {
		linuxNet, useLinuxNet = openLinuxFamily(true)
	}
	addHome := linuxProcess && !environmentHas(environment, "HOME=")
	addUser := linuxProcess && !environmentHas(environment, "USER=")
	addLogname := linuxProcess && !environmentHas(environment, "LOGNAME=")
	addTermInfo := linuxTerminal && !environmentHas(environment, "TERMINFO=")
	homeEntry := []byte("HOME=/home/user")
	userEntry := []byte("USER=user")
	lognameEntry := []byte("LOGNAME=user")
	if linuxProcess && accountSession != nil && accountSession.principalBound {
		principal := &accountSession.principal
		homeEntry = make([]byte, 0, 5+int(principal.HomeLen))
		homeEntry = append(homeEntry, "HOME="...)
		homeEntry = append(homeEntry, principal.Home[:principal.HomeLen]...)
		userEntry = make([]byte, 0, 5+int(principal.NameLen))
		userEntry = append(userEntry, "USER="...)
		userEntry = append(userEntry, principal.Name[:principal.NameLen]...)
		lognameEntry = make([]byte, 0, 8+int(principal.NameLen))
		lognameEntry = append(lognameEntry, "LOGNAME="...)
		lognameEntry = append(lognameEntry, principal.Name[:principal.NameLen]...)
	}
	slot, staging := stagingSlot()
	handles := 3
	if useHostname {
		handles++
	}
	if useResize {
		handles++
	}
	if useRemote {
		handles++
	}
	if useIdentity {
		handles++
	}
	if useLookup {
		handles++
	}
	if useVFS {
		handles++
	}
	if useBlockCheck {
		handles++
	}
	if useLaunch {
		handles++
	}
	if useNetwork {
		handles++
	}
	if useResolver {
		handles++
	}
	if useUDP {
		handles += len(udpSession)
	}
	if useTCP {
		handles += len(tcpSession)
	}
	if useLog {
		handles++
	}
	if linuxTerminal {
		handles++
	}
	if useLinuxNet {
		handles += 2
	}
	// A Linux program searches the Linux fixture directory, never the
	// native one: its execve refuses native images.
	addLinuxPath := linuxProcess && execproto.LinuxPathMissing(environment)
	entries := environment.Count()
	if useResize {
		for offset, index := 0, 0; index < environment.Count(); index++ {
			var variable []byte
			variable, offset = environment.Next(offset)
			if tty.GeometryVariable(variable) {
				entries--
			}
		}
		entries += len(terminalEntries)
	}
	if addLinuxPath {
		entries++
	}
	if linuxTerminal {
		for offset, index := 0, 0; index < environment.Count(); index++ {
			var variable []byte
			variable, offset = environment.Next(offset)
			if tty.GeometryVariable(variable) {
				entries--
			}
		}
		entries += len(linuxEntries)
	}
	if addHome {
		entries++
	}
	if addUser {
		entries++
	}
	if addLogname {
		entries++
	}
	if addTermInfo {
		entries++
	}
	writer := startup.NewWriter(staging, arguments.Count(), entries, handles)
	writer.Command(command)
	writer.CWD(cwd)
	for offset, index := 0, 0; index < arguments.Count(); index++ {
		var argument []byte
		argument, offset = arguments.Next(offset)
		writer.Argument(argument)
	}
	for offset, index := 0, 0; index < environment.Count(); index++ {
		var variable []byte
		variable, offset = environment.Next(offset)
		if (useResize || linuxTerminal) && tty.GeometryVariable(variable) {
			continue
		}
		if linuxProcess {
			variable = execproto.LinuxEnvironmentEntry(variable)
		}
		writer.Entry(variable)
	}
	for _, variable := range terminalEntries {
		writer.Entry(variable)
	}
	if addLinuxPath {
		writer.Entry(execproto.LinuxPathVariable())
	}
	for _, variable := range linuxEntries {
		writer.Entry(variable)
	}
	if addHome {
		writer.Entry(homeEntry)
	}
	if addUser {
		writer.Entry(userEntry)
	}
	if addLogname {
		writer.Entry(lognameEntry)
	}
	if addTermInfo {
		writer.Entry([]byte(linuxTerminalInfo))
	}
	writer.Handle([]byte("in"), 0)
	writer.Handle([]byte("stdout"), 0)
	writer.Handle([]byte("stderr"), 0)
	if useHostname {
		writer.Handle([]byte("config"), 0)
	}
	if useResize {
		writer.Handle([]byte(tty.ResizeRole), 0)
	}
	if useRemote {
		writer.Handle([]byte("remote"), 0)
	}
	if useIdentity {
		writer.Handle([]byte("identity"), 0)
	}
	if useLookup {
		writer.Handle([]byte("lookup"), 0)
	}
	if useVFS {
		writer.Handle([]byte("vfs"), 0)
	}
	if useBlockCheck {
		writer.Handle([]byte("block"), 0)
	}
	if useLaunch {
		writer.Handle([]byte("launch"), 0)
	}
	if useNetwork {
		writer.Handle([]byte("net"), 0)
	}
	if useResolver {
		writer.Handle([]byte("resolve"), 0)
	}
	if useUDP {
		writer.Handle([]byte("udp"), 0)
		writer.Handle([]byte("udp-tx"), 0)
		writer.Handle([]byte("udp-rx"), 0)
	}
	if useTCP {
		writer.Handle([]byte("tcp"), 0)
		writer.Handle([]byte("tcp-tx"), 0)
		writer.Handle([]byte("tcp-rx"), 0)
	}
	if useLog {
		writer.Handle([]byte("log"), 0)
	}
	if linuxTerminal {
		writer.Handle([]byte("linux-tty"), 0)
	}
	if useLinuxNet {
		writer.Handle([]byte("linux-net"), 0)
		writer.Handle([]byte("linux-net-pool"), 0)
	}
	// A Linux command launched from an account shell carries the account
	// credential snapshot, so its getuid/getgid/getgroups report the account,
	// matching the SessionIdentity its VFS session already carries.
	if linuxProcess && accountSession != nil && accountSession.principalBound {
		principal := &accountSession.principal
		credentials := startup.Credentials{UID: principal.UID, GID: principal.GID, AccountID: principal.AccountID, Epoch: principal.Epoch, GroupCount: principal.GroupCount}
		copy(credentials.Groups[:], principal.Groups[:])
		writer.Credentials(credentials)
	}
	// The request was validated when it arrived, so what does not fit is its
	// size: its strings need more room in the startup object's tables.
	startupData, ok := writer.Finish()
	if !ok {
		syslog.Warn("APP_STARTUP_ENCODE_FAILED")
		closeOpen(hostnameConfig)
		closeOpen(remoteAdmin)
		closeOpen(identityAdmin)
		closeOpen(identityLookup)
		closeOpen(netSession)
		closeOpen(resolveSession)
		closeUDP(udpSession)
		closeUDP(tcpSession)
		closePair(launchPair)
		closePair(resizePair)
		closePair(ttyPair)
		closeLinuxFamily(linuxNet)
		sys.HandleClose(handle.ID(pair[0]))
		sys.HandleClose(checkBlock)
		if useBlockCheck {
			manager.CancelStop(filesystemName)
		}
		return 0, 0, supervisor.LaunchArgumentsTooLong
	}
	grants := []supervisor.Capability{
		streamGrant("in", streams.Input, capability.Read),
		streamGrant("stdout", streams.Output, capability.Write),
		streamGrant("stderr", streams.Error, capability.Write),
	}
	if useHostname {
		grants = append(grants, supervisor.Capability{Name: "config", Handle: hostnameConfig, Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true})
	}
	if useResize {
		grants = append(grants, supervisor.Capability{Name: tty.ResizeRole, Handle: handle.ID(resizePair[0]), Type: handle.TypeStream, Rights: capability.Read | capability.Wait})
	}
	if useRemote {
		grants = append(grants, supervisor.Capability{Name: "remote", Handle: remoteAdmin, Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true})
	}
	if useIdentity {
		grants = append(grants, supervisor.Capability{Name: "identity", Handle: identityAdmin, Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true})
	}
	if useLookup {
		grants = append(grants, supervisor.Capability{Name: "lookup", Handle: identityLookup, Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true})
	}
	if useVFS {
		grants = append(grants, supervisor.Capability{Name: "vfs", Handle: handle.ID(pair[0]), Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true})
	}
	if useBlockCheck {
		grants = append(grants, supervisor.Capability{Name: "block", Handle: checkBlock, Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true})
	}
	if useLaunch {
		grants = append(grants, supervisor.Capability{Name: "launch", Handle: handle.ID(launchPair[1]), Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true})
	}
	if useNetwork {
		grants = append(grants, supervisor.Capability{Name: "net", Handle: netSession, Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true})
	}
	if useResolver {
		grants = append(grants, supervisor.Capability{Name: "resolve", Handle: resolveSession, Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true})
	}
	if useUDP {
		grants = append(grants,
			supervisor.Capability{Name: "udp", Handle: udpSession[0], Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true},
			supervisor.Capability{Name: "udp-tx", Handle: udpSession[1], Type: handle.TypeMemory, Rights: capability.Read | capability.Write, Consume: true},
			supervisor.Capability{Name: "udp-rx", Handle: udpSession[2], Type: handle.TypeMemory, Rights: capability.Read, Consume: true})
	}
	if useTCP {
		grants = append(grants,
			supervisor.Capability{Name: "tcp", Handle: tcpSession[0], Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true},
			supervisor.Capability{Name: "tcp-tx", Handle: tcpSession[1], Type: handle.TypeMemory, Rights: capability.Read | capability.Write, Consume: true},
			supervisor.Capability{Name: "tcp-rx", Handle: tcpSession[2], Type: handle.TypeMemory, Rights: capability.Read, Consume: true})
	}
	if useLog {
		grants = append(grants, supervisor.Capability{Name: "log", Handle: logDeviceHandle, Type: handle.TypeDevice, Rights: capability.Read | capability.Write})
	}
	if linuxTerminal {
		// The reader goes to the kernel, which keeps it inside the
		// terminal; PID 1 keeps the writer.
		grants = append(grants, supervisor.Capability{Name: "linux-tty", Handle: handle.ID(ttyPair[0]), Type: handle.TypeStream, Rights: capability.Read | capability.Wait, Consume: true})
	}
	if useLinuxNet {
		grants = append(grants,
			supervisor.Capability{Name: "linux-net", Handle: linuxNet.channel, Type: handle.TypeChannel, Rights: capability.Read | capability.Write | capability.Wait, Consume: true},
			supervisor.Capability{Name: "linux-net-pool", Handle: linuxNet.pool, Type: handle.TypeMemory, Rights: capability.Read | capability.Write, Consume: true})
	}
	profile := supervisor.ProfileNormal
	if linuxProcess {
		profile = supervisor.ProfileLarge
	}
	if !linuxProcess && grantable && equalBytes(command, "quota") {
		profile = supervisor.ProfileTiny
	}
	// The concurrency probes exercise up to 64 native tasks, the large
	// profile's task quota (ADR 0203, ADR 0204, ADR 0122).
	if !linuxProcess && grantable && (equalBytes(command, "fsck-fat") || equalBytes(command, "vmprobe") || equalBytes(command, "threadprobe") || validation.Enabled && equalBytes(command, "goprobe")) {
		profile = supervisor.ProfileLarge
	}
	event, launched := requestLaunch(executable, processName, grants, profile, slot, uint32(len(startupData)))
	if launched != supervisor.LaunchOK {
		if launched == supervisor.LaunchProcessFailed && event.Operation == 0 {
			syslog.Error("APP_LAUNCH_REQUEST_FAILED")
		}
		closePair(launchPair)
		closeOpen(hostnameConfig)
		closePair(resizePair)
		closePair(ttyPair)
		closeLinuxFamily(linuxNet)
		closeOpen(remoteAdmin)
		closeOpen(identityAdmin)
		closeOpen(identityLookup)
		closeOpen(netSession)
		closeOpen(resolveSession)
		closeUDP(udpSession)
		closeUDP(tcpSession)
		sys.HandleClose(handle.ID(pair[0]))
		sys.HandleClose(checkBlock)
		if useBlockCheck {
			manager.CancelStop(filesystemName)
		}
		return 0, 0, launched
	}
	if useResize {
		launchingResize.pair = resizePair
		sendResize(launchingResize, &launchingResizeSession.geometry)
	}
	if useBlockCheck {
		filesystemChecker = event.Process
	}
	if linuxTerminal {
		launchingLinuxTerminal.linuxTerminal = ttyPair[1]
	}
	if useLinuxNet {
		linuxFamilyLaunched(linuxNet, event.ProcessHandle)
	}
	if useLaunch {
		launch.server, launch.input = handle.ID(launchPair[0]), streams.Input.ID
		launch.inputBorrowed = inputBorrowed
	}
	return event.Process, event.ProcessHandle, supervisor.LaunchOK
}

// closeOpen closes a handle a failed launch did not hand over.
// closeUDP closes whatever of a UDP session's handles was opened.
func closeUDP(session [3]handle.ID) {
	for _, id := range session {
		closeOpen(id)
	}
}

func closeOpen(id handle.ID) {
	if id != 0 {
		sys.HandleClose(id)
	}
}

// openCheckBlock detaches the mounted filesystem and replaces its block
// endpoint with a private read-only checker endpoint. Closing it lets the
// supervised FAT32 service restart and mount the volume again.
func openCheckBlock() (handle.ID, string) {
	if manager.PlanStop(filesystemName) != supervisor.StatusOK {
		return 0, "APP_FSCK_FILESYSTEM_NOT_RUNNING"
	}
	correlation++
	request, ok := vfs.UnmountRequest(correlation)
	if !ok {
		manager.CancelStop(filesystemName)
		return 0, "APP_FSCK_UNMOUNT_SEND_FAILED"
	}
	status, received, _ := filesystemRequests.Control(handle.ID(vfsControlHandle), &request, vfsSessionDeadline)
	if received != ipc.StatusOK || status != vfs.StatusOK {
		manager.CancelStop(filesystemName)
		return 0, "APP_FSCK_UNMOUNT_REFUSED"
	}
	var pair [2]uint64
	if !createChannel(&pair) {
		manager.CancelStop(filesystemName)
		return 0, "APP_FSCK_CHANNEL_CREATE_FAILED"
	}
	correlation++
	requestCorrelation := correlation
	control, ok := blockproto.SetFilesystemRequest(handle.ID(pair[1]), partition.Selector{Kind: partition.SelectAuto}, correlation)
	if !ok || !sendMessage(uint64(blockControl[0]), control) {
		manager.CancelStop(filesystemName)
		closePair(pair)
		return 0, "APP_FSCK_BLOCK_SEND_FAILED"
	}
	blockReply, receiveStatus := receive(uint64(blockControl[0]), vfsSessionDeadline)
	blockStatus, valid := blockproto.DecodeSetDriverReply(blockReply, requestCorrelation)
	if receiveStatus != ipc.StatusOK || !valid || blockStatus != blockproto.StatusOK {
		manager.CancelStop(filesystemName)
		sys.HandleClose(handle.ID(pair[0]))
		return 0, "APP_FSCK_BLOCK_REFUSED"
	}
	return handle.ID(pair[0]), ""
}

// readSessionFile reads the whole of path into target and refuses a file that
// does not fit, rather than using a prefix of it.
func readSessionFile(session handle.ID, path []byte, target []byte) (int, bool) {
	opened, ok := callSession(session, vfs.Request{Operation: vfs.OperationOpen, Rights: vfs.Read, Path: path})
	if !ok || opened.Status != vfs.StatusOK {
		return 0, false
	}
	size := 0
	for {
		want := uint32(vfs.MaxReplyData)
		if remaining := len(target) - size; remaining < int(want) {
			// Ask for one byte past a full buffer, so an oversized file is
			// detected instead of silently truncated.
			want = uint32(remaining) + 1
		}
		reply, ok := callSession(session, vfs.Request{Operation: vfs.OperationRead, Handle: opened.Handle, Size: want})
		if !ok || reply.Status != vfs.StatusOK || size+len(reply.Data) > len(target) {
			return 0, false
		}
		if len(reply.Data) == 0 {
			return size, true
		}
		size += copy(target[size:], reply.Data)
	}
}

func callSession(session handle.ID, request vfs.Request) (vfs.Reply, bool) {
	return callSessionAttached(session, request, 0, vfsSessionDeadline)
}

var filesystemRequests utility.VFSRequests

// callSessionAttached is callSession with a handle moved to the VFS with the
// request and a deadline of the caller's choosing.
func callSessionAttached(session handle.ID, request vfs.Request, attached handle.ID, deadline uint64) (vfs.Reply, bool) {
	correlation++
	if correlation == 0 {
		correlation++
	}
	return filesystemRequests.Call(session, request, attached, correlation, deadline)
}

// streamGrant grants one standard-stream endpoint. A pipeline's own streams are
// consumed by a successful launch; the terminal's writing end is shared, so the
// child gets a counted copy and PID 1 keeps its own (ADR 0089).
func streamGrant(name string, endpoint supervisor.Endpoint, rights capability.Rights) supervisor.Capability {
	return supervisor.Capability{Name: name, Handle: endpoint.ID, Type: endpoint.Type, Rights: streamRights(endpoint.Type, rights), Consume: endpoint.Type == handle.TypeStream && !endpoint.Shared}
}

func streamRights(typeID handle.Type, rights capability.Rights) capability.Rights {
	if typeID == handle.TypeStream {
		return rights | capability.Wait
	}
	return rights
}
