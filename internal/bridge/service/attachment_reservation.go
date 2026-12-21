package service

import (
	"sync"
	"sync/atomic"

	"github.com/opencode-ai/opencode/internal/bridge"
)

const inboundAttachmentBudget int64 = 128 << 20

type attachmentReservation struct {
	once    sync.Once
	counter *atomic.Int64
	bytes   int64
}

func (r *attachmentReservation) Release() {
	if r != nil {
		r.once.Do(func() { r.counter.Add(-r.bytes) })
	}
}
func (s *Service) reserveAttachments(files []bridge.Attachment) (*attachmentReservation, bool) {
	var n int64
	for _, f := range files {
		size := int64(len(f.Content))
		if size > inboundAttachmentBudget-n {
			return nil, false
		}
		n += size
	}
	if n == 0 {
		return nil, true
	}
	for {
		old := s.attachmentBytes.Load()
		if n > inboundAttachmentBudget-old {
			return nil, false
		}
		if s.attachmentBytes.CompareAndSwap(old, old+n) {
			return &attachmentReservation{counter: &s.attachmentBytes, bytes: n}, true
		}
	}
}
