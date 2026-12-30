package gameplay_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
	_ "github.com/FloatTech/NanoBot/v2/plugin/funny"
	_ "github.com/FloatTech/NanoBot/v2/plugin/shindan"
)

func TestGameplayMatcherRejectsOrdinaryChat(t *testing.T) {
	h := newHarness(t)
	cases := []string{
		// score：获得签到背景没有文字参数
		"获得签到背景了吗",
		"获得签到背景是什么意思",
		// wallet：查看钱包余额/查看我的钱包是指令，不是前缀
		"查看我的钱包余额",
		"查询查看钱包余额的方法",
		"钱包转账什么时候到账",
		// funny：讲个笑话/夸夸后没有空白分隔不是指令
		"讲个笑话吗",
		"夸夸群是什么",
		// shindan：测定关键字后紧接其它字不是指令
		"卖萌可耻",
		"今日老婆是谁",
		"异世界转生是什么意思",
		"今天是什么少女呢",
	}
	for _, text := range cases {
		h.n++
		if err := h.bot.Feed(fakeplatform.EventFullAs("G_AUDIT_GAME", "U_AUDIT", "member", text, fmt.Sprintf("MSG_AG%d", h.n))); err != nil {
			t.Fatal(err)
		}
		select {
		case r := <-h.fp.Sent:
			t.Fatalf("普通聊天 %q 被误触发，回复: %s", text, string(r.Body))
		case <-time.After(500 * time.Millisecond):
		}
	}
}
