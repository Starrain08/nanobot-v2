package feedback_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// 设置反馈工单收集群：在目标群内发送指令即可把新工单汇总到该群，
// 工单卡片带管理员按钮；关闭后恢复原来的私聊通知超管行为。
func TestFeedbackCollectorGroupCommandAndRouting(t *testing.T) {
	h := newFBHarness(t)
	// 先确保测试开始前没有遗留配置，并注册清理，避免影响同进程其它用例。
	h.feedPrivate("U_ADMIN2_", "设置反馈收集群 关闭")
	if _, ok := h.waitFor("反馈工单收集群已关闭", 3*time.Second); !ok {
		t.Fatal("关闭反馈收集群没有回复")
	}
	t.Cleanup(func() {
		h.feedPrivate("U_ADMIN2_", "设置反馈收集群 关闭")
		_, _ = h.waitFor("反馈工单收集群已关闭", 1500*time.Millisecond)
	})

	// 普通成员不能设置。
	h.feed("G_COLLECTOR", "U_PLAIN", "member", "设置反馈收集群")
	time.Sleep(300 * time.Millisecond)
	h.feedPrivate("U_ADMIN2_", "设置反馈收集群 查看")
	view0, ok := h.waitFor("当前未设置反馈工单收集群", 3*time.Second)
	if !ok {
		t.Fatalf("普通成员不应能设置收集群，管理员查看却得到: %q", view0.Text())
	}

	// 超管在目标群不带参数发送：把当前群设为收集群。
	h.feed("G_COLLECTOR", "U_ADMIN_", "admin", "设置反馈收集群")
	setMsg, ok := h.waitFor("反馈工单收集群已设置为当前群", 3*time.Second)
	if !ok {
		t.Fatal("设置反馈收集群没有成功回执")
	}
	if !strings.Contains(setMsg.Path, h.gid("G_COLLECTOR")) {
		t.Fatalf("设置回执应发到当前群: %s", setMsg.Path)
	}
	if !strings.Contains(setMsg.Text(), h.gid("G_COLLECTOR")) {
		t.Fatalf("设置回执未显示当前收集群 openid: %s", setMsg.Text())
	}

	// 换一个群查看：应能看到已持久化的收集群 openid。
	h.feed("G_OTHER", "U_ADMIN_", "admin", "设置反馈收集群 查看")
	view1, ok := h.waitFor("当前反馈工单收集群", 3*time.Second)
	if !ok || !strings.Contains(view1.Text(), h.gid("G_COLLECTOR")) {
		t.Fatalf("查看收集群配置失败: %q", view1.Text())
	}

	// 从别的群提交反馈：回执回到提交群，工单卡片汇总到收集群且带管理按钮。
	id := h.submit("G_SRC", "U_SRC", "收集群路由测试反馈内容")
	card, ok := h.waitFor(fmt.Sprintf("## 反馈 #%d · 待处理", id), 3*time.Second)
	if !ok {
		t.Fatal("新反馈没有发送到收集群")
	}
	if !strings.Contains(card.Path, "/v2/groups/"+h.gid("G_COLLECTOR")+"/messages") {
		t.Fatalf("新反馈工单卡片应发到收集群 %s，实际 path=%s", h.gid("G_COLLECTOR"), card.Path)
	}
	if !strings.Contains(card.Text(), "收集群路由测试反馈内容") {
		t.Fatalf("收集群工单卡片缺反馈内容: %s", card.Text())
	}
	rawCard, _ := json.Marshal(card.Raw)
	for _, want := range []string{"fb:doing:", "fb:fixed:", "keyboard"} {
		if !strings.Contains(string(rawCard), want) {
			t.Fatalf("收集群工单卡片缺少 %q: %s", want, rawCard)
		}
	}
	// 配置了收集群后，新反馈不再私聊通知 super_openids。
	if n := h.countAll(fmt.Sprintf("收到新反馈 #%d", id), 600*time.Millisecond); n != 0 {
		t.Fatalf("配置了收集群后仍收到 %d 条私聊新反馈通知", n)
	}

	// 管理员可以直接在收集群处理工单，反馈人仍在原提交群收到修复通知。
	h.feed("G_COLLECTOR", "U_ADMIN_", "admin", fmt.Sprintf("反馈修复 %d 已收集处理", id))
	notice, ok := h.waitFor(fmt.Sprintf("**反馈 #%d 已修复**", id), 3*time.Second)
	if !ok {
		t.Fatal("在收集群处理后没有通知反馈人")
	}
	if !strings.Contains(notice.Path, h.gid("G_SRC")) || strings.Contains(notice.Path, h.gid("G_COLLECTOR")) {
		t.Fatalf("修复通知应回到原提交群，不应发到收集群: path=%s", notice.Path)
	}

	// 私聊关闭收集群：恢复私聊通知超管。
	h.feedPrivate("U_ADMIN2_", "设置反馈收集群 关闭")
	if _, ok := h.waitFor("反馈工单收集群已关闭", 3*time.Second); !ok {
		t.Fatal("关闭收集群没有回复")
	}
	id2 := h.submit("G_SRC2", "U_SRC2", "关闭收集群后恢复私聊通知")
	priv, ok := h.waitFor(fmt.Sprintf("收到新反馈 #%d", id2), 3*time.Second)
	if !ok {
		t.Fatal("关闭收集群后没有恢复私聊通知管理员")
	}
	if !strings.HasPrefix(priv.Path, "/v2/users/") {
		t.Fatalf("恢复后的通知应走私聊: path=%s", priv.Path)
	}
	// 关闭后不应再发送到旧收集群。
	if n := h.countAll(fmt.Sprintf("## 反馈 #%d", id2), 400*time.Millisecond); n != 0 {
		t.Fatalf("关闭收集群后工单仍发到了旧收集群 %d 次", n)
	}
}
