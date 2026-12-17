package remoteadmission

import (
	"bytes"

	"goos/kernel/handle"
	"goos/kernel/ipc"
	"goos/userspace/identityproto"
)

// Lookup exchanges one request on the cached endpoint. An uncertain reply
// retires the endpoint without retrying the request.
func Lookup(cache *handle.ID, open func() handle.ID, closeHandle func(handle.ID),
	send func(uint64, ipc.Message) bool, receive func(uint64) (ipc.Message, ipc.Status),
	request *identityproto.Request, correlation uint64) (identityproto.Reply, bool) {
	if *cache == 0 {
		*cache = open()
	}
	session := *cache
	if session == 0 {
		return identityproto.Reply{}, false
	}
	var message ipc.Message
	if identityproto.EncodeRequest(request, correlation, &message) && send(uint64(session), message) {
		reply, status := receive(uint64(session))
		var decoded identityproto.Reply
		if status == ipc.StatusOK && identityproto.DecodeReply(&reply, correlation, request.Opcode, &decoded) && validLookupAccount(request, &decoded) {
			return decoded, true
		}
		for i := 0; i < int(reply.HandleCount) && i < len(reply.Handles); i++ {
			if reply.Handles[i] != 0 {
				closeHandle(reply.Handles[i])
			}
		}
	}
	*cache = 0
	closeHandle(session)
	return identityproto.Reply{}, false
}

func validLookupAccount(request *identityproto.Request, reply *identityproto.Reply) bool {
	if reply.Result != identityproto.ResultOK || request.Opcode != identityproto.LookupAuthorizeAndResolve && request.Opcode != identityproto.LookupGetAccount {
		return true
	}
	if len(reply.Records) != 1 {
		return false
	}
	account := &reply.Records[0]
	if !bytes.Equal(account.Name, request.Name) || account.AccountID == 0 || account.Epoch == ([16]byte{}) ||
		account.UID == 0 || account.UID == ^uint32(0) || account.GID == 0 || account.GID == ^uint32(0) ||
		request.Opcode == identityproto.LookupAuthorizeAndResolve && !account.Enabled {
		return false
	}
	for _, group := range account.Groups {
		if group == 0 || group == ^uint32(0) {
			return false
		}
	}
	return true
}
