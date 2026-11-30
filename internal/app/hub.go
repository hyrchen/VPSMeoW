package app

import "sync"

// Event 是推给前端 SSE 的轻量通知，前端据此拉取对应片段。
type Event struct {
	Kind string // item | stock | digest | status（来源状态变化，ID 为 0）
	ID   int64
}

// Hub 为进程内广播；慢订阅者直接丢弃事件，不阻塞采集流程。
type Hub struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

func NewHub() *Hub { return &Hub{subs: map[chan Event]struct{}{}} }

func (h *Hub) Subscribe() (chan Event, func()) {
	ch := make(chan Event, 32)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

func (h *Hub) Publish(e Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- e:
		default:
		}
	}
}
