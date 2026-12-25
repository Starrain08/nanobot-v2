package manage_test

// manager（群管）各功能在官方 API 下的可用性回归：
//   - 踢人失败时不能谎报"被放逐"
//   - 定时提醒需要主动消息权限，没有就拒绝
//   - 入群欢迎在没有主动消息权限时静默跳过（不产生 40034027 错误）
//   - 撤回命令已移除（官方只能撤回机器人自己的消息）

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func TestKickReportsFailure(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	got := h.say("G_KICK", "U_ADMIN", "admin", "/踢出群聊 12345")
	if strings.Contains(got, "被放逐") {
		t.Fatalf("踢人失败却报成功: %q", got)
	}
	if got != "" && !strings.Contains(got, "失败") {
		t.Fatalf("回复不明确: %q", got)
	}
}

func TestReminderRejectedWithoutProactive(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fp.DenyProactive = true

	got := h.say("G_REMIND", "U_ADMIN", "admin", "/在12月1日的8点0分时提醒大家开会")
	if !strings.Contains(got, "主动发消息") {
		t.Fatalf("没允许主动消息却没拒绝: %q", got)
	}
	// 现在由 guard 统一前置门控拦截（不再进入 manager 的定时提醒 handler）。
	if !strings.Contains(got, "该功能依赖主动消息") || !strings.Contains(got, "允许主动发送") {
		t.Fatalf("应被 guard 主动消息门控拦截，实际: %q", got)
	}
	if strings.Contains(got, "记住了") {
		t.Fatalf("被 guard 拦截后不应继续进入 manager: %q", got)
	}
}

func TestWelcomeSkippedWithoutProactive(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	h.fp.DenyProactive = true

	// 先让基座认识这个群
	_ = h.say("G_WEL", "U1", "member", "hello")
	drain(t, h.fp.Sent)

	feedJoin(t, h, "G_WEL", "U_NEW")
	select {
	case r := <-h.fp.Sent:
		t.Fatalf("不允许主动消息时不该发欢迎语，却收到: %s", string(r.Body))
	case <-time.After(2 * time.Second):
	}
}

func TestRecallCommandRemoved(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	// 带引用回复的"撤回"应当没有任何处理（命令已移除）
	got := h.say("G_RECALL", "U_ADMIN", "admin", "撤回")
	if strings.Contains(got, "撤回") && strings.Contains(got, "成功") {
		t.Fatalf("撤回命令仍在工作: %q", got)
	}
}

// ---- helpers ----

func feedJoin(t *testing.T, h *harness, group, member string) {
	t.Helper()
	h.n++
	raw, err := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_JOIN%d", h.n), "op": 0, "s": h.n, "t": "GROUP_MEMBER_ADD",
		"d": map[string]interface{}{
			"timestamp": 1794896000, "group_openid": group, "member_openid": member,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bot.Feed(raw); err != nil {
		t.Fatalf("feed join: %v", err)
	}
}

func drain(t *testing.T, ch <-chan fakeplatform.Request) {
	t.Helper()
	for {
		select {
		case <-ch:
			continue
		case <-time.After(200 * time.Millisecond):
		}
		return
	}
}

// 欢迎语参数：官方文本消息不支持 @成员/图片，模板必须渲染成 markdown。
func TestWelcomeTemplateRendersMarkdown(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	// 关掉主动消息限制：这里只验证渲染，不验证权限
	h.fp.DenyProactive = false

	_ = h.say("G_TPL", "U_ADMIN", "admin", "/设置欢迎语 {avatar}欢迎{at}，{nickname} 加入 {groupname}（{uid}/{gid}）")
	got := h.say("G_TPL", "U_ADMIN", "admin", "/测试欢迎语")
	if !strings.Contains(got, "<qqbot-at-user") {
		t.Fatalf("{{at}} 没有渲染成官方 at 标签: %q", got)
	}
	if !strings.Contains(got, "![avatar") || !strings.Contains(got, "qlogo.cn") {
		t.Fatalf("{{avatar}} 没有渲染成 markdown 图片: %q", got)
	}
	if strings.Contains(got, "[CQ:") {
		t.Fatalf("不该残留 CQ 码: %q", got)
	}
	if !strings.Contains(got, "G_TPL") && !strings.Contains(got, "测试群") {
		t.Fatalf("{{groupname}} 没替换: %q", got)
	}
}
