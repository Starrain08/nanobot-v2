package manage_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	_ "github.com/FloatTech/NanoBot/v2/plugin/btn"
	_ "github.com/FloatTech/NanoBot/v2/plugin/guard"
)

func feedJoinRaw(t *testing.T, h *harness, groupOID, memberOID string) {
	t.Helper()
	h.n++
	raw, err := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_JLJOIN%d", h.n), "op": 0, "s": h.n, "t": "GROUP_MEMBER_ADD",
		"d": map[string]interface{}{
			"timestamp": 1794896000, "group_openid": groupOID, "member_openid": memberOID,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bot.Feed(raw); err != nil {
		t.Fatalf("feed join: %v", err)
	}
}

func feedLeaveRaw(t *testing.T, h *harness, groupOID, memberOID string) {
	t.Helper()
	h.n++
	raw, err := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_JLLEFT%d", h.n), "op": 0, "s": h.n, "t": "GROUP_MEMBER_REMOVE",
		"d": map[string]interface{}{
			"timestamp": 1794896100, "group_openid": groupOID, "member_openid": memberOID,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bot.Feed(raw); err != nil {
		t.Fatalf("feed leave: %v", err)
	}
}

func waitNoSend(t *testing.T, h *harness, d time.Duration, what string) {
	t.Helper()
	select {
	case r := <-h.fp.Sent:
		t.Fatalf("%s，却收到发送: %s", what, string(r.Body))
	case <-time.After(d):
	}
}

// 关闭后不再发入群/退群提示；开启后恢复；支持顿号/斜杠别名；
// 开启命令受 guard 主动消息门控，关闭命令在未授权时仍可执行。
func TestJoinLeaveNoticeToggleCommands(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	group := fmt.Sprintf("G_JL_%d", time.Now().UnixNano())
	groupOID := h.gid(group)
	drain(t, h.fp.Sent)

	// 普通成员不能操作。
	if got := h.say(group, "U_JL_MEMBER", "member", "/关闭入群退群提示"); got != "" {
		t.Fatalf("普通成员不应能关闭入群退群提示: %q", got)
	}
	// 旧称/别名不再识别，避免指令混乱。
	for _, oldAlias := range []string{"/关闭入群退群消息提示", "/关闭入群、退群消息提示", "/关闭入群/退群消息提示"} {
		if got := h.say(group, "U_JL_ADMIN", "admin", oldAlias); got != "" {
			t.Fatalf("旧别名 %q 不应再被识别，却收到回复: %q", oldAlias, got)
		}
	}

	// 关闭 → 新成员入群不发任何提示。
	got := h.say(group, "U_JL_ADMIN", "admin", "/关闭入群退群提示")
	if !strings.Contains(got, "已关闭入群退群提示") {
		t.Fatalf("关闭提示回复异常: %q", got)
	}
	drain(t, h.fp.Sent)
	feedJoinRaw(t, h, groupOID, h.uid("U_JL_NEW1"))
	waitNoSend(t, h, 500*time.Millisecond, "关闭后入群不应发提示")

	// 退群也不发。
	feedLeaveRaw(t, h, groupOID, h.uid("U_JL_NEW1"))
	waitNoSend(t, h, 500*time.Millisecond, "关闭后退群不应发提示")

	// 开启 → 新成员入群恢复欢迎提示。
	got = h.say(group, "U_JL_ADMIN", "admin", "/开启入群退群提示")
	if !strings.Contains(got, "已开启入群退群提示") {
		t.Fatalf("开启提示回复异常: %q", got)
	}
	drain(t, h.fp.Sent)
	feedJoinRaw(t, h, groupOID, h.uid("U_JL_NEW2"))
	deadline := time.Now().Add(3 * time.Second)
	seenWelcome := false
	for time.Now().Before(deadline) && !seenWelcome {
		select {
		case r := <-h.fp.Sent:
			var body struct {
				Content  string `json:"content"`
				Markdown struct {
					Content string `json:"content"`
				} `json:"markdown"`
			}
			_ = json.Unmarshal(r.Body, &body)
			txt := body.Content + body.Markdown.Content
			if strings.Contains(txt, "欢迎") {
				seenWelcome = true
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
	if !seenWelcome {
		t.Fatal("开启后新成员入群应发送欢迎提示")
	}

	// 未允许主动消息时（使用新 harness/新群，避免此前已缓存的授权影响）：
	// 开启被 guard 前置门控拦截；关闭仍可执行。
	h2 := newHarness(t)
	defer h2.close()
	h2.fp.DenyProactive = true
	group2 := fmt.Sprintf("G_JL_DENY_%d", time.Now().UnixNano())
	got = h2.say(group2, "U_JL_ADMIN2", "admin", "/开启入群退群提示")
	if !strings.Contains(got, "该功能依赖主动消息") || !strings.Contains(got, "允许主动发送") {
		t.Fatalf("开启命令应被 guard 主动消息门控拦截，实际: %q", got)
	}
	if strings.Contains(got, "已开启入群退群提示") {
		t.Fatalf("被门控拦截时不应提示已开启: %q", got)
	}
	got = h2.say(group2, "U_JL_ADMIN2", "admin", "/关闭入群退群提示")
	if !strings.Contains(got, "已关闭入群退群提示") {
		t.Fatalf("未允许主动消息时仍应允许关闭提示: %q", got)
	}
}

// 按钮测试的说明必须反映当前平台事实：自定义/回调按钮已开放，不再声称
// “回调权限未开通/需邮件申请”，并说明本人限定与真实排查方法。
func TestButtonTestHintIsCurrent(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	got := h.say("G_BTN_HINT_"+fmt.Sprint(time.Now().UnixNano()), "U_BTN_ADMIN", "admin", "/按钮测试")
	if !strings.Contains(got, "按钮能力测试") || !strings.Contains(got, "自定义按钮**已开放**") {
		t.Fatalf("按钮测试回复缺少当前能力说明: %q", got)
	}
	for _, want := range []string{"仅限触发「按钮测试」的本人点击", "无权限操作", "操作成功", "无需额外申请权限"} {
		if !strings.Contains(got, want) {
			t.Fatalf("按钮测试回复缺少 %q: %q", want, got)
		}
	}
	for _, stale := range []string{"访问远程服务超时* → **回调权限未开通", "需邮件申请", "回调权限未开通"} {
		if strings.Contains(got, stale) {
			t.Fatalf("按钮测试回复仍含过期错误提示 %q: %q", stale, got)
		}
	}
}
