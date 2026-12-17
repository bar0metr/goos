package remoteadmission

import (
	"testing"

	"goos/kernel/handle"
	"goos/kernel/ipc"
	"goos/userspace/identityproto"
)

func TestLookupDiscardsUncertainEndpoint(t *testing.T) {
	for _, fault := range []string{"send", "timeout", "late", "malformed", "empty success", "wrong account", "reserved UID"} {
		t.Run(fault, func(t *testing.T) {
			var cache handle.ID = 17
			var opens, sends, receives int
			var closed []handle.ID
			request := &identityproto.Request{Opcode: identityproto.LookupGetAccount, Name: []byte("alice")}
			open := func() handle.ID { opens++; return 23 }
			closeHandle := func(id handle.ID) { closed = append(closed, id) }
			send := func(session uint64, message ipc.Message) bool {
				sends++
				if session == 17 {
					return fault != "send"
				}
				return session == 23 && message.Correlation == 102
			}
			receive := func(session uint64) (ipc.Message, ipc.Status) {
				receives++
				var reply ipc.Message
				if session == 17 && fault == "timeout" {
					return reply, ipc.StatusTimeout
				}
				corr := uint64(102)
				if session == 17 {
					corr = 101
					if fault == "late" {
						corr = 100
					}
				}
				response := identityproto.Reply{Opcode: request.Opcode, Result: identityproto.ResultOK,
					Records: []identityproto.Record{{Kind: identityproto.RecordAccount, Name: []byte("alice"), AccountID: 1, Epoch: [16]byte{1}, UID: 70000, GID: 80000, Enabled: true}}}
				if session == 17 {
					switch fault {
					case "wrong account":
						response.Records[0].Name = []byte("bob")
					case "reserved UID":
						response.Records[0].UID = ^uint32(0)
					default:
						response.Result, response.Records = identityproto.ResultDenied, nil
					}
				}
				if !identityproto.EncodeReply(&response, corr, &reply) {
					t.Fatal("encode test reply")
				}
				if session == 17 && fault == "malformed" {
					reply.HandleCount, reply.Handles[0] = 1, 44
				}
				if session == 17 && fault == "empty success" {
					// Change the encoded result byte; leave the record count zero.
					reply.Payload[1] = byte(identityproto.ResultOK)
				}
				return reply, ipc.StatusOK
			}
			if _, ok := Lookup(&cache, open, closeHandle, send, receive, request, 101); ok || cache != 0 || sends != 1 || opens != 0 {
				t.Fatal("uncertain exchange was accepted or retried")
			}
			if fault == "malformed" {
				if len(closed) != 2 || closed[0] != 44 {
					t.Fatalf("malformed reply attachment not closed: %v", closed)
				}
				closed = closed[1:]
			}
			if len(closed) != 1 || closed[0] != 17 || (fault == "send" && receives != 0) {
				t.Fatalf("old endpoint lifecycle: closed=%v receives=%d", closed, receives)
			}
			if reply, ok := Lookup(&cache, open, closeHandle, send, receive, request, 102); !ok || reply.Result != identityproto.ResultOK || cache != 23 || opens != 1 || sends != 2 {
				t.Fatalf("fresh endpoint exchange: reply=%+v cache=%d opens=%d sends=%d", reply, cache, opens, sends)
			}
		})
	}
}
