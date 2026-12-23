package utility

import (
	"bytes"
	"goos/kernel/handle"
	"goos/kernel/ipc"
	"goos/kernel/kcall"
	"goos/kernel/vfs"
	"testing"
)

func attachmentPairRequest() vfs.Request {
	return vfs.Request{
		Operation: vfs.OperationSetXattr,
		Path:      bytes.Repeat([]byte("p"), 300),
		Target:    []byte("user.a"),
		Size:      3,
	}
}

func TestVFSAttachmentPairPreSendCleanup(t *testing.T) {
	const dataHandle = handle.ID(99)
	t.Run("deadline-before-send", func(t *testing.T) {
		service := newScript()
		s := newFiles(service)
		releases := 0
		attachments := vfsAttachments{data: dataHandle, releaseData: func() { releases++ }}
		now := func() (uint64, kcall.Status) { return 10, kcall.StatusOK }
		if _, ok := s.exchangeAttachments(attachmentPairRequest(), attachments, 1, 1, 10, now, nil); ok {
			t.Fatal("expired attachment exchange succeeded")
		}
		if len(service.sent) != 0 {
			t.Fatalf("expired exchange sent %v", service.sent)
		}
		pathHandle := handle.ID(1)
		if len(service.closed) != 2 || service.closed[0] != pathHandle || service.closed[1] != dataHandle {
			t.Fatalf("unsent duplicates closed: %v, want [%d %d]", service.closed, pathHandle, dataHandle)
		}
		if releases != 0 {
			t.Fatalf("unsent data page released %d times", releases)
		}
		if s.bound() != 7 || len(s.quarantined) != 0 || s.paths.memory == nil || len(s.paths.retired) != 0 {
			t.Fatalf("unsent expiry changed session: bound=%d quarantined=%d retired=%d", s.bound(), len(s.quarantined), len(s.paths.retired))
		}
	})
	t.Run("send-failure", func(t *testing.T) {
		service := newScript()
		service.sendStatus = kcall.StatusResourceExhausted
		s := newFiles(service)
		releases := 0
		attachments := vfsAttachments{data: dataHandle, releaseData: func() { releases++ }}
		if _, ok := s.exchangeAttachments(attachmentPairRequest(), attachments, 1, 1, 0, nil, nil); ok {
			t.Fatal("failed send accepted")
		}
		if len(service.sent) != 0 {
			t.Fatalf("failed send reached service: %v", service.sent)
		}
		pathHandle := handle.ID(1)
		if len(service.closed) != 2 || service.closed[0] != pathHandle || service.closed[1] != dataHandle {
			t.Fatalf("failed-send duplicates closed: %v, want [%d %d]", service.closed, pathHandle, dataHandle)
		}
		if releases != 0 {
			t.Fatalf("unsent data page released %d times", releases)
		}
		if s.bound() != 0 || len(s.quarantined) != 1 || s.paths.memory == nil || len(s.paths.retired) != 0 {
			t.Fatalf("failed send changed attachment ownership: bound=%d quarantined=%d retired=%d",
				s.bound(), len(s.quarantined), len(s.paths.retired))
		}
	})
	t.Run("encode-failure", func(t *testing.T) {
		service := newScript()
		s := newFiles(service)
		releases := 0
		attachments := vfsAttachments{data: dataHandle, releaseData: func() { releases++ }}
		request := attachmentPairRequest()
		request.Target = nil
		if _, ok := s.exchangeAttachments(request, attachments, 1, 1, 0, nil, nil); ok {
			t.Fatal("invalid request accepted")
		}
		if len(service.sent) != 0 {
			t.Fatalf("invalid request reached service: %v", service.sent)
		}
		pathHandle := handle.ID(1)
		if len(service.closed) != 2 || service.closed[0] != pathHandle || service.closed[1] != dataHandle {
			t.Fatalf("encode-failure duplicates closed: %v, want [%d %d]", service.closed, pathHandle, dataHandle)
		}
		if releases != 0 {
			t.Fatalf("encode-failed data page released %d times", releases)
		}
		if s.bound() != 7 || len(s.quarantined) != 0 || s.paths.memory == nil || len(s.paths.retired) != 0 {
			t.Fatalf("encode failure changed session: bound=%d quarantined=%d retired=%d",
				s.bound(), len(s.quarantined), len(s.paths.retired))
		}
	})
}

func TestVFSAttachmentPairPostSendReleasesOnce(t *testing.T) {
	const dataHandle = handle.ID(99)
	for _, tc := range []struct {
		name  string
		setup func(*scriptedService)
	}{
		{"timeout", func(service *scriptedService) { service.status = kcall.StatusTimeout }},
		{"malformed-reply", func(service *scriptedService) {
			service.reply = func(message ipc.Message) ipc.Message {
				reply := replyTo(message, nil, nil)
				reply.Correlation++
				return reply
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := newScript()
			tc.setup(service)
			s := newFiles(service)
			releases := 0
			attachments := vfsAttachments{data: dataHandle, releaseData: func() { releases++ }}
			if _, ok := s.exchangeAttachments(attachmentPairRequest(), attachments, 1, 1, 0, nil, nil); ok {
				t.Fatal("post-send failure accepted")
			}
			if len(service.sent) != 1 || service.sent[0] != 7 {
				t.Fatalf("sent endpoints %v, want [7]", service.sent)
			}
			message := service.last[7]
			pathHandle := handle.ID(1)
			if message.HandleCount != 2 || message.Handles[0] != pathHandle || message.Handles[1] != dataHandle {
				t.Fatalf("attachments HandleCount=%d Handles=%v, want 2 [%d %d]",
					message.HandleCount, message.Handles[:message.HandleCount], pathHandle, dataHandle)
			}
			if releases != 1 {
				t.Fatalf("post-send data page released %d times, want 1", releases)
			}
			if len(service.closed) != 0 {
				t.Fatalf("transferred attachments closed by client: %v", service.closed)
			}
			if s.bound() != 0 || len(s.quarantined) != 1 || s.quarantined[0] != 7 ||
				s.paths.memory != nil || len(s.paths.retired) != 1 {
				t.Fatalf("post-send failure ownership: bound=%d quarantined=%v retired=%d",
					s.bound(), s.quarantined, len(s.paths.retired))
			}
		})
	}
}
