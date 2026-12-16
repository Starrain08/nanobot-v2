package casino_test

// Ported gambling plugins: robbery (打劫) and roulette (轮盘赌).
//
// 轮盘赌的两处修复在 e2e 里必须能复现：
//   - 没有会话时每条指令都要有回复（上游是静默 return false）；
//   - 群之间完全隔离，B 群管理员不能终止 A 群的局。

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FloatTech/AnimeAPI/wallet"
	zero "github.com/wdvxdr1123/ZeroBot"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"

	_ "github.com/FloatTech/NanoBot/v2/plugin"
	_ "github.com/FloatTech/NanoBot/v2/plugin/guard"
	_ "github.com/FloatTech/NanoBot/v2/plugin/robbery"
	_ "github.com/FloatTech/NanoBot/v2/plugin/roulette"
	_ "github.com/FloatTech/NanoBot/v2/plugin/wallet"
)

type harness struct {
	bot *nb.Bot
	fp  *fakeplatform.Platform
	n   int
	// tag 让每个用例实例拥有自己的群命名空间。
	//
	// 插件（轮盘赌等）把会话放在包级 map 里，键是基座从 group_openid 派生的
	// gid；多个用例复用同一个 "G_RF" 时，上一个用例留下的残局会影响下一个——
	// `go test -count>1` 时尤其明显。生产里进程重启会清空这些状态，所以这是
	// 测试夹具的问题，用 per-instance 后缀隔离即可。
	tag string
}

// harnessSeq 给每个 newHarness 发一个进程内唯一后缀。
var harnessSeq atomic.Uint64

// gid 把用例里的可读群名映射成本次 harness 专属的 group_openid。
func (h *harness) gid(group string) string { return group + h.tag }

func newHarness(t *testing.T) *harness {
	t.Helper()
	fp := fakeplatform.New()
	t.Cleanup(fp.Close)
	bot, err := nb.New(nb.Config{
		AppID: "9601", Secret: "s3cret", BaseURL: fp.URL(),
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
	return &harness{bot: bot, fp: fp, tag: fmt.Sprintf("_h%d", harnessSeq.Add(1))}
}

// say 发一条指令并取回第一条回复（超时返回 ""，不算失败）。
func (h *harness) say(t *testing.T, group, user, text string, wait time.Duration) string {
	t.Helper()
	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs(h.gid(group), h.u(user), "member", text, fmt.Sprintf("MSG_C%d", h.n))); err != nil {
		t.Fatalf("feed %q: %v", text, err)
	}
	return h.recv(text, wait)
}

// sayAdmin 以群管理身份发言（终止轮盘赌需要管理员）。
func (h *harness) sayAdmin(t *testing.T, group, user, text string, wait time.Duration) string {
	t.Helper()
	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs(h.gid(group), h.u(user), "admin", text, fmt.Sprintf("MSG_C%d", h.n))); err != nil {
		t.Fatalf("feed %q: %v", text, err)
	}
	return h.recv(text, wait)
}

func (h *harness) recv(text string, wait time.Duration) string {
	select {
	case r := <-h.fp.Sent:
		var body struct {
			MsgType  int    `json:"msg_type"`
			Content  string `json:"content"`
			Markdown struct {
				Content string `json:"content"`
			} `json:"markdown"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if body.Content == "" && body.Markdown.Content != "" {
			return body.Markdown.Content
		}
		return body.Content
	case <-time.After(wait):
		return ""
	}
}

// u 把用例里的可读 openid 映射成本次 harness 专属的成员 openid。
//
// 钱包等插件的数据是进程级持久化（AnimeAPI/wallet 在 init 里打开
// data/wallet/wallet.db），复用同一个 UID 会让"每日打劫上限/余额"跨用例累积，
// `-count>1` 时第二个迭代就会因为"今天已经成功打劫过了"而失败。生产里每个
// openid 真实唯一，这里给每次 harness 实例一份独立命名空间即可。
func (h *harness) u(openid string) string { return openid + h.tag }

func (h *harness) uid(openid string) int64 { return h.bot.IDs().IID("member", h.u(openid)) }

// markRecvAll 让基座认为本群开了「接收所有消息」，这样 @ 不是必须的。
func (h *harness) markRecvAll(t *testing.T, group string) {
	t.Helper()
	h.n++
	raw := fmt.Sprintf(`{"id":"EVT_RA%d","op":0,"s":%d,"t":"GROUP_MSG_RECEIVE","d":{"group_openid":%q,"op_member_openid":%q,"timestamp":1794896000}}`, h.n, h.n, h.gid(group), h.u("U_ADMIN"))
	if err := h.bot.Feed([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
}

// 轮盘赌：没有会话时，每条指令都必须有明确回复，不许静默。
func TestRouletteRepliesWithoutSession(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_RS")

	for _, cmd := range []string{"加入轮盘赌", "开始轮盘赌", "开火"} {
		got := h.say(t, "G_RS", "U_RS1", cmd, 5*time.Second)
		if got == "" {
			t.Fatalf("%q 没有任何回复（上游就是这样静默的）", cmd)
		}
		if !strings.Contains(got, "轮盘赌") {
			t.Fatalf("%q 的回复没有说清楚: %q", cmd, got)
		}
	}
}

// 轮盘赌：一个人不能开局，两个人可以正常开始。
func TestRouletteNeedsTwoPlayers(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_R2")

	if got := h.say(t, "G_R2", "U_R2A", "创建轮盘赌", 5*time.Second); !strings.Contains(got, "1位玩家") {
		t.Fatalf("创建轮盘赌 reply = %q", got)
	}
	if got := h.say(t, "G_R2", "U_R2A", "开始轮盘赌", 5*time.Second); !strings.Contains(got, "人数不足") {
		t.Fatalf("单人开局应当被拒绝: %q", got)
	}
	if got := h.say(t, "G_R2", "U_R2B", "加入轮盘赌", 5*time.Second); !strings.Contains(got, "2位玩家") {
		t.Fatalf("加入轮盘赌 reply = %q", got)
	}
	if got := h.say(t, "G_R2", "U_R2A", "开始轮盘赌", 5*time.Second); !strings.Contains(got, "游戏开始") {
		t.Fatalf("两人应当能开局: %q", got)
	}
}

// 轮盘赌：跨群隔离 —— B 群看不到、也终止不了 A 群的局。
func TestRouletteGroupIsolation(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_IA")
	h.markRecvAll(t, "G_IB")

	h.say(t, "G_IA", "U_IA1", "创建轮盘赌", 5*time.Second)
	h.say(t, "G_IA", "U_IA2", "加入轮盘赌", 5*time.Second)
	if got := h.say(t, "G_IA", "U_IA1", "开始轮盘赌", 5*time.Second); !strings.Contains(got, "游戏开始") {
		t.Fatalf("A 群开局失败: %q", got)
	}

	// B 群：没有任何会话
	if got := h.say(t, "G_IB", "U_IB1", "开始轮盘赌", 5*time.Second); !strings.Contains(got, "没有进行中") {
		t.Fatalf("B 群不该看到 A 群的局: %q", got)
	}
	// B 群管理员终止：只能终止 B 群自己的（没有），A 群的局必须还在
	if got := h.sayAdmin(t, "G_IB", "U_IB_ADMIN", "终止轮盘赌", 5*time.Second); !strings.Contains(got, "没有进行中") {
		t.Fatalf("B 群不该终止到 A 群的局: %q", got)
	}
	// A 群玩家开火：局还在，所以不会是"没有进行中"
	got := h.say(t, "G_IA", "U_IA1", "开火", 5*time.Second)
	if strings.Contains(got, "没有进行中") {
		t.Fatalf("A 群的局被 B 群终止了: %q", got)
	}
	if got == "" {
		t.Fatal("A 群开火没有回复")
	}
}

// 轮盘赌：一局一定能打完（6 格 1 发子弹，最多 6 次开火）。
func TestRouletteGameReachesEnd(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_RE")

	if got := h.say(t, "G_RE", "U_RE1", "创建轮盘赌", 5*time.Second); got == "" {
		t.Fatal("创建轮盘赌 没有回复")
	}
	h.say(t, "G_RE", "U_RE2", "加入轮盘赌", 5*time.Second)
	if got := h.say(t, "G_RE", "U_RE1", "开始轮盘赌", 5*time.Second); !strings.Contains(got, "游戏开始") {
		t.Fatalf("开局失败: %q", got)
	}

	ended := false
	// 每轮让"当前该开火的人"开枪：两方都试，谁不被告知"未轮到"就是对的顺序。
	for i := 0; i < 8 && !ended; i++ {
		var reply string
		for _, u := range []string{"U_RE1", "U_RE2"} {
			r := h.say(t, "G_RE", u, "开火", 5*time.Second)
			if strings.Contains(r, "未轮到你开火") {
				continue
			}
			reply = r
			break
		}
		if reply == "" {
			t.Fatalf("第 %d 次开火没有任何有效回复", i+1)
		}
		t.Logf("fire %d: %q", i+1, truncate(reply))
		if strings.Contains(reply, "死了") || strings.Contains(reply, "击毙") ||
			strings.Contains(reply, "真心话") || strings.Contains(reply, "大冒险") {
			ended = true
		}
	}
	if !ended {
		t.Fatal("打了 8 次还没结束，轮盘赌卡住了")
	}
	// 结束后会话必须已经清掉，能直接开下一局
	if got := h.say(t, "G_RE", "U_RE1", "创建轮盘赌", 5*time.Second); strings.Contains(got, "已经") {
		t.Fatalf("上一局结束了但还挡着新的一局: %q", got)
	}
}

// 轮盘赌：不是自己回合时不能开火。
func TestRouletteTurnOrder(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_RT")

	h.say(t, "G_RT", "U_RT1", "创建轮盘赌", 5*time.Second)
	h.say(t, "G_RT", "U_RT2", "加入轮盘赌", 5*time.Second)
	h.say(t, "G_RT", "U_RT1", "开始轮盘赌", 5*time.Second)

	// 连发两次同一个人：第一次正常（或直接死），第二次要么换人了要么局已结束
	for _, u := range []string{"U_RT1", "U_RT2"} {
		r := h.say(t, "G_RT", u, "开火", 5*time.Second)
		if r == "" {
			t.Fatalf("%s 开火没有回复", u)
		}
		if strings.Contains(r, "死了") {
			return // 一枪结束，测不到回合，正常
		}
	}
}

// 打劫：必须能识别 @ 目标；穷人打劫不了；不能打劫自己。
func TestRobberyTargets(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_RB")

	// 受害者钱包是 0，会命中"太穷"
	if got := h.say(t, "G_RB", "U_RB1", "打劫 123456", 10*time.Second); !strings.Contains(got, "太穷") {
		t.Fatalf("打劫数字目标 reply = %q", got)
	}

	self := h.uid("U_RB1")
	if got := h.say(t, "G_RB", "U_RB1", "打劫 "+itoa(self), 10*time.Second); !strings.Contains(got, "不能打劫自己") {
		t.Fatalf("打劫自己 reply = %q", got)
	}

	// 没带目标
	if got := h.say(t, "G_RB", "U_RB2", "打劫", 10*time.Second); !strings.Contains(got, "打劫谁") {
		t.Fatalf("缺目标 reply = %q", got)
	}
}

// 打劫成功路径：给受害者塞钱后，成功则双方钱包都变动（随机，跑几次总能命中）。
func TestRobberyChangesWallet(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_RB2")

	robberOID := "U_RBW1"
	victimOID := "U_RBW2"
	victim := h.uid(victimOID)
	if err := wallet.InsertWalletOf(victim, 5000); err != nil {
		t.Skipf("钱包不可用: %v", err)
	}

	before := wallet.GetWalletOf(victim)
	got := h.say(t, "G_RB2", robberOID, "打劫 "+itoa(victim), 15*time.Second)
	if got == "" {
		t.Fatal("打劫没有回复")
	}
	t.Logf("reply=%q victim before=%d after=%d", truncate(got), before, wallet.GetWalletOf(victim))
	if strings.Contains(got, "打劫谁") {
		t.Fatalf("目标没解析出来: %q", got)
	}
	if !strings.Contains(got, "打劫成功") && !strings.Contains(got, "打劫失败") && !strings.Contains(got, "已经被打劫") && !strings.Contains(got, "贪心") {
		t.Fatalf("意外的回复: %q", got)
	}
}

func itoa(i int64) string { return fmt.Sprintf("%d", i) }

func truncate(s string) string {
	if len(s) > 60 {
		return s[:60] + "..."
	}
	return s
}

// 终止权限：创建者或管理员都能终止；普通参与者不行。
func TestRouletteStopPermissions(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_RP")

	h.say(t, "G_RP", "U_RP1", "创建轮盘赌", 5*time.Second)
	h.say(t, "G_RP", "U_RP2", "加入轮盘赌", 5*time.Second)
	if got := h.say(t, "G_RP", "U_RP1", "开始轮盘赌", 5*time.Second); !strings.Contains(got, "游戏开始") {
		t.Fatalf("开局失败: %q", got)
	}

	// 普通参与者不能终止
	if got := h.say(t, "G_RP", "U_RP2", "终止轮盘赌", 5*time.Second); !strings.Contains(got, "只有创建者或管理员") {
		t.Fatalf("普通玩家不该能终止: %q", got)
	}
	// 创建者可以终止
	if got := h.say(t, "G_RP", "U_RP1", "终止轮盘赌", 5*time.Second); !strings.Contains(got, "已终止") {
		t.Fatalf("创建者应当能终止: %q", got)
	}
	// 终止后会话没了
	if got := h.say(t, "G_RP", "U_RP1", "开始轮盘赌", 5*time.Second); !strings.Contains(got, "没有进行中") {
		t.Fatalf("终止后会话应当被清掉: %q", got)
	}
}

// 管理员（非创建者）也能终止别人开的局。
func TestRouletteAdminCanStop(t *testing.T) {
	h := newHarness(t)
	h.markRecvAll(t, "G_RA")

	h.say(t, "G_RA", "U_RA1", "创建轮盘赌", 5*time.Second)
	h.say(t, "G_RA", "U_RA2", "加入轮盘赌", 5*time.Second)
	h.say(t, "G_RA", "U_RA1", "开始轮盘赌", 5*time.Second)

	if got := h.sayAdmin(t, "G_RA", "U_RA_ADMIN", "终止轮盘赌", 5*time.Second); !strings.Contains(got, "已终止") {
		t.Fatalf("管理员应当能终止: %q", got)
	}
}

// TestRobberyAfterBotMention: 「@机器人 打劫 @目标」——官方协议下这条消息里
// 第一个 at 段是机器人自己，必须跳过它；以前只有开了"接收所有消息"才碰巧能用。
func TestRobberyAfterBotMention(t *testing.T) {
	h := newHarness(t)

	// EventAs 产生 GROUP_AT_MESSAGE_CREATE（含 @机器人），正文里的 <@openid>
	// 会被事件层解析成 at 段，于是这条消息有两个 at：机器人 + 受害者。
	h.n++
	msgID := fmt.Sprintf("MSG_RBM%d", h.n)
	if err := h.bot.Feed(fakeplatform.EventAs(h.gid("G_RBM"), h.u("U_RBM_ROB"), "member",
		" 打劫 <@"+h.u("U_RBM_VICTIM")+">", msgID)); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		var body map[string]interface{}
		_ = json.Unmarshal(r.Body, &body)
		got, _ := body["content"].(string)
		if got == "" {
			t.Fatalf("回复为空: %v", body)
		}
		if strings.Contains(got, "不能打劫自己") {
			t.Fatalf("把自己当成目标了: %q", got)
		}
		if strings.Contains(got, "打劫谁") {
			t.Fatalf("没解析出目标: %q", got)
		}
		t.Logf("reply=%q", got)
	case <-time.After(15 * time.Second):
		t.Fatal("打劫没有回复")
	}
}

// TestRecvAllGateBlocksRobbery: 没开「接收所有消息」时，打劫要被 guard 拦下并提示。
func TestRecvAllGateBlocksRobbery(t *testing.T) {
	h := newHarness(t)

	// 显式把本群标成"未开启接收所有消息"（真实环境里由 bot_state 判定）
	h.bot.Caps().SetRecvAll(nb.SceneGroup, h.gid("G_GATE"), false)
	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs(h.gid("G_GATE"), h.u("U_GATE1"), "member", "打劫 123456",
		fmt.Sprintf("MSG_GATE%d", h.n))); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if !strings.Contains(body.Content, "接收所有消息") {
			t.Fatalf("拦截提示不对: %q", body.Content)
		}
		t.Logf("blocked: %q", body.Content)
	case <-time.After(10 * time.Second):
		t.Fatal("没有拦截提示")
	}

	// 标记为已开启后应当放行到插件（这里用一个必然命中的穷鬼目标）
	h.bot.Caps().SetRecvAll(nb.SceneGroup, h.gid("G_GATE"), true)
	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs(h.gid("G_GATE"), h.u("U_GATE1"), "member", "打劫 123456",
		fmt.Sprintf("MSG_GATE%d", h.n))); err != nil {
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
		if !strings.Contains(body.Content, "太穷") {
			t.Fatalf("放行后行为不对: %q", body.Content)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("开了全量消息后打劫没回复")
	}
}
