package gameplay_test

// qqwife（群老婆）移植验证。
//
// 上游依赖 get_group_member_list（需要白名单 11253），基座在无权限时用
// "最近在本群说过话的人" 兜底，所以测试先把两个人喂进群，再发指令。

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	_ "github.com/FloatTech/NanoBot/v2/plugin/qqwife"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

func TestQQWifeMarryAndList(t *testing.T) {
	h := newHarnessOpts(t, 40012010) // 走"成员列表无权限"的真实路径
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_WIFE_" + suffix
	u1 := "U_WIFE_A_" + suffix
	u2 := "U_WIFE_B_" + suffix

	// 先让两个人在群里说话，让基座的成员缓存有内容。
	for i, u := range []string{u1, u2} {
		h.n++
		if err := h.bot.Feed(fakeplatform.EventAs(group, u, "member", "hi", fmt.Sprintf("MSG_W%d_%s", i, suffix))); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// qqwife 用了 ApplySingle(GroupSingle)，上一条命令的处理没结束时下一条会被
	// 直接拒绝（"民政局门口排长队"），所以每条之间等一会儿。
	h.markRecvAll(t, group) // 绕过 plugin/guard，测试 qqwife 本身
	time.Sleep(1500 * time.Millisecond)
	marry := h.say(t, group, u1, "娶群友", 30*time.Second)
	if strings.Contains(marry, "[ERROR]") {
		t.Fatalf("娶群友 报错: %q", marry)
	}
	if marry == "" {
		t.Fatal("娶群友 没有回复")
	}

	time.Sleep(1500 * time.Millisecond)
	list := h.say(t, group, u1, "群老婆列表", 30*time.Second)
	if strings.Contains(list, "[ERROR]") {
		t.Fatalf("群老婆列表 报错: %q", list)
	}
	if list == "" {
		t.Fatal("群老婆列表 没有回复")
	}

	time.Sleep(1500 * time.Millisecond)
	favor := h.say(t, group, u1, "好感度列表", 30*time.Second)
	if strings.Contains(favor, "[ERROR]") {
		t.Fatalf("好感度列表 报错: %q", favor)
	}
	if strings.Contains(favor, "排长队") {
		t.Fatalf("好感度列表 被反并发拦截: %q", favor)
	}

	t.Logf("娶群友=%q", truncate(marry))
	t.Logf("群老婆列表=%q", truncate(list))
	t.Logf("好感度列表=%q", truncate(favor))
}

// TestQQWifeNoAtWithoutMention: 开启全量消息后，普通发言也能触发指令，
// 这时回复里不该再 @ 说话人；用户真的 @ 了机器人才补 @。
func TestQQWifeNoAtWithoutMention(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_NOAT") // 绕过前置能力检查
	h.markRecvAll(t, "G_AT")

	// 1) 普通发言（GROUP_MESSAGE_CREATE，没有 at）
	full := h.sayDrainFull(t, "G_NOAT", "U_NOAT", "娶群友", 30*time.Second)
	if full == "" {
		t.Fatal("全量消息模式下 娶群友 没有回复")
	}
	if strings.Contains(full, "qqbot-at-user") {
		t.Fatalf("非 @ 触发时不该 @ 说话人: %q", truncate(full))
	}

	// 2) @ 机器人触发（GROUP_AT_MESSAGE_CREATE）
	at := h.sayDrain(t, "G_AT", "U_AT", "娶群友", 30*time.Second)
	if at == "" {
		t.Fatal("@ 触发时 娶群友 没有回复")
	}
	if !strings.Contains(at, `<qqbot-at-user id="`) {
		t.Fatalf("@ 触发时应当带真正的 @ 标签: %q", truncate(at))
	}
	if strings.Contains(at, "<@") {
		t.Fatalf("不应再使用弃用的 <@openid> 写法: %q", truncate(at))
	}
}

// TestQQWifeAvatarInlined: 头像要内嵌在 markdown 里（图文混排，与 xiaotu 一致），
// 而不是 markdown + 单独一条图片消息。
func TestQQWifeAvatarInlined(t *testing.T) {
	h := newHarness(t)
	// 每次换一组群/用户：qqwife 的婚姻状态存在 data 里，复用会命中
	// "娶过别人"分支，头像 uid 也不在当前进程的 openid 映射里。
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_AV_" + suffix
	target := "U_AV_T_" + suffix
	asker := "U_AV_A_" + suffix
	h.markRecvAll(t, group)
	h.sayDrain(t, group, target, "你好", 5*time.Second) // 让基座记下这个人

	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs(group, asker, "member", "娶群友", "MSG_AV"+suffix)); err != nil {
		t.Fatal(err)
	}

	var mdCount, mediaCount int
	var mdBody string
	deadline := time.After(30 * time.Second)
	for mdCount == 0 {
		select {
		case r := <-h.fp.Sent:
			var body struct {
				MsgType  int `json:"msg_type"`
				Markdown struct {
					Content string `json:"content"`
				} `json:"markdown"`
				Media interface{} `json:"media"`
			}
			_ = json.Unmarshal(r.Body, &body)
			switch {
			case body.MsgType == 2 && body.Markdown.Content != "":
				mdCount++
				mdBody = body.Markdown.Content
			case body.MsgType == 7 && body.Media != nil:
				mediaCount++
			}
		case <-deadline:
			t.Fatal("没有收到 markdown 回复")
		}
	}
	if !strings.Contains(mdBody, "![") || !strings.Contains(mdBody, "qlogo.cn") {
		t.Fatalf("markdown 里没有内嵌头像: %q", mdBody)
	}
	if mediaCount > 0 {
		t.Fatalf("不应该再单独发图片消息（收到 %d 条）", mediaCount)
	}
	t.Logf("markdown=%q", mdBody)
}
