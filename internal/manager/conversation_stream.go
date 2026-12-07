package manager

import (
	"bytes"
	"context"
	"net/http"
)

const conversationResponseBuffer = 64

// A conversation response is a bounded view of the Manager-owned turn. A
// disconnected or slow client can recover through the durable session observer.
type conversationResponseStream struct {
	ctx    context.Context
	detach context.CancelFunc
	events chan []byte
}

func (s conversationResponseStream) Write(payload []byte) (int, error) {
	if s.ctx.Err() == nil {
		select {
		case s.events <- bytes.Clone(payload):
		default:
			s.detach()
		}
	}
	return len(payload), nil
}

func (s conversationResponseStream) Flush() {}

func (s conversationResponseStream) relay(w http.ResponseWriter) {
	response := http.NewResponseController(w)
	for {
		select {
		case <-s.ctx.Done():
			return
		case payload, ok := <-s.events:
			if !ok || s.ctx.Err() != nil {
				return
			}
			if _, err := w.Write(payload); err != nil {
				return
			}
			if err := response.Flush(); err != nil {
				return
			}
		}
	}
}
