package gameplay_test

// 新移植的两个插件：mcfish（钓鱼）与 xiaotu（抽取今日小土）。

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
	mcfish "github.com/FloatTech/NanoBot/v2/plugin/mcfish"
	_ "github.com/FloatTech/NanoBot/v2/plugin/xiaotu"
)

// sayDrain 发一条指令并收下它产生的全部消息（文本 + 图片会被拆成多条）。
func (h *harness) sayDrain(t *testing.T, group, user, text string, wait time.Duration) string {
	t.Helper()
	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs(group, user, "member", text, fmt.Sprintf("MSG_D%d", h.n))); err != nil {
		t.Fatalf("feed %q: %v", text, err)
	}
	return h.drainSent(wait)
}

// drainSent 收集一次回复产生的全部消息，直到静默 300ms。
func (h *harness) drainSent(wait time.Duration) string {
	var out strings.Builder
	got := false
	for {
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
			switch {
			case body.MsgType == 2 && body.Markdown.Content != "":
				out.WriteString("[markdown]")
				out.WriteString(body.Markdown.Content)
			case body.Content != "":
				out.WriteString(body.Content)
			case len(body.Media) > 0:
				out.WriteString("[image]")
			}
			got = true
		case <-time.After(func() time.Duration {
			if got {
				return 300 * time.Millisecond
			}
			return wait
		}()):
			return out.String()
		}
	}
}

// sayDrainFull 同 sayDrain，但以 GROUP_MESSAGE_CREATE（全量消息、无 at）投递。
func (h *harness) sayDrainFull(t *testing.T, group, user, text string, wait time.Duration) string {
	t.Helper()
	h.n++
	if err := h.bot.Feed(fakeplatform.EventFull(group, user, text, fmt.Sprintf("MSG_FD%d", h.n))); err != nil {
		t.Fatalf("feed %q: %v", text, err)
	}
	return h.drainSent(wait)
}

// sayDrainAt 发一条"@ 了别人"的指令（内容里带 <@目标 openid>），验证
// 回复 @ 的是发指令的人而不是被 @ 的人。
func (h *harness) sayDrainAt(t *testing.T, group, user, mention, text string, wait time.Duration) string {
	t.Helper()
	h.n++
	content := text + "<@" + mention + ">"
	if err := h.bot.Feed(fakeplatform.EventAs(group, user, "member", content, fmt.Sprintf("MSG_MA%d", h.n))); err != nil {
		t.Fatalf("feed %q: %v", content, err)
	}
	return h.drainSent(wait)
}

// TestMcFishLimitRaised: 上限从上游的 50 提到 1000。
func TestMcFishLimitRaised(t *testing.T) {
	if mcfish.FishLimit != 1000 {
		t.Fatalf("FishLimit = %d, want 1000", mcfish.FishLimit)
	}
}

// TestMcFishFirstUse: 钓鱼数据按上游逻辑联网获取；失败也只提示、不 panic。
func TestMcFishFirstUse(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_FISH_" + suffix
	u1 := "U_FISH_" + suffix

	got := h.say(t, group, u1, "进行钓鱼", 30*time.Second)
	if got == "" {
		t.Fatal("进行钓鱼 没有回复")
	}
	if strings.Contains(got, "panic") {
		t.Fatalf("钓鱼数据初始化 panic: %q", got)
	}
	// 首次使用会询问是否花 100 买鱼竿（或提示装备/金币不足），都说明插件跑起来了
	t.Logf("reply: %s", truncate(got))
}

// TestXiaotuDraw: 抽取今日小土返回文字 + 图片，同一天再抽会提示已抽过。
func TestXiaotuDraw(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_XT_" + suffix
	u1 := "U_XT_" + suffix

	first := h.sayDrain(t, group, u1, "抽小土", 30*time.Second)
	if first == "" {
		t.Fatal("抽小土 没有回复")
	}
	if strings.Contains(first, "ERROR") {
		t.Fatalf("抽小土 报错: %q", first)
	}
	if !strings.Contains(first, "今日小土") {
		t.Fatalf("抽小土 回复缺少标题: %q", truncate(first))
	}
	// 文本应当以 markdown 发出（msg_type=2），并且图片内嵌在 markdown 正文里
	if !strings.Contains(first, "[markdown]") || !strings.Contains(first, "## 今日小土") {
		t.Fatalf("抽小土 未使用 markdown 回复: %q", truncate(first))
	}
	if !strings.Contains(first, "![小土") || !strings.Contains(first, "qqbot-media://") {
		t.Fatalf("图片没有内嵌进 markdown: %q", truncate(first))
	}
	// 尺寸提示必须按原图比例，不能再是写死的 800×600
	if strings.Contains(first, "#800px #600px") {
		t.Fatalf("尺寸仍是硬编码 800x600: %q", truncate(first))
	}
	if strings.Contains(first, "[image]") {
		t.Fatalf("图文应当同一条 markdown 消息，不应再单独发图: %q", truncate(first))
	}

	second := h.sayDrain(t, group, u1, "抽小土", 30*time.Second)
	if !strings.Contains(second, "已经抽过") {
		t.Fatalf("第二次抽小土应当提示已抽过: %q", truncate(second))
	}
	t.Logf("first=%q second=%q", truncate(first), truncate(second))
}

// TestXiaotuAssetsSynced: 内置素材会补齐到 data/xiaotu/，用户可以自行增删。
func TestXiaotuAssetsSynced(t *testing.T) {
	h := newHarness(t)
	_ = h
	if _, err := os.Stat("data/xiaotu/namedata.json"); err != nil {
		t.Fatalf("namedata.json 未同步到数据目录: %v", err)
	}
	entries, err := os.ReadDir("data/xiaotu")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 10 {
		t.Fatalf("data/xiaotu 素材过少: %d", len(entries))
	}
}

// TestMcFishLazyListRules: 数据是首次命令才加载的；出售/购买/装备命令规则不能
// 在 init 阶段把空列表拼成正则（否则这些指令永远匹配不到）。
func TestMcFishLazyListRules(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "G_FISH_CMD_" + suffix
	u1 := "U_FISH_CMD_" + suffix

	got := h.say(t, group, u1, "购买木竿", 15*time.Second)
	if got == "" {
		t.Fatal("购买木竿 没有回复（动态名称规则可能失效）")
	}
}
