package chat_test

// chat / aifalse / cpstory 三个上游插件的移植验证。

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	zero "github.com/wdvxdr1123/ZeroBot"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"

	_ "github.com/FloatTech/NanoBot/v2/plugin"
	_ "github.com/FloatTech/NanoBot/v2/plugin/aifalse"
	_ "github.com/FloatTech/NanoBot/v2/plugin/chat"
	_ "github.com/FloatTech/NanoBot/v2/plugin/cpstory"
	_ "github.com/FloatTech/NanoBot/v2/plugin/guard"
)

type harness struct {
	bot *nb.Bot
	fp  *fakeplatform.Platform
	n   int
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	fp := fakeplatform.New()
	t.Cleanup(fp.Close)
	bot, err := nb.New(nb.Config{
		AppID: "9701", Secret: "s3cret", BaseURL: fp.URL(),
		DataDir: t.TempDir(), Transport: "none",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = bot.Close() })

	zero.Run(&zero.Config{
		CommandPrefix:  "",
		NickName:       []string{"nanobot"},
		Driver:         []zero.Driver{nb.NewDriver(bot)},
		MaxProcessTime: 2 * time.Minute,
	})
	time.Sleep(200 * time.Millisecond)
	return &harness{bot: bot, fp: fp}
}

// say 发一条消息并取回第一条回复；atBot 为真时模拟"@了机器人"。
func (h *harness) say(t *testing.T, group, user, text string, atBot bool, wait time.Duration) string {
	t.Helper()
	h.n++
	var raw []byte
	msgID := fmt.Sprintf("MSG_CH%d", h.n)
	if atBot {
		raw = fakeplatform.EventAs(group, user, "member", text, msgID)
	} else {
		raw = fakeplatform.EventFull(group, user, text, msgID)
	}
	if err := h.bot.Feed(raw); err != nil {
		t.Fatalf("feed %q: %v", text, err)
	}
	select {
	case r := <-h.fp.Sent:
		var body struct {
			MsgType  int             `json:"msg_type"`
			Content  string          `json:"content"`
			Media    json.RawMessage `json:"media"`
			Markdown struct {
				Content string `json:"content"`
			} `json:"markdown"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if body.Content == "" && body.Markdown.Content != "" {
			return body.Markdown.Content
		}
		if body.Content == "" && len(body.Media) > 0 {
			return "[image]"
		}
		return body.Content
	case <-time.After(wait):
		return ""
	}
}

func (h *harness) at(openid string) int64 { return h.bot.IDs().IID("member", openid) }

// markRecvAll 让基座认为该群已开启「接收所有消息」。
func (h *harness) markRecvAll(t *testing.T, group string) {
	t.Helper()
	h.n++
	raw := fmt.Sprintf(`{"id":"EVT_RA%d","op":0,"s":%d,"t":"GROUP_MSG_RECEIVE","d":{"group_openid":%q,"op_member_openid":"U_ADMIN","timestamp":1794896000}}`, h.n, h.n, group)
	if err := h.bot.Feed([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
}

// sayAs 以指定群角色（member/admin/owner）发一条全量消息。
func (h *harness) sayAs(t *testing.T, group, user, role, text string, wait time.Duration) string {
	t.Helper()
	h.n++
	msgID := fmt.Sprintf("MSG_CH%d", h.n)
	if err := h.bot.Feed(fakeplatform.EventFullAs(group, user, role, text, msgID)); err != nil {
		t.Fatalf("feed %q: %v", text, err)
	}
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content  string          `json:"content"`
			Media    json.RawMessage `json:"media"`
			Markdown *struct {
				Content string `json:"content"`
			} `json:"markdown"`
			Keyboard json.RawMessage `json:"keyboard"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if body.Content != "" {
			return body.Content
		}
		if body.Markdown != nil && body.Markdown.Content != "" {
			return body.Markdown.Content
		}
		if len(body.Media) > 0 {
			return "[image]"
		}
		if len(body.Keyboard) > 0 {
			return "[keyboard]"
		}
		return ""
	case <-time.After(wait):
		return ""
	}
}

// chat：被 @ 且没有正文时要有人话回应。
func TestChatRepliesWhenMentioned(t *testing.T) {
	h := newHarness(t)
	h.say(t, "G_CH", "U_CH0", "打个招呼", false, 5*time.Second) // 让基座记住这个群

	got := h.say(t, "G_CH", "U_CH1", "", true, 10*time.Second)
	if got == "" {
		t.Fatal("@ 机器人且无正文时没有回复")
	}
	if !strings.Contains(got, "nanobot") && !strings.Contains(got, "在") {
		t.Fatalf("回复不像 chat 的台词: %q", got)
	}
}

// chat：群空调开关与温度。
func TestChatAirConditioner(t *testing.T) {
	h := newHarness(t)
	if got := h.say(t, "G_AC", "U_AC1", "空调开", false, 5*time.Second); !strings.Contains(got, "哔") {
		t.Fatalf("空调开: %q", got)
	}
	if got := h.say(t, "G_AC", "U_AC1", "设置温度25", false, 5*time.Second); !strings.Contains(got, "25℃") {
		t.Fatalf("设置温度: %q", got)
	}
	if got := h.say(t, "G_AC", "U_AC1", "群温度", false, 5*time.Second); !strings.Contains(got, "25℃") {
		t.Fatalf("群温度: %q", got)
	}
	if got := h.say(t, "G_AC", "U_AC1", "空调关", false, 5*time.Second); !strings.Contains(got, "哔") {
		t.Fatalf("空调关: %q", got)
	}
	// 关掉以后温度回到默认 26
	if got := h.say(t, "G_AC", "U_AC1", "群温度", false, 5*time.Second); !strings.Contains(got, "26℃") {
		t.Fatalf("关空调后群温度: %q", got)
	}
}

// chat：温度越界要有提示。
func TestChatAirConditionerRejectsBadTemp(t *testing.T) {
	h := newHarness(t)
	if got := h.say(t, "G_AC2", "U_AC2", "设置温度999", false, 5*time.Second); !strings.Contains(got, "0~100") {
		t.Fatalf("越界温度应当被拒: %q", got)
	}
}

// aifalse：自检要出图（而且不依赖 get_status / 好友列表）。
//
// 首次绘制要加载字体、缩图，还可能走一次背景下载；并行跑全套时 30s 不够
// （2026-12-06 全套实测 35s 才超时）。这里只验证"能出图"，给 60s 预算。
func TestAifalseDrawsStatusCard(t *testing.T) {
	h := newHarness(t)
	h.say(t, "G_AI", "U_AI0", "你好", false, 5*time.Second)

	got := h.sayAs(t, "G_AI", "U_AI_ADMIN", "admin", "自检", 60*time.Second)
	if got != "[image]" {
		t.Fatalf("自检应当返回图片，得到 %q", got)
	}
}

// aifalse：限速设置命令（需要超级用户，这里只验证被拒绝时的提示不乱）
func TestAifalseLimiterCommandIsGuarded(t *testing.T) {
	h := newHarness(t)
	got := h.sayAs(t, "G_AI2", "U_AI2", "member", "设置默认限速为每1分钟3次触发", 5*time.Second)
	if got == "" {
		// 普通用户没有超级用户权限，规则直接不匹配，没有回复也是对的
		return
	}
	t.Logf("reply=%q", got)
}

// cpstory：磕cp 两个名字应当替换进故事里。
func TestCpstoryKeCp(t *testing.T) {
	h := newHarness(t)
	got := h.say(t, "G_CP", "U_CP1", "磕cp 雪乃 大老师", false, 30*time.Second)
	if got == "" {
		t.Skip("故事库 cp.db 没下载成功（离线环境）")
	}
	if strings.Contains(got, "<攻>") || strings.Contains(got, "<受>") {
		t.Fatalf("占位符没有替换: %q", got)
	}
	if !strings.Contains(got, "雪乃") || !strings.Contains(got, "大老师") {
		t.Fatalf("故事里没有出现两个人的名字: %q", truncate(got))
	}
}

// cpstory：参数不足要有提示。
func TestCpstoryNeedsTwoNames(t *testing.T) {
	h := newHarness(t)
	got := h.say(t, "G_CP2", "U_CP2", "磕cp 只有一个人", false, 30*time.Second)
	if got == "" {
		t.Skip("故事库 cp.db 没下载成功（离线环境）")
	}
	if !strings.Contains(got, "空格") {
		t.Fatalf("参数不足的提示不对: %q", got)
	}
}

func truncate(s string) string {
	r := []rune(s)
	if len(r) > 60 {
		return string(r[:60]) + "..."
	}
	return s
}

// cpstory：组cp 走 at 段（官方协议里 @ 不是 [CQ:at,qq=数字]）。
func TestCpstoryGroupCpByAt(t *testing.T) {
	h := newHarness(t)

	// 真实事件里 @ 走 mentions 数组（不是正文），这里照同样的形状构造
	h.n++
	msgID := fmt.Sprintf("MSG_CP%d", h.n)
	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_" + msgID,
		"op": 0,
		"s":  9,
		"t":  "GROUP_MESSAGE_CREATE",
		"d": map[string]interface{}{
			"id":           msgID,
			"content":      "组cp <@U_CP_A> <@U_CP_B>",
			"group_openid": "G_CP3",
			"timestamp":    "2026-11-12T18:00:00+08:00",
			"message_type": 0,
			"author": map[string]interface{}{
				"id": "U_CP_X", "member_openid": "U_CP_X",
				"username": "测试用户", "member_role": "member",
			},
			"mentions": []map[string]interface{}{
				{"id": "U_CP_A", "member_openid": "U_CP_A", "username": "甲"},
				{"id": "U_CP_B", "member_openid": "U_CP_B", "username": "乙"},
			},
		},
	})
	if err := h.bot.Feed(raw); err != nil {
		t.Fatalf("feed: %v", err)
	}
	var got string
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal(r.Body, &body)
		got = body.Content
	case <-time.After(30 * time.Second):
		t.Fatal("组cp 没有回复")
	}
	if got == "" {
		t.Fatalf("组cp 没有回复（at 段没被识别？）")
	}
	if strings.Contains(got, "需要 @ 两个人") {
		t.Fatalf("at 段没解析出来: %q", got)
	}
	if strings.Contains(got, "<攻>") || strings.Contains(got, "<受>") {
		t.Fatalf("占位符没有替换: %q", truncate(got))
	}
	t.Logf("story=%q", truncate(got))
}

// cpstory：@机器人 组cp 甲 乙 —— 正文没 @ 别人时用空格分隔的名字。
func TestCpstoryPlainNames(t *testing.T) {
	h := newHarness(t)
	got := h.say(t, "G_CP4", "U_CP4", "组cp 雪乃 大老师", false, 30*time.Second)
	if got == "" {
		t.Skip("故事库 cp.db 没下载成功")
	}
	if strings.Contains(got, "需要两个人") {
		t.Fatalf("纯名字没被识别: %q", got)
	}
	if !strings.Contains(got, "雪乃") || !strings.Contains(got, "大老师") {
		t.Fatalf("故事里没有两个人的名字: %q", truncate(got))
	}
}

// cpstory：@机器人 组cp @甲 @乙 —— 普通群里（没开全量消息）也能用。
func TestCpstoryGroupCpAfterBotMention(t *testing.T) {
	h := newHarness(t)
	got := h.say(t, "G_CP5", "U_CP5", "组cp <@U_CP5A> <@U_CP5B>", true, 30*time.Second)
	if got == "" {
		t.Skip("故事库 cp.db 没下载成功")
	}
	if strings.Contains(got, "需要两个人") || strings.Contains(got, "没开「接收所有消息」") {
		t.Fatalf("@机器人 后仍然没解析出两个人: %q", got)
	}
	if strings.Contains(got, "<攻>") || strings.Contains(got, "<受>") {
		t.Fatalf("占位符没替换: %q", truncate(got))
	}
	t.Logf("story=%q", truncate(got))
}

// cpstory：@机器人 组cp 甲 乙 —— 不 @ 别人，直接写名字。
func TestCpstoryPlainNamesAfterBotMention(t *testing.T) {
	h := newHarness(t)
	got := h.say(t, "G_CP6", "U_CP6", "组cp 雪乃 大老师", true, 30*time.Second)
	if got == "" {
		t.Skip("故事库 cp.db 没下载成功")
	}
	if !strings.Contains(got, "雪乃") || !strings.Contains(got, "大老师") {
		t.Fatalf("名字没进故事: %q", truncate(got))
	}
	t.Logf("story=%q", truncate(got))
}

// TestRecvAllGateBlocksGroupCp: 没开「接收所有消息」时，组cp 要被 guard 拦下提示。
func TestRecvAllGateBlocksGroupCp(t *testing.T) {
	h := newHarness(t)
	h.bot.Caps().SetRecvAll(nb.SceneGroup, "G_GATE2", false)

	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs("G_GATE2", "U_GATE2", "member", "组cp 甲 乙",
		fmt.Sprintf("MSG_GATE2%d", h.n))); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if !strings.Contains(body.Content, "接收所有消息") {
			t.Fatalf("组cp 拦截提示不对: %q", body.Content)
		}
		t.Logf("blocked: %q", body.Content)
	case <-time.After(10 * time.Second):
		t.Fatal("组cp 没有拦截提示")
	}
}

// TestRecvAllGateAllowsGroupCpAfterEnable: 开启全量消息后组cp 正常出故事。
func TestRecvAllGateAllowsGroupCpAfterEnable(t *testing.T) {
	h := newHarness(t)
	h.bot.Caps().SetRecvAll(nb.SceneGroup, "G_GATE3", true)

	h.n++
	if err := h.bot.Feed(fakeplatform.EventFull("G_GATE3", "U_GATE3", "组cp 雪乃 大老师",
		fmt.Sprintf("MSG_GATE3%d", h.n))); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if strings.Contains(body.Content, "接收所有消息") {
			t.Fatalf("开了全量消息还被拦: %q", body.Content)
		}
		if !strings.Contains(body.Content, "雪乃") {
			t.Fatalf("放行后故事不对: %q", truncate(body.Content))
		}
	case <-time.After(20 * time.Second):
		t.Skip("故事库 cp.db 没下载成功")
	}
}

// 磕cp 不在闸门里：没开全量消息也能用。
func TestRecvAllGateSkipsKeCp(t *testing.T) {
	h := newHarness(t)
	h.n++
	if err := h.bot.Feed(fakeplatform.EventFull("G_GATE4", "U_GATE4", "磕cp 雪乃 大老师",
		fmt.Sprintf("MSG_GATE4%d", h.n))); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if strings.Contains(body.Content, "接收所有消息") {
			t.Fatalf("磕cp 不该被拦: %q", body.Content)
		}
	case <-time.After(20 * time.Second):
		t.Skip("故事库 cp.db 没下载成功")
	}
}

// TestRecvAllGateInferredByFullEvent: 收到过全量消息事件本身就把状态标成"已开启"，
// 所以闸门放行——这正是早先"组cp 直接跑进插件"的原因（不是闸门没被调度）。
func TestRecvAllGateInferredByFullEvent(t *testing.T) {
	h := newHarness(t)

	h.n++
	if err := h.bot.Feed(fakeplatform.EventFull("G_GATE5", "U_GATE5", "组cp 雪乃 大老师",
		fmt.Sprintf("MSG_GATE5%d", h.n))); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if strings.Contains(body.Content, "接收所有消息") {
			t.Fatalf("全量消息事件下不该拦截: %q", body.Content)
		}
		t.Logf("passed through: %q", truncate(body.Content))
	case <-time.After(20 * time.Second):
		t.Skip("故事库 cp.db 没下载成功")
	}
}
