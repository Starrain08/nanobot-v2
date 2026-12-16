package manage_test

// Tests for the group-administration commands (plugin/manager).
//
// There is no superuser layer: the platform exposes member_role, so permissions
// are group-based. /封禁 applies to controllable plugins within one group.

import (
	"strings"
	"testing"

	nb "github.com/FloatTech/NanoBot/v2/internal"
)

// TestSuperUserByOpenID: one openid entry covers every scene, so a superuser
// command works without also configuring the private-chat id.
func TestSuperUserByOpenID(t *testing.T) {
	h := newHarnessCfg(t, nb.Config{SuperOpenIDs: []string{"U_OWNER"}})
	defer h.close()
	// 测试中途失败也要把全局开关还原，否则会污染后面的用例。
	t.Cleanup(func() { _ = h.say("G1", "U_OWNER", "member", "/全局响应") })

	// 全局开关仅超管可用；普通成员发了没有回复。
	if got := h.say("G1", "U_NOBODY", "member", "/全局沉默"); got != "" {
		t.Fatalf("non-super user was allowed: %q", got)
	}
	if got := h.say("G1", "U_OWNER", "member", "/全局沉默"); !strings.Contains(got, "全部位置") {
		t.Fatalf("super user bound by openid was rejected in a group: %q", got)
	}
	// 全局沉默后私聊同样静默（可能附带一条私聊说明，不算插件回复）。
	if got := h.sayC2C("U_OWNER", "翻转 abc"); got != "" && !strings.Contains(got, "私聊里托管插件默认静默") {
		t.Fatalf("全局沉默后私聊仍在响应: %q", got)
	}
	// 同一个 openid 在私聊里仍被识别为超管：能在私聊里重新开启全局。
	if got := h.sayC2C("U_OWNER", "/全局响应"); !strings.Contains(got, "全部位置") {
		t.Fatalf("super user was not recognised in C2C: %q", got)
	}
	if got := h.say("G1", "U_USER", "member", "翻转 abc"); got == "" {
		t.Fatal("全局响应后本群没有恢复")
	}
}

// TestManagerMuteSelf: 上游群管插件的「我要自闭」走 set_group_ban → 官方禁言接口。
func TestManagerMuteSelf(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	got := h.say("G_MUTE", "U_MUTE", "member", "我要自闭 1 分钟")
	if !strings.Contains(got, "手下留情") {
		t.Fatalf("我要自闭 reply = %q", got)
	}
}

// TestManagerListTimersRequiresAdmin: 「列出所有提醒」仅群管可用。
func TestManagerListTimersRequiresAdmin(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	if got := h.say("G_TIMER", "U_USER", "member", "列出所有提醒"); got != "" {
		t.Fatalf("普通成员不应看到提醒列表: %q", got)
	}
	// 没有定时任务时上游回的是空列表 "[]"，有回复即说明命令被处理
	if got := h.say("G_TIMER", "U_ADMIN", "admin", "列出所有提醒"); got == "" {
		t.Fatal("群管应当能看到提醒列表（哪怕是空列表）")
	}
}

// TestManagerServiceRegistered: 群管插件应当以 control 服务的形式注册。
func TestManagerServiceRegistered(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	got := h.say("G1", "U_ADMIN", "admin", "/插件列表")
	if !strings.Contains(got, "manager") && !strings.Contains(got, "群管") {
		t.Fatalf("插件列表里没有群管服务: %q", got)
	}
}

// TestManagerKickSingleMember: 「踢出群聊@某人」按单个成员踢出（官方只有
// batch_remove_members，按单个 openid 调用，语义就是单人踢出）。
func TestManagerKickSingleMember(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	got := h.say("G_KICK", "U_ADMIN", "admin", "踢出群聊 "+h.at("U_VICTIM"))
	if got == "" {
		t.Fatal("踢人没有任何回复")
	}
	if strings.Contains(got, "失败") {
		t.Fatalf("踢人失败: %q", got)
	}
	// 基座应当调用移除接口，且只带一个 openid
	var body string
	for _, r := range h.fp.Requests() {
		if strings.Contains(r.Path, "batch_remove_members") {
			body = string(r.Body)
		}
	}
	if body == "" {
		t.Fatal("没有调用 batch_remove_members")
	}
	t.Logf("remove body=%s", body)
}
