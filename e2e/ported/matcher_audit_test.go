package ported_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

// 普通聊天包含/以指令关键字开头，但不符合完整指令语法时，不能被插件误触发。
func TestPortedMatcherRejectsOrdinaryChat(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	cases := []string{
		// choose：必须有“还是”分隔的至少两个选项
		"选择困难症怎么办",
		"选择困难",
		"选择 A 然后 B",
		// httpcat：http 后只能是状态码数字
		"http 请求失败了",
		"http协议是什么",
		"https://example.com",
		"http 404是什么意思",
		// tarot：解牌/牌阵必须是指令式分隔
		"解塔罗牌是什么意思",
		"塔罗牌阵是什么",
		"塔罗牌阵怎么摆",
	}
	for _, text := range cases {
		h.n++
		if err := h.bot.Feed(fakeplatform.Event("G_PORTED", "U_AUDIT", text, fmt.Sprintf("MSG_AUDIT%d", h.n))); err != nil {
			t.Fatal(err)
		}
		select {
		case r := <-h.fp.Sent:
			t.Fatalf("普通聊天 %q 被误触发，回复: %s", text, string(r.Body))
		case <-time.After(450 * time.Millisecond):
		}
	}
}
