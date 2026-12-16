package joinverify

// 会话生命周期相关的单元测试（不依赖机器人实例）。

import (
	"math/rand"
	"testing"
	"time"
)

func newerSession(key sessionKey) *session {
	return &session{
		key: key, selected: map[string]bool{}, attempts: 0,
		deadline: time.Now().Add(time.Minute),
		cfg:      config{TimeoutSec: 60, MaxAttempts: 3},
	}
}

// 验证中退群：会话应被取消；旧定时器随后触发也不能误伤新会话。
func TestCancelOnLeaveAndStaleTimer(t *testing.T) {
	p := &plugin{sessions: map[sessionKey]*session{}, rng: rand.New(rand.NewSource(1))}
	gid, uid := int64(1), int64(2)
	key := sessionKey{gid: gid, uid: uid}

	old := newerSession(key)
	p.sessions[key] = old

	// 退群 → 取消（ctx=nil，单测里不发消息）
	p.cancel(nil, gid, uid)
	if _, ok := p.sessions[key]; ok {
		t.Fatal("退群后会话应被删除")
	}

	// 旧定时器随后触发：不应把新会话当超时处理
	fresh := newerSession(key)
	p.sessions[key] = fresh
	p.onTimeout(nil, key, old)
	if got, ok := p.sessions[key]; !ok || got != fresh {
		t.Fatal("旧定时器不应删掉新会话")
	}
}
