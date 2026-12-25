package casino_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/FloatTech/AnimeAPI/wallet"
)

// 线上截图问题：打劫成功/保险赔付消息用了 message.At（文本消息），
// 基座转成旧式 <@openid>，官方群消息原样显示成 "<@D3A5...>"。
// 现在必须走 markdown 的 <qqbot-at-user id="..." /> 才能真 @ 到人。
func TestRobberySuccessUsesMarkdownMentions(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_RBS")
	for i := 0; i < 30; i++ {
		robberOID := fmt.Sprintf("U_RBS_R%d", i)
		victimOID := fmt.Sprintf("U_RBS_V%d", i)
		victim := h.uid(victimOID)
		if err := wallet.InsertWalletOf(victim, 5000); err != nil {
			t.Skipf("钱包不可用: %v", err)
		}
		got := h.say(t, "G_RBS", robberOID, "打劫 "+itoa(victim), 10*time.Second)
		if got == "" {
			t.Fatal("打劫没有回复")
		}
		if !strings.Contains(got, "打劫成功") {
			continue
		}
		wantRobberAt := `<qqbot-at-user id="` + h.u(robberOID) + `" />`
		if !strings.HasPrefix(got, wantRobberAt) {
			t.Fatalf("打劫成功消息没有用 markdown @ 劫匪: %q", got)
		}
		if strings.Contains(got, "<@") {
			t.Fatalf("打劫成功消息仍含旧式 <@openid>: %q", got)
		}
		// 第二条：保险公司赔付通知，@ 受害者。
		var second struct {
			Content  string `json:"content"`
			Markdown struct {
				Content string `json:"content"`
			} `json:"markdown"`
		}
		select {
		case r := <-h.fp.Sent:
			if err := json.Unmarshal(r.Body, &second); err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("没有收到保险公司赔付消息")
		}
		victimMsg := second.Markdown.Content
		wantVictimAt := `<qqbot-at-user id="` + h.u(victimOID) + `" />`
		if !strings.HasPrefix(victimMsg, wantVictimAt) {
			t.Fatalf("保险赔付消息没有用 markdown @ 受害者: markdown=%q content=%q", victimMsg, second.Content)
		}
		if !strings.Contains(victimMsg, "保险公司对您进行了赔付") {
			t.Fatalf("保险赔付消息内容缺失: %q", victimMsg)
		}
		if strings.Contains(victimMsg, "<@") {
			t.Fatalf("保险赔付消息仍含旧式 <@openid>: %q", victimMsg)
		}
		return
	}
	t.Fatal("30 次尝试都没有命中 40% 成功分支")
}

// 按钮「指令按钮」实际填入的是 "@机器人 打劫 123456"；官方群 @ 事件消息段为
// [at(机器人)][text(打劫 123456)]，旧 ^打劫 正则锚定 CQ 字符串首会整条无响应。
func TestRobberyWorksWithLeadingBotMention(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_RBM2")
	got := h.say(t, "G_RBM2", "U_RBM2_USER", "<@F62EC090E0B6C3DCAD9A4D2A4B9BE355> 打劫 123456", 10*time.Second)
	if got == "" {
		t.Fatal("@机器人 打劫 123456 没有回复（旧正则被前置 at 段挡住）")
	}
	if !strings.Contains(got, "太穷") {
		t.Fatalf("意外的回复: %q", got)
	}
}
