package gameplay_test

// 前置能力检查（plugin/guard）：
// 需要枚举群成员的指令，在"成员列表无权限 + 全量消息未确认"时被拦下并提示；
// 任意一条途径可用时原样放行。

import (
	"fmt"
	"strings"
	"testing"
	"time"

	_ "github.com/FloatTech/NanoBot/v2/plugin/guard"
)

const guardHint = "接收所有消息"

// TestGuardBlocksWhenNoMemberAccess: 没有成员列表权限、也没确认全量消息 → 拦截。
func TestGuardBlocksWhenNoMemberAccess(t *testing.T) {
	h := newHarnessOpts(t, 40012010) // 真实机器人的情况：无白名单
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_GD1_" + suffix
	u1 := "U_GD1_" + suffix

	got := h.say(t, group, u1, "娶群友", 20*time.Second)
	if !strings.Contains(got, guardHint) {
		t.Fatalf("应当被前置检查拦下并提示开启全量消息，实际: %q", got)
	}
	if strings.Contains(got, "群老婆") {
		t.Fatalf("被拦截后不应再走到 qqwife: %q", got)
	}
	t.Logf("hint: %s", truncate(got))
}

// TestGuardPassesWithMemberListAccess: 有成员列表权限 → 不拦截。
func TestGuardPassesWithMemberListAccess(t *testing.T) {
	h := newHarness(t) // 假平台的成员列表接口正常
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_GD2_" + suffix
	u1 := "U_GD2_" + suffix

	got := h.say(t, group, u1, "娶群友", 20*time.Second)
	if strings.Contains(got, guardHint) {
		t.Fatalf("有成员列表权限时不应拦截: %q", got)
	}
	if got == "" {
		t.Fatal("放行后 qqwife 应当给出回复")
	}
	t.Logf("qqwife: %s", truncate(got))
}

// TestGuardPassesWhenRecvAllKnown: 没成员列表权限，但已确认全量消息开启 → 放行。
func TestGuardPassesWhenRecvAllKnown(t *testing.T) {
	h := newHarnessOpts(t, 40012010)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_GD3_" + suffix
	u1 := "U_GD3_" + suffix
	u2 := "U_GD3B_" + suffix

	// 一条全量模式消息 → 基座判定"接收所有消息"已开
	full := []byte(fmt.Sprintf(`{"id":"EVT_GD3","op":0,"s":3,"t":"GROUP_MESSAGE_CREATE","d":{
		"id":"MSG_GD3","content":"随便聊聊","group_openid":"%s",
		"timestamp":"2026-11-17T12:00:00+08:00",
		"author":{"id":"%s","member_openid":"%s","username":"旁观者","member_role":"member"}}}`, group, u2, u2))
	if err := h.bot.Feed(full); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	got := h.say(t, group, u1, "娶群友", 20*time.Second)
	if strings.Contains(got, guardHint) {
		t.Fatalf("全量消息已确认开启时不应拦截: %q", got)
	}
	t.Logf("qqwife: %s", truncate(got))
}

// TestCapabilityCheckCommand: /能力检查 报告两条途径的状态。
func TestCapabilityCheckCommand(t *testing.T) {
	h := newHarnessOpts(t, 40012010)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_GD4_" + suffix
	u1 := "U_GD4_" + suffix

	got := h.say(t, group, u1, "能力检查", 20*time.Second)
	if !strings.Contains(got, "群成员列表") || !strings.Contains(got, "接收全量消息") || !strings.Contains(got, "主动消息") {
		t.Fatalf("能力检查输出不对: %q", got)
	}
	if !strings.Contains(got, "不可用") {
		t.Fatalf("无权限时应当显示不可用: %q", got)
	}
	t.Logf("check: %s", truncate(got))
}
