package nb

// 运行期自检数据。
//
// 「指令没反应」时最需要区分两件事：事件有没有到、回复有没有发出去。
// 这里记几个便宜到可以一直开着的计数，供 /自检 展示，也方便线上排查。

import (
	"sync/atomic"
	"time"
)

// Telemetry 是一次运行期快照。
type Telemetry struct {
	Uptime      time.Duration
	Events      int64            // 收到的事件总数
	EventsByKey map[string]int64 // 按事件类型统计
	LastEvent   string           // 最近一条事件类型
	SendsOK     int64
	SendsFailed int64
	SelfID      int64
	Transport   string
	Intents     int
}

// noteEvent 记录事件计数（handlePayload 的第一行调用）。
func (b *Bot) noteEvent(typ string) {
	b.evCount.Add(1)
	b.lastEvent.Store(typ)
	v, ok := b.evByType.Load(typ)
	if !ok {
		v, _ = b.evByType.LoadOrStore(typ, &atomic.Int64{})
	}
	v.(*atomic.Int64).Add(1)
}

// noteSend 记录一次发送结果。
func (b *Bot) noteSend(ok bool) {
	if ok {
		b.sendOK.Add(1)
		return
	}
	b.sendFail.Add(1)
}

// Telemetry 返回当前快照。
func (b *Bot) Telemetry() Telemetry {
	t := Telemetry{
		Uptime:      time.Since(b.createdAt),
		Events:      b.evCount.Load(),
		EventsByKey: make(map[string]int64, 8),
		SendsOK:     b.sendOK.Load(),
		SendsFailed: b.sendFail.Load(),
		SelfID:      b.selfID,
		Transport:   b.cfg.Transport,
		Intents:     int(b.intents.Load()),
	}
	if v, ok := b.lastEvent.Load().(string); ok {
		t.LastEvent = v
	}
	b.evByType.Range(func(k, v interface{}) bool {
		t.EventsByKey[k.(string)] = v.(*atomic.Int64).Load()
		return true
	})
	return t
}
