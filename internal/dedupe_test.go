package nb

import (
	"fmt"
	"testing"
	"time"
)

// TestEventSeenEvictsOldestNotAll 守住去重表的淘汰策略。
//
// 旧实现超过 512 条就整表清空，仍在 10 分钟有效期内的事件 id 会被一起忘掉，
// 网关重放时那些事件会被再执行一次。现在只淘汰最老的，直到降到 384。
func TestEventSeenEvictsOldestNotAll(t *testing.T) {
	b := &Bot{seenEv: make(map[string]time.Time, 600)}
	now := time.Now()
	for i := 0; i < 600; i++ {
		// E0 最新，E599 最旧
		b.seenEv[fmt.Sprintf("E%d", i)] = now.Add(-time.Duration(i) * time.Millisecond)
	}

	if b.eventSeen("NEW") {
		t.Fatal("new id 不应被判为重复")
	}
	if n := len(b.seenEv); n > 512 {
		t.Fatalf("去重表仍有 %d 条，未被淘汰到阈值内", n)
	}
	if len(b.seenEv) == 0 {
		t.Fatal("去重表被整表清空：有效期内的事件会重新可被重放")
	}
	if _, ok := b.seenEv["E0"]; !ok {
		t.Fatal("最新的旧条目被误删")
	}
	if b.eventSeen("NEW") != true {
		t.Fatal("刚记录的事件应判为重复")
	}
}

// TestRoutesCapped 守住消息路由表的硬上限。
//
// 旧实现超过 4096 条后每条消息都全表扫一遍删过期项，快速消息（5 分钟内不过期）
// 时退化为 O(n²)；本地 20k 消息压测 rememberRoute 占 45% CPU。现在超上限后
// 一次性裁到一半，最新消息的路由必须还在。
func TestRoutesCapped(t *testing.T) {
	b := &Bot{routes: make(map[int64]route, maxRoutes+100)}
	for i := int64(1); i <= int64(maxRoutes+100); i++ {
		b.rememberRoute(i, SceneGroup, "G")
	}
	if n := len(b.routes); n > maxRoutes {
		t.Fatalf("routes = %d, want <= %d", n, maxRoutes)
	}
	latest := int64(maxRoutes + 100)
	if r, ok := b.routeOf(latest); !ok || r.Target != "G" {
		t.Fatalf("最新消息的路由被裁掉了: %+v, ok=%v", r, ok)
	}
}
