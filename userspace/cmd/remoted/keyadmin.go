//go:build goos_userspace

package main

import (
	"errors"
	"goos/kernel/handle"
	"goos/kernel/ipc"
	"goos/kernel/kcall"
	"goos/userspace/remoteapi"
	"goos/userspace/remotepolicy"
	"goos/userspace/remoteservice"
	"goos/userspace/runtime/sys"
)

var remoteUpdateBusy bool
var adminKeyRequests [2]remoteapi.KeyRequestBuffer

func sendAdminWithin(channel handle.ID, message *ipc.Message, deadline uint64) bool {
	var wire [ipc.WireMaxSize]byte
	n, ok := ipc.EncodeFrom(message, wire[:])
	if !ok || message.HandleCount != 0 {
		return false
	}
	previous := pumpingRPC
	pumpingRPC = true
	defer func() { pumpingRPC = previous }()
	for remoteservice.Now() < deadline {
		status := sys.IPCSend(channel, wire[:n])
		if status == kcall.StatusOK {
			return true
		}
		if status != kcall.StatusResourceExhausted {
			return false
		}
		serviceTCP()
		serviceSigners()
		advance()
		var interests [kcall.WaitAnyMaxObjects]sys.Interest
		interests[0] = sys.Interest{Handle: tcpChannel, Events: kcall.WaitReadable | kcall.WaitPeerClosed}
		if _, status = sys.WaitAny(&interests, 1, 1); status != kcall.StatusOK && status != kcall.StatusTimeout {
			return false
		}
	}
	return false
}

func queueKeyEnd(token uint64) {
	sequence++
	var request ipc.Message
	if !remoteapi.EncodeKeyControlRequest(remoteapi.KeyEnd, token, sequence, &request) || !remoteapi.SendWithin(control, &request, remoteservice.Now()+budget) {
		// Restart revokes every listener-owned writer and resets PID 1's lease.
		sys.Exit(1)
	}
}
func reconcileKeyReply(message *ipc.Message) bool {
	if reply, ok := remoteapi.DecodeKeyControlReply(message, remoteapi.KeyBegin, message.Correlation); ok {
		remoteservice.CloseHandles(message)
		if reply.Result == remoteapi.ResultOK {
			queueKeyEnd(reply.Token)
		}
		return true
	}
	if _, ok := remoteapi.DecodeKeyControlReply(message, remoteapi.KeyEnd, message.Correlation); ok {
		return true
	}
	return false
}

func keyReloadHost(policy remotepolicy.Policy) (*remotepolicy.HostKey, error) {
	if _, ok := identities.Current(); !ok {
		return nil, errors.New("host identity unavailable; use remote reload first")
	}
	return state.RetainedHost(policy.HostKey)
}

func keyAdmin(op remoteapi.AdminOperation, argument []byte) (result remoteapi.AdminResult, text []byte) {
	// Legacy remote key management is retired (ADR 0234): the account database
	// is the sole key authority. Keys change only through `user key add/remove`
	// and are inspected through `user show`; the legacy authorized_keys file is
	// neither read as live authorization state nor mutated here.
	return remoteapi.AdminUnavailable, []byte("remote key management is retired; use `user key add/remove` and `user show`\n")
}
