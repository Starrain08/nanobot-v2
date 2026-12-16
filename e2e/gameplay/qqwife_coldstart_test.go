package gameplay_test

// 群老婆的"第一次开机"行为。
//
// 成员列表接口需要白名单，基座只能用"在本群说过话的人"兜底，所以刚开机时
// 候选池是空的：第一个人发 娶群友 只会得到"群里没有单身了"。有人陆续说话后
// 才真正能用。这个测试把这条行为固定下来。

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func TestQQWifeColdStart(t *testing.T) {
	// 模拟第一次使用：删掉数据库（目录本身由 control 在 init 时创建）
	_ = os.RemoveAll("data/qqwife/结婚登记表.db")

	h := newHarnessOpts(t, 40012010) // 真实机器人：成员列表无权限
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_COLD_" + suffix
	u1 := "U_COLD_A_" + suffix
	u2 := "U_COLD_B_" + suffix

	// 只有自己说过话
	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs(group, u1, "member", "hi", "MSG_C1_"+suffix)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	// 先让基座确认"接收所有消息"已开，绕过前置检查，单独验证插件行为
	h.markRecvAll(t, group)
	first := h.say(t, group, u1, "娶群友", 20*time.Second)
	if !strings.Contains(first, "没有ta人是单身") {
		t.Fatalf("冷启动只有一个人时应当提示没有单身，实际: %q", first)
	}

	// 第二个人出现后可以正常结婚
	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs(group, u2, "member", "hello", "MSG_C2_"+suffix)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)

	second := h.say(t, group, u1, "娶群友", 30*time.Second)
	if strings.Contains(second, "没有ta人是单身") {
		t.Fatalf("两个人之后不该再提示没有单身: %q", second)
	}
	if strings.Contains(second, "[ERROR]") {
		t.Fatalf("娶群友 报错: %q", second)
	}
	t.Logf("cold=%q warm=%q", truncate(first), truncate(second))
}

// TestQQWifeFavorListEmpty: 全新数据库里没有任何好感度记录时，「好感度列表」
// 必须给出空列表的图片，而不是 "sqlite: null result"。
func TestQQWifeFavorListEmpty(t *testing.T) {
	_ = os.RemoveAll("data/qqwife/结婚登记表.db")

	h := newHarnessOpts(t, 40012010)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_FAV_" + suffix
	u1 := "U_FAV_A_" + suffix

	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs(group, u1, "member", "hi", "MSG_FV1_"+suffix)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	got := h.say(t, group, u1, "好感度列表", 30*time.Second)
	if strings.Contains(got, "null result") || strings.Contains(got, "[ERROR]") {
		t.Fatalf("空好感度列表不应该报错: %q", got)
	}
	if !strings.Contains(got, "[image]") {
		t.Fatalf("空好感度列表应该返回一张空表图片，实际: %q", got)
	}
}
