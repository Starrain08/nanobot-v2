package gameplay_test

// Ported plugins: score (签到) and wallet (钱包).
//
// Both are upstream sources with only the storage layer adapted: score used
// jinzhu/gorm + mattn/go-sqlite3 (cgo) and now uses FloatTech/sqlite, the same
// pure-Go driver the rest of the base uses.

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/FloatTech/AnimeAPI/wallet"
	zero "github.com/wdvxdr1123/ZeroBot"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"

	_ "github.com/FloatTech/NanoBot/v2/plugin"
	_ "github.com/FloatTech/NanoBot/v2/plugin/score"
	_ "github.com/FloatTech/NanoBot/v2/plugin/wallet"
)

type harness struct {
	bot *nb.Bot
	fp  *fakeplatform.Platform
	n   int
}

func newHarness(t *testing.T) *harness { return newHarnessOpts(t, 0) }

// newHarnessOpts 可以模拟"成员列表无权限"（真实机器人的默认情况）。
func newHarnessOpts(t *testing.T, memberListErr int) *harness {
	t.Helper()
	fp := fakeplatform.New()
	fp.MemberListErr = memberListErr
	t.Cleanup(fp.Close)
	bot, err := nb.New(nb.Config{
		AppID: "9501", Secret: "s3cret", BaseURL: fp.URL(),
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

// say feeds one command and returns the first reply within wait.
func (h *harness) say(t *testing.T, group, user, text string, wait time.Duration) string {
	t.Helper()
	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs(group, user, "member", text, fmt.Sprintf("MSG_G%d", h.n))); err != nil {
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
		if body.MsgType == 2 && body.Markdown.Content != "" {
			return body.Markdown.Content // markdown 消息的正文在 markdown.content 里
		}
		if body.Content == "" && len(body.Media) > 0 {
			return "[image]" // 签到卡片是纯媒体消息，content 为空
		}
		return body.Content
	case <-time.After(wait):
		t.Fatalf("no reply for %q", text)
		return ""
	}
}

// sayFull 以 GROUP_MESSAGE_CREATE（全量消息，无 at）投递一条发言。
func (h *harness) sayFull(t *testing.T, group, user, text string) string {
	t.Helper()
	h.n++
	if err := h.bot.Feed(fakeplatform.EventFull(group, user, text, fmt.Sprintf("MSG_F%d", h.n))); err != nil {
		t.Fatalf("feed full %q: %v", text, err)
	}
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string          `json:"content"`
			Media   json.RawMessage `json:"media"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if body.Content == "" && len(body.Media) > 0 {
			return "[image]"
		}
		return body.Content
	case <-time.After(30 * time.Second):
		t.Fatalf("no reply for full message %q", text)
		return ""
	}
}

func (h *harness) uid(openid string) int64 { return h.bot.IDs().IID("member", openid) }

// markRecvAll 让基座认为本群已开启「接收所有消息」。
//
// 用 GROUP_MSG_RECEIVE（开关事件）而不是全量消息事件：它不产生新的发言者，
// 所以能绕过 plugin/guard 的前置检查，同时不影响插件自己的成员池语义。
func (h *harness) markRecvAll(t *testing.T, group string) {
	t.Helper()
	h.n++
	raw := fmt.Sprintf(`{"id":"EVT_RA%d","op":0,"s":%d,"t":"GROUP_MSG_RECEIVE","d":{"group_openid":%q,"op_member_openid":"U_ADMIN","timestamp":1794896000}}`, h.n, h.n, group)
	if err := h.bot.Feed([]byte(raw)); err != nil {
		t.Fatalf("feed toggle: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
}

// TestWalletBalance: the ported wallet plugin answers with a balance.
func TestWalletBalance(t *testing.T) {
	h := newHarness(t)
	got := h.say(t, "G_W", "U_W1", "/查看钱包余额", 10*time.Second)
	if !strings.Contains(got, "钱包") {
		t.Fatalf("wallet reply = %q", got)
	}
	t.Logf("reply: %s", got)
}

// TestSignInOncePerDay: the ported score plugin records a sign-in, pays coins and
// refuses a second sign-in on the same day.
func TestSignInOncePerDay(t *testing.T) {
	h := newHarness(t)
	// 每次运行换一组 openid：score.db / wallet.db 会留在 e2e/gameplay/data 下，
	// 固定 uid 会让第二次运行直接命中"今天已签到"。
	suffix := fmt.Sprint(time.Now().UnixNano())
	openID := "U_S1_" + suffix
	group := "G_S_" + suffix
	uid := h.uid(openID)
	before := wallet.GetWalletOf(uid)

	// 首次签到会触发 zbputils/img/text 的字体下载（约 11MB），线上也就几秒，
	// 这里给足时间，之后的运行走缓存。
	first := h.say(t, group, openID, "/签到", 240*time.Second)
	if strings.Contains(first, "ERROR") {
		t.Fatalf("sign-in failed: %q", first)
	}
	// Either a rendered card or the "图片生成失败" fallback — both mean the
	// database and wallet side ran.
	if first == "" {
		t.Fatal("empty sign-in reply")
	}

	if got := wallet.GetWalletOf(uid); got <= before {
		t.Fatalf("wallet did not grow: %d -> %d", before, got)
	}

	second := h.say(t, group, openID, "/签到", 120*time.Second)
	if !strings.Contains(second, "今天你已经签到过了") {
		t.Fatalf("second sign-in reply = %q, want the duplicate guard", second)
	}
	t.Logf("first=%q second=%q wallet=%d", truncate(first), truncate(second), wallet.GetWalletOf(uid))
}

func truncate(s string) string {
	r := []rune(s)
	if len(r) > 60 {
		return string(r[:60]) + "..."
	}
	return s
}

// TestWalletRepliesAlwaysMention: 钱包的回复必须带 @，且 @ 的是**指令触发者**。
func TestWalletRepliesAlwaysMention(t *testing.T) {
	h := newHarness(t)

	// 1) @ 触发：@ 标签里应当是发指令的人
	at := h.sayDrain(t, "G_WM", "U_WM1", "/查看钱包余额", 15*time.Second)
	if !strings.Contains(at, `<qqbot-at-user id="U_WM1" />`) {
		t.Fatalf("@ 触发时应当 @ 指令触发者: %q", truncate(at))
	}

	// 2) 全量消息（没有 at）触发：依然 @ 发指令的人
	plain := h.sayDrainFull(t, "G_WM2", "U_WM2", "/查看钱包余额", 15*time.Second)
	if !strings.Contains(plain, `<qqbot-at-user id="U_WM2" />`) {
		t.Fatalf("非 @ 触发时也必须 @ 指令触发者: %q", truncate(plain))
	}
	if !strings.Contains(plain, "钱包") {
		t.Fatalf("钱包回复内容不完整: %q", truncate(plain))
	}

	// 3) 查询别人时，@ 的仍然是指令发起人，而不是被查的人
	other := h.sayDrainAt(t, "G_WM3", "U_ASKER", "U_TARGET", "/查看钱包余额", 15*time.Second)
	if !strings.Contains(other, `<qqbot-at-user id="U_ASKER" />`) {
		t.Fatalf("查询他人时应当 @ 发起人: %q", truncate(other))
	}
	if strings.Contains(other, `<qqbot-at-user id="U_TARGET" />`) {
		t.Fatalf("不应 @ 被查询的人: %q", truncate(other))
	}
}

// TestSignInBackgroundsDiffer: 每个用户当天的签到背景应当是不同的一张图。
func TestSignInBackgroundsDiffer(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	today := time.Now().Format("20060102")

	u1 := "U_BG1_" + suffix
	u2 := "U_BG2_" + suffix
	g1 := "G_BG1_" + suffix
	g2 := "G_BG2_" + suffix

	if got := h.say(t, g1, u1, "/签到", 240*time.Second); strings.Contains(got, "ERROR") {
		t.Fatalf("first sign-in: %q", got)
	}
	if got := h.say(t, g2, u2, "/签到", 240*time.Second); strings.Contains(got, "ERROR") {
		t.Fatalf("second sign-in: %q", got)
	}

	p1 := "data/score/cache/" + strconv.FormatInt(h.uid(u1), 10) + today + ".png"
	p2 := "data/score/cache/" + strconv.FormatInt(h.uid(u2), 10) + today + ".png"
	b1, err1 := os.ReadFile(p1)
	b2, err2 := os.ReadFile(p2)
	if err1 != nil || err2 != nil {
		t.Fatalf("背景文件缺失: %v / %v", err1, err2)
	}
	if len(b1) == 0 || len(b2) == 0 {
		t.Fatal("背景文件为空")
	}
	if string(b1) == string(b2) {
		t.Fatal("两个用户的签到背景完全相同，说明没有按人随机")
	}
	t.Logf("bg1=%d bytes bg2=%d bytes", len(b1), len(b2))
}

// TestWalletBalanceShowsNickName: 查询余额的回复要带上被查询者的昵称。
func TestWalletBalanceShowsNickName(t *testing.T) {
	h := newHarness(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	openID := "U_NICK_" + suffix
	group := "G_NICK_" + suffix

	// 先让基座记下这个人的昵称（发一句话即可）
	_ = h.sayDrain(t, group, openID, "/查看钱包余额", 15*time.Second)

	got := h.sayDrain(t, group, openID, "/查看钱包余额", 15*time.Second)
	if !strings.Contains(got, "钱包有") {
		t.Fatalf("余额回复异常: %q", truncate(got))
	}
	if !strings.Contains(got, "测试用户") {
		t.Fatalf("余额回复应当带昵称: %q", truncate(got))
	}
}
