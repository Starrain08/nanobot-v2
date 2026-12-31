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

// 提交分两段：第一次点「提交」只进入确认并回显已选格子，第二次才真正判卷；
// 修改选择/重置会取消待确认状态。回显按格子顺序排序，便于用户核对残留选择。
func TestSubmitConfirmStageAndSelectedFormat(t *testing.T) {
	key := sessionKey{gid: 1, uid: 2}
	s := newerSession(key)
	if s.submitStage("E2") {
		t.Fatal("第一次提交应进入待确认而不是直接判卷")
	}
	if !s.submitStage("E2") {
		t.Fatal("第二次提交应确认判卷")
	}
	if s.submitStage("E2") {
		t.Fatal("判卷后 confirming 应复位，下一次提交重新进入确认")
	}
	// 有待确认时修改格子，应取消待确认。
	s.submitStage("E2")
	s.toggle("E2")
	if s.submitStage("E2、E3") {
		t.Fatal("修改选择后应取消上一次待确认，首次提交只回显")
	}
	s.clear()
	if s.submitStage("E2") {
		t.Fatal("reset/clear 后应取消待确认")
	}
	// 确认必须对应同一份选区：确认后选区签名不一致时重新进入确认，不能直接判卷。
	if s.submitStage("A1") {
		t.Fatal("首次提交应进入确认")
	}
	if s.submitStage("A1、B1") {
		t.Fatal("选区签名变化后必须重新确认")
	}
	if got := formatSelectedCells(map[string]bool{"E2": true, "C2": true}); got != "C2、E2" {
		t.Fatalf("已选回显排序/格式 = %q, want %q", got, "C2、E2")
	}
	if got := formatSelectedCells(nil); got != "（无）" {
		t.Fatalf("空选择回显 = %q", got)
	}
}
