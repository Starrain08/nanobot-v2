package chat_test

import (
	"fmt"
	"testing"
	"time"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func TestChatCpstoryMatcherRejectsOrdinaryChat(t *testing.T) {
	h := newHarness(t)
	const group = "G_AUDIT_CHAT"
	// 明确关闭全量消息：普通聊天里的“组cp是什么意思”也不该被 guard 拦成指令。
	h.bot.Caps().SetRecvAll(nb.SceneGroup, group, false)
	cases := []string{
		"磕cp是什么意思",
		"组cp是什么意思",
		"组cp是啥东西",
		"我想设置温度25度了",
		"把房间设置温度25一下吧",
	}
	for _, text := range cases {
		h.n++
		if err := h.bot.Feed(fakeplatform.EventFullAs(group, "U_AUDIT", "member", text, fmt.Sprintf("MSG_AC%d", h.n))); err != nil {
			t.Fatal(err)
		}
		select {
		case r := <-h.fp.Sent:
			t.Fatalf("普通聊天 %q 被误触发，回复: %s", text, string(r.Body))
		case <-time.After(450 * time.Millisecond):
		}
	}
}
