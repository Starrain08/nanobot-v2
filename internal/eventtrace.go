package nb

// 事件追踪：记录"网关到底推了什么事件"。
//
// 排查"入群/退群没反应"这类问题时，最需要的是确认事件有没有到达——
// 如果平台根本没推，插件再怎么写也没用。这里保存最近若干个事件类型，
// 插件的 /事件诊断 指令会把它们打印出来。

import (
	"sync"
	"time"
)

const eventTraceSize = 48

// EventTrace 是一条"收到过的事件"记录。
type EventTrace struct {
	Type string
	At   time.Time
}

type eventTraceRing struct {
	mu   sync.Mutex
	buf  []EventTrace
	next int
}

func newEventTraceRing() *eventTraceRing {
	return &eventTraceRing{buf: make([]EventTrace, 0, eventTraceSize)}
}

func (r *eventTraceRing) add(typ string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.buf) < eventTraceSize {
		r.buf = append(r.buf, EventTrace{Type: typ, At: time.Now()})
		return
	}
	r.buf[r.next] = EventTrace{Type: typ, At: time.Now()}
	r.next = (r.next + 1) % eventTraceSize
}

func (r *eventTraceRing) list(limit int) []EventTrace {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]EventTrace, 0, len(r.buf))
	// 从最旧的开始
	for i := 0; i < len(r.buf); i++ {
		idx := (r.next + i) % len(r.buf)
		if idx < len(r.buf) {
			out = append(out, r.buf[idx])
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

// notesRecent 记录一次事件类型（由 handlePayload 调用）。
func (b *Bot) noteRawEvent(typ string) {
	if typ == "" || b.trace == nil {
		return
	}
	b.trace.add(typ)
}

// RecentEvents 返回最近收到的事件类型（最旧在前）。
func (b *Bot) RecentEvents(limit int) []EventTrace {
	if b.trace == nil {
		return nil
	}
	return b.trace.list(limit)
}
