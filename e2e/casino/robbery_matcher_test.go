package casino_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

// 普通聊天里出现「打劫」关键词不能被当成指令：
// 以前插件/guard 用 ^打劫 前缀匹配，导致“打劫结算的结果……”这类句子
// 被误触发（有全量消息时机器人回“打劫谁？”，没全量消息时回权限提示）。
func TestRobberyOrdinarySentenceDoesNotTrigger(t *testing.T) {
	chats := []string{
		"打劫结算的结果消息被自动撤回了，所以看起来一片“请不要戳星雨”特别乱。",
		"打劫是一种违法行为，大家不要模仿",
		"打劫！",
		"打劫谁？@对方 或者 打劫 对方的QQ号",
		"今天打劫 123456",
	}
	// 未开全量消息：普通句子既不应触发打劫插件，也不应触发 guard 的“需要全量消息”提示。
	h1 := newHarness(t)
	for _, text := range chats {
		if got := h1.say(t, "G_RBC_OFF", "U_RBC_OFF", text, 600*time.Millisecond); got != "" {
			t.Fatalf("未开全量消息时普通聊天 %q 被误触发: %q", text, got)
		}
	}
	// 开了全量消息：普通句子同样不能触发“打劫谁？”。
	h2 := newHarness(t)
	h2.markRecvAll(t, "G_RBC_ON")
	for _, text := range chats {
		if got := h2.say(t, "G_RBC_ON", "U_RBC_ON", text, 600*time.Millisecond); got != "" {
			t.Fatalf("全量消息下普通聊天 %q 被误触发: %q", text, got)
		}
	}
	// 真正的打劫指令仍必须正常工作：裸关键词、空格数字、无空格数字、全角空格数字。
	for _, cmd := range []string{"打劫", "打劫 123456", "打劫123456", "打劫　123456"} {
		got := h2.say(t, "G_RBC_ON", "U_RBC_ON", cmd, 5*time.Second)
		if got == "" {
			t.Fatalf("合法打劫指令 %q 没有回应", cmd)
		}
		if cmd == "打劫" && !strings.Contains(got, "打劫谁") {
			t.Fatalf("裸「打劫」应提示打劫谁，实际: %q", got)
		}
		if cmd != "打劫" && !strings.Contains(got, "太穷") {
			t.Fatalf("打劫数字目标 %q 应命中穷人保护，实际: %q", cmd, got)
		}
	}
}

// @目标 后带任何文字（如“打劫 @某人 备注”）属于普通聊天，不能匹配打劫指令，
// 也不能被 guard 当成需要全量消息的打劫命令拦截。
func TestRobberyAtTargetWithRemarkIgnored(t *testing.T) {
	checkNoReply := func(t *testing.T, h *harness, group string) {
		t.Helper()
		h.n++
		msgID := fmt.Sprintf("MSG_RBR%d", h.n)
		content := "打劫 <@" + h.u("U_RBR_TARGET") + "> 备注"
		if err := h.bot.Feed(fakeplatform.EventAs(h.gid(group), h.u("U_RBR_SEND"), "member", content, msgID)); err != nil {
			t.Fatal(err)
		}
		if got := h.recv(content, 700*time.Millisecond); got != "" {
			t.Fatalf("「%s」被错误匹配为指令，回复: %q", content, got)
		}
	}
	// 未开全量消息：不能触发 guard，也不能触发打劫插件。
	hOff := newHarness(t)
	checkNoReply(t, hOff, "G_RBR_OFF")
	// 已开全量消息：不能触发插件“打劫谁？”或真正执行打劫。
	hOn := newHarness(t)
	hOn.markRecvAll(t, "G_RBR_ON")
	checkNoReply(t, hOn, "G_RBR_ON")
	// 对照：不带备注的「打劫 @某人」仍是指令。
	hOn.n++
	content := "打劫 <@" + hOn.u("U_RBR_TARGET") + ">"
	if err := hOn.bot.Feed(fakeplatform.EventAs(hOn.gid("G_RBR_ON"), hOn.u("U_RBR_SEND"), "member", content, fmt.Sprintf("MSG_RBR_OK%d", hOn.n))); err != nil {
		t.Fatal(err)
	}
	if got := hOn.recv(content, 5*time.Second); got == "" {
		t.Fatal("不带备注的「打劫 @某人」应正常响应")
	} else if strings.Contains(got, "备注") {
		t.Fatalf("正常 @ 指令回复异常: %q", got)
	}
}
