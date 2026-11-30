//go:build goos_userspace

package main

// The shell's exec protocol: job requests, their pipelines, completion, and the
// control requests that launch nothing (ADR 0064, 0067).

import (
	"goos/kernel/handle"
	"goos/kernel/ipc"
	"goos/kernel/kcall"
	execproto "goos/userspace/exec"
	supervisor "goos/userspace/init"
	syslog "goos/userspace/log"
	"goos/userspace/runtime/sys"
	"goos/userspace/tty"
	userwait "goos/userspace/wait"
)

// pollExec takes one request from a session's shell.
func pollExec(session *terminalSession) {
	replying = session
	status := ipc.Status(sys.IPCReceive(handle.ID(session.execServer), wire[:]))
	if status == ipc.StatusNotFound {
		return
	}
	if status == ipc.StatusPeerDied {
		if worker := remoteSession(session); worker != nil {
			beginRemoteShellClose(worker, 0)
			return
		}
		// The shell is gone; its exit event ends the session, and its
		// replacement brings a new channel.
		sys.HandleClose(handle.ID(session.execServer))
		session.execServer = 0
		return
	}
	if status != ipc.StatusOK {
		fatal("INIT_EXEC_RECEIVE_FAILED\n")
	}
	payloadSize := int(wire[24]) | int(wire[25])<<8
	size := ipc.WireHeaderSize + payloadSize + int(wire[26])*8
	message, ok := ipc.Decode(wire[:size])
	if !ok {
		fatal("INIT_EXEC_CORRUPT\n")
	}
	if geometry, valid := tty.DecodeGeometryNotice(&message); valid {
		// Remote geometry is owned by the validated worker, not its shell.
		if remoteSession(session) == nil {
			updateSessionGeometry(session, geometry)
		}
		return
	}
	if tty.IsRawReleaseNotice(&message) {
		releaseSessionResize(session)
		return
	}
	if execproto.IsControl(message) {
		handleControl(message)
		return
	}
	slot, size, ok := execproto.DecodeSubmit(message)
	if !ok {
		sendExecReply(session, message.Correlation, 0, uint64(supervisor.LaunchInvalidImage), 0, 0)
		return
	}
	job := freeJob(session, slot)
	if job == nil {
		sendExecReply(session, message.Correlation, 0, uint64(supervisor.LaunchResourceExhausted), 0, 0)
		return
	}
	start := int(slot) * execproto.SlotSize
	copy(job.data[:size], session.page[start:start+size])
	request, ok := execproto.DecodeRequest(job.data[:size])
	if !ok {
		sendExecReply(session, message.Correlation, 0, uint64(supervisor.LaunchInvalidImage), 0, 0)
		return
	}
	if !remoteJobAllowed(session, &request) {
		sendExecReply(session, message.Correlation, 0, uint64(supervisor.LaunchResourceExhausted), 0, 0)
		return
	}
	job.session = session
	job.resizeReleased, job.resizeParent = false, false
	job.active, job.orphaned, job.slot, job.correlation, job.request = true, false, slot, message.Correlation, request
	beginJob(job)
}

// startPipeline starts a job whose programs are ready.
func startPipeline(job *execJob) {
	launchingJob = job
	if job.session.execMode {
		shared := func(id uint64) supervisor.Endpoint {
			return supervisor.Endpoint{ID: handle.ID(id), Type: handle.TypeStream, Shared: true}
		}
		job.job = supervisor.StartPipelineStreams(job.request, supervisor.Streams{Input: shared(job.session.input[0]), Output: shared(job.session.output[1]), Error: shared(job.session.errorOutput[1])}, nativePipelineRunner{})
	} else {
		job.job = supervisor.StartPipeline(job.request, handle.ID(job.session.output[1]), nativePipelineRunner{})
	}
	launchingJob = nil
	releasePrepared(job)
	// A foreground job's input is fed by the shell, which receives the writing
	// end before the job's reply. If it cannot be delivered, closing it gives
	// the job end of input instead of a stream no one will ever write.
	if input := job.job.TakeInput(); input != 0 {
		flags := uint8(0)
		if job.linuxTerminal != 0 {
			flags = execproto.StartedLinuxTerminal
		}
		started, ok := execproto.EncodeStarted(job.slot, input, job.correlation, flags)
		if !ok || !sendMessage(job.session.execServer, started) {
			sys.HandleClose(input)
		}
	}
	finishJob(job)
}

// freeJob returns an unused job record, or nil when the session's slot is
// still owned by a running job or every record is busy.
func freeJob(session *terminalSession, slot uint8) *execJob {
	var free *execJob
	remote := remoteSession(session) != nil
	for index := range execJobs {
		if execJobs[index].active && execJobs[index].session == session && execJobs[index].slot == slot {
			return nil
		}
		localSlot := index < execproto.Slots*len(sessions)
		if localSlot == remote {
			continue
		}
		if !execJobs[index].active && free == nil {
			free = &execJobs[index]
		}
	}
	return free
}

// advanceJob reaps the process a job was waiting for; it has completed.
func advanceJob(index int) {
	job := &execJobs[index]
	if process, pending := job.job.Next(); job.active && pending {
		job.job.Complete(waitApplicationExit(process))
		finishJob(job)
	}
}

func finishJob(job *execJob) {
	if _, pending := job.job.Next(); pending {
		return
	}
	pid, launchStatus, exitCode := job.job.Result()
	job.session.resizeOwner.Release(uint64(job.slot) + 1)
	closeResize(&job.resize)
	if job.linuxTerminal != 0 {
		sys.HandleClose(handle.ID(job.linuxTerminal))
		job.linuxTerminal = 0
	}
	closeLauncher(&job.launcher)
	job.active = false
	if job.orphaned {
		job.orphaned = false
		return
	}
	stage := uint8(0)
	if launchStatus != supervisor.LaunchOK {
		stage = job.job.FailedStage()
	}
	sendExecReply(job.session, job.correlation, pid, uint64(launchStatus), exitCode, stage)
}

// handleControl answers the shell's requests that launch nothing.
func handleControl(message ipc.Message) {
	if command, isVolume := execproto.DecodeVolumeCommand(&message); isVolume {
		handleVolumeCommand(command, message.Correlation)
		return
	}
	operation, argument, ok := execproto.DecodeControl(message)
	if remoteSession(replying) != nil && (operation == execproto.ControlFault || operation == execproto.ControlDiagnostics) {
		sendControlStatus(execproto.ControlInvalid, message.Correlation)
		return
	}
	switch {
	case !ok:
		sendControlStatus(execproto.ControlInvalid, message.Correlation)
	case operation == execproto.ControlKill:
		sendControlStatus(killJob(replying, argument), message.Correlation)
	case operation == execproto.ControlFault && (argument == execproto.FaultConfig || argument == execproto.FaultLog):
		process, marker := &configProcessHandle, "CONFIG_FAULT_INJECTED\n"
		if argument == execproto.FaultLog {
			process, marker = &logProcessHandle, "LOG_FAULT_INJECTED\n"
		}
		status := execproto.ControlNotFound
		if injectServiceFault(process, marker) {
			status = execproto.ControlOK
		}
		sendControlStatus(status, message.Correlation)
	case operation == execproto.ControlFault && (argument == execproto.FaultVolume || argument == execproto.FaultVolumeLast):
		status := execproto.ControlNotFound
		if injectVolumeFault(argument == execproto.FaultVolumeLast) {
			status = execproto.ControlOK
		}
		sendControlStatus(status, message.Correlation)
	case operation == execproto.ControlFault && argument == execproto.FaultBlock:
		status := execproto.ControlNotFound
		if injectBlockFault() {
			status = execproto.ControlOK
		}
		sendControlStatus(status, message.Correlation)
	case operation == execproto.ControlFault && argument == execproto.FaultVFS:
		status := execproto.ControlNotFound
		if injectVFSFault() {
			status = execproto.ControlOK
		}
		sendControlStatus(status, message.Correlation)
	case operation == execproto.ControlFault && argument == execproto.FaultDriver:
		status := execproto.ControlNotFound
		if driverProcessHandle != 0 {
			injectDriverFault()
			status = execproto.ControlOK
		}
		sendControlStatus(status, message.Correlation)
	case operation == execproto.ControlFault && argument == execproto.FaultNetDriver:
		status := execproto.ControlNotFound
		if injectNetDriverFault() {
			status = execproto.ControlOK
		}
		sendControlStatus(status, message.Correlation)
	case operation == execproto.ControlFault && (argument == execproto.FaultNetService || argument == execproto.FaultLinuxSockets):
		process, marker := &netServiceProcess, "NETD_FAULT_INJECTED\n"
		if argument == execproto.FaultLinuxSockets {
			process, marker = &linuxSockProcess, "LINUXSOCKD_FAULT_INJECTED\n"
		}
		status := execproto.ControlNotFound
		if injectServiceFault(process, marker) {
			status = execproto.ControlOK
		}
		sendControlStatus(status, message.Correlation)
	case operation == execproto.ControlFault && argument == execproto.FaultRemoteSigner:
		status := execproto.ControlNotFound
		if injectRemoteSignerFault() {
			status = execproto.ControlOK
		}
		sendControlStatus(status, message.Correlation)
	case operation == execproto.ControlFault && argument == execproto.FaultRemoteWorker:
		status := execproto.ControlNotFound
		if injectRemoteWorkerFault() {
			status = execproto.ControlOK
		}
		sendControlStatus(status, message.Correlation)
	case operation == execproto.ControlFault && argument == execproto.FaultStorage:
		status := execproto.ControlNotFound
		if injectStorageLoss() {
			status = execproto.ControlOK
		}
		sendControlStatus(status, message.Correlation)
	case operation == execproto.ControlFault && argument == execproto.FaultFilesystem:
		status := execproto.ControlNotFound
		if injectFilesystemFault() {
			status = execproto.ControlOK
		}
		sendControlStatus(status, message.Correlation)
	case operation == execproto.ControlFault:
		status := injectSessionFault(replying, argument)
		// A shell that was stopped is not there to be answered.
		if argument != execproto.FaultShell || status != execproto.ControlOK {
			sendControlStatus(status, message.Correlation)
		}
	case operation == execproto.ControlDiagnostics:
		// Only a diagnostic build dumps; the others answer unsupported.
		status := execproto.ControlInvalid
		if sys.Diagnostics(serviceDeviceHandle) == 0 {
			status = execproto.ControlOK
		}
		sendControlStatus(status, message.Correlation)
	case operation == execproto.ControlServices:
		var entries [execproto.MaxServiceEntries]execproto.ServiceEntry
		count := 0
		for index := int(argument); count < len(entries); index++ {
			name, snapshot, found := manager.At(index)
			if !found {
				break
			}
			if len(name) > execproto.MaxServiceName {
				name = name[:execproto.MaxServiceName]
			}
			entries[count] = execproto.ServiceEntry{Name: name, State: uint8(snapshot.State), Restarts: snapshot.Restarts, PID: uint32(snapshot.PID)}
			count++
		}
		if reply, encoded := execproto.EncodeServices(entries[:count], message.Correlation); encoded {
			sendMessage(replying.execServer, reply)
		}
	case operation == execproto.ControlSync:
		status := execproto.ControlSyncFailed
		if syncStorage() {
			status = execproto.ControlOK
		}
		sendControlStatus(status, message.Correlation)
	case operation == execproto.ControlReboot, operation == execproto.ControlPowerOff:
		shutDown(operation == execproto.ControlPowerOff, message.Correlation)
	}
}

// killJob stops every stage of the job in one of a session's slots. The
// kernel retires their tasks, so the reply to the job itself still arrives
// through the normal path.
func killJob(session *terminalSession, slot uint8) execproto.ControlStatus {
	for index := range execJobs {
		job := &execJobs[index]
		if !job.active || job.session != session || job.slot != slot {
			continue
		}
		if cancelPreparation(job) {
			syslog.Info("job stopped", syslog.Uint("slot", uint64(slot)))
			return execproto.ControlOK
		}
		stopChild(&job.launcher)
		stopped := false
		for _, process := range job.job.Processes() {
			if process != 0 && sys.ProcessKill(process) == 0 {
				stopped = true
			}
		}
		if !stopped {
			return execproto.ControlNotFound
		}
		syslog.Info("job stopped", syslog.Uint("slot", uint64(slot)))
		return execproto.ControlOK
	}
	return execproto.ControlNotFound
}

// sendControlStatus answers the shell whose request is being handled.
func sendControlStatus(status execproto.ControlStatus, correlation uint64) {
	if reply, encoded := execproto.EncodeControlStatus(status, correlation); encoded {
		sendMessage(replying.execServer, reply)
	}
}

// nativePipelineRunner starts and waits for the stages of a job for the
// pipeline core in userspace/init.
type nativePipelineRunner struct{}

func (nativePipelineRunner) CreateStream() (handle.ID, handle.ID, bool) {
	var pair [2]uint64
	if !createStream(&pair) {
		return 0, 0, false
	}
	return handle.ID(pair[0]), handle.ID(pair[1]), true
}

func (nativePipelineRunner) Close(id handle.ID) bool { return sys.HandleClose(id) == 0 }

func (nativePipelineRunner) Launch(stage execproto.Stage, cwd []byte, environment execproto.List, streams supervisor.Streams) (uint64, handle.ID, supervisor.LaunchStatus) {
	// A command of /system/bin or /bootstrap/bin is known by its name there,
	// which selects its grants. The rest of /system and /bootstrap holds
	// services, which are not commands; a program anywhere else is named by
	// its file.
	command, fromSearchPath := execproto.CommandFromSearchPath(stage.Path)
	if !fromSearchPath {
		if (execproto.InSystem(stage.Path) || execproto.InBootstrap(stage.Path)) && !execproto.LinuxSystemPath(stage.Path) {
			return 0, 0, supervisor.LaunchCapabilityDenied
		}
		command = execproto.ExecutableName(stage.Path)
	}
	var launch *launcher
	if job := launchingJob; fromSearchPath && job != nil {
		granted, _ := trustedGrants(stage.Path, execproto.OriginOf(stage.Path) == execproto.OriginArchive)
		if supervisor.LaunchesChildren(job.request, granted) {
			launch = &job.launcher
		}
	}
	if job := launchingJob; job != nil && fromSearchPath {
		granted, trusted := trustedGrants(stage.Path, execproto.OriginOf(stage.Path) == execproto.OriginArchive)
		if trusted && !job.session.execMode && supervisor.ResizesTerminal(job.request, granted) && !job.resizeReleased && resizeSessionAvailable(job.session) {
			releaseSessionResize(job.session)
			job.resizeReleased = false
			job.session.resizeOwner.Start(uint64(job.slot)+1, job.request, granted)
			launchingResize, launchingResizeSession = &job.resize, job.session
			job.resizeParent = true
		}
	}
	// The only stage of a foreground job reads the job's input and writes
	// the session's output: if it is a Linux program, those become its
	// terminal.
	if job := launchingJob; job != nil && job.request.Count == 1 && !job.request.Background && !job.session.execMode && job.linuxTerminal == 0 {
		launchingLinuxTerminal = job
	}
	pid, process, status := launchApplication(launchingJob.session, stage.Path, command, cwd, stage.Arguments, environment, streams, launch)
	launchingResize, launchingResizeSession, launchingLinuxTerminal = nil, nil, nil
	return pid, process, status
}

func (nativePipelineRunner) Wait(process handle.ID) uint64 { return waitApplicationExit(process) }

func waitApplicationExit(processHandle handle.ID) uint64 {
	var exitCode uint64
	for {
		var interests [userwait.MaxObjects]userwait.Interest
		interests[0] = userwait.Interest{Handle: processHandle, Events: kcall.WaitCompleted}
		if _, status := userwait.Any(&interests, 1, kcall.WaitAnyInfiniteTimeout); status != kcall.StatusOK {
			fatal("INIT_EXEC_WAIT_READY_FAILED\n")
		}
		code, status := sys.ProcessWait(processHandle, 0)
		exitCode = code
		if status != kcall.StatusOK {
			if status == ipc.StatusNotFound {
				continue
			}
			fatal("INIT_EXEC_WAIT_FAILED\n")
		}
		linuxLaunchExited(processHandle)
		if sys.HandleClose(processHandle) != 0 {
			fatal("INIT_EXEC_CLOSE_FAILED\n")
		}
		if !processWaitAnnounced {
			mark("PROCESS_HANDLE_WAIT_OK\n")
			processWaitAnnounced = true
		}
		return exitCode
	}
}

// sendExecReply answers a session's shell. A reply that cannot be encoded is
// PID 1's own fault; one that cannot be delivered means the shell has just
// gone, and its restart does not want the answer.
func sendExecReply(session *terminalSession, correlation, pid, status, exitCode uint64, stage uint8) {
	reply, ok := execproto.EncodeReply(execproto.Reply{Process: pid, LaunchStatus: status, ExitCode: exitCode, Stage: stage}, correlation)
	if !ok {
		fatal("INIT_EXEC_REPLY_FAILED\n")
	}
	if session.execServer == 0 || !sendMessage(session.execServer, reply) {
		syslog.Warn("exec reply undelivered")
	}
}
