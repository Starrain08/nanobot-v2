// Package chat 基础反应 + 群空调，移植自 ZeroBot-Plugin/plugin/chat。
//
// 与上游的差异：
//   - 「戳一戳」已恢复：官方会以 message_type=104 / nudge 消息事件下发戳一戳，
//     但只下发其他群友戳机器人的事件；基座将其转成 notice/notify/poke，
//     本插件按上游的令牌桶限频回复；
//   - 昵称取值抽成 botName()，READY 之前回调也有兜底。
package chat

import (
	"math/rand"
	"strconv"
	"sync"
	"time"

	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/extension/rate"
	"github.com/wdvxdr1123/ZeroBot/message"

	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
)

// aircon 是每群的空调状态。上游用的是裸 map（并发读写不安全），这里加锁。
type aircon struct {
	mu      sync.Mutex
	temp    map[int64]int
	running map[int64]bool
}

func (a *aircon) get(gid int64) (int, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.temp == nil {
		a.temp = make(map[int64]int, 8)
	}
	if a.running == nil {
		a.running = make(map[int64]bool, 8)
	}
	t, ok := a.temp[gid]
	if !ok {
		t = 26
	}
	return t, a.running[gid]
}

func (a *aircon) set(gid int64, temp int, running bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.temp == nil {
		a.temp = make(map[int64]int, 8)
	}
	if a.running == nil {
		a.running = make(map[int64]bool, 8)
	}
	a.temp[gid] = temp
	a.running[gid] = running
}

func botName() string {
	if len(zero.BotConfig.NickName) > 0 && zero.BotConfig.NickName[0] != "" {
		return zero.BotConfig.NickName[0]
	}
	return "bot"
}

func init() {
	var ac aircon
	poke := rate.NewManager[int64](time.Minute*5, 8) // 戳一戳令牌桶：5 分钟 8 块
	engine := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "基础反应, 群空调",
		Help: "- [@BOT]（无正文）\n" +
			"- 戳一戳BOT（其他群友戳机器人时触发）\n" +
			"- 空调开\n- 空调关\n- 群温度\n- 设置温度[正整数]\n",
	})

	// 被 @ 且没有正文
	engine.OnFullMatch("", zero.OnlyToMe).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			name := botName()
			ctx.SendChain(message.Text([]string{
				name + "在此，有何贵干~",
				"(っ●ω●)っ在~",
				"这里是" + name + "(っ●ω●)っ",
				name + "不在呢~",
			}[rand.Intn(4)]))
		})

	// 戳一戳：基座只把"其他群友戳机器人"的官方 nudge 事件转成 notice/notify/poke，
	// target_id=selfID 使 zero.OnlyToMe 成立。按上游 chat 的令牌桶限频：
	// 5 分钟 8 块；一次消耗 3 块时回复"请不要戳"，否则消耗 1 块回复"干嘛"；耗尽则忽略。
	engine.On("notice/notify/poke", zero.OnlyToMe).SetBlock(false).
		Handle(func(ctx *zero.Ctx) {
			if ctx.Event.GroupID == 0 {
				return // 仅群聊戳一戳
			}
			name := botName()
			switch {
			case poke.Load(ctx.Event.GroupID).AcquireN(3):
				ctx.SendChain(message.Text("请不要戳", name, " >_<"))
			case poke.Load(ctx.Event.GroupID).Acquire():
				ctx.SendChain(message.Text("喂(#`O′) 戳", name, "干嘛！"))
			default:
				// 频繁触发，不回复
			}
		})

	// 群空调
	engine.OnFullMatch("空调开", zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			t, _ := ac.get(ctx.Event.GroupID)
			ac.set(ctx.Event.GroupID, t, true)
			ctx.SendChain(message.Text("❄️哔~"))
		})
	engine.OnFullMatch("空调关", zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			ac.set(ctx.Event.GroupID, 26, false)
			ctx.SendChain(message.Text("💤哔~"))
		})
	engine.OnRegex(`设置温度(\d+)`, zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			temp, err := strconv.Atoi(ctx.State["regex_matched"].([]string)[1])
			if err != nil || temp < 0 || temp > 100 {
				ctx.SendChain(message.Text("温度要在 0~100 之间"))
				return
			}
			_, on := ac.get(ctx.Event.GroupID)
			ac.set(ctx.Event.GroupID, temp, on)
			ac.State(ctx, temp)
		})
	engine.OnFullMatch("群温度", zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			t, _ := ac.get(ctx.Event.GroupID)
			ac.State(ctx, t)
		})
}

// State 按开关状态回一句话。
func (a *aircon) State(ctx *zero.Ctx, temp int) {
	if _, on := a.get(ctx.Event.GroupID); on {
		ctx.SendChain(message.Text("❄️风速中\n群温度 ", temp, "℃"))
		return
	}
	ctx.SendChain(message.Text("💤\n群温度 ", temp, "℃"))
}
