//go:build goos_userspace

package main

import (
	"goos/kernel/ipc"
	"goos/userspace/remoteapi"
)

func remoteKeyControl(message *ipc.Message) bool {
	// KeySync was the dual-write mirror from the retired legacy key management.
	// It is now explicitly unsupported: no account mutation and no side effects.
	// The account database changes only through `user key add/remove`.
	if _, _, corr, ok := remoteapi.DecodeKeySyncRequest(message); ok {
		var out ipc.Message
		if !remoteapi.EncodeKeyControlReply(remoteapi.KeyControlReply{Operation: remoteapi.KeySync, Result: remoteapi.ResultPermissionDenied}, 0, corr, &out) || !sendMessage(uint64(remoteControl), out) {
			return false
		}
		return true
	}
	op, _, ok := remoteapi.DecodeKeyControlRequest(message)
	if !ok {
		return false
	}
	// Retired with legacy key management (ADR 0234, M5-F03): Begin, Check and
	// End grant no lease, no legacy key scope and no file authority, and read
	// no legacy authorized-keys setting. Each is denied without side effects.
	reply := remoteapi.KeyControlReply{Operation: op, Result: remoteapi.ResultPermissionDenied}
	var out ipc.Message
	if remoteapi.EncodeKeyControlReply(reply, 0, message.Correlation, &out) {
		sendMessage(uint64(remoteControl), out)
	}
	return true
}
