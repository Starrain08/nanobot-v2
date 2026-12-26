// Package chat 基础反应 + 群空调，移植自 ZeroBot-Plugin/plugin/chat。
//
// 与上游的差异：
//   - 「戳一戳」已恢复：官方会以 message_type=104 / nudge 消息事件下发戳一戳，
//     但只下发其他群友戳机器人的事件；基座将其转成 notice/notify/poke，
//     本插件按上游的令牌桶限频回复；
//   - 昵称取值抽成 botName()，READY 之前回调也有兜底。
package chat

import (
	"context"
	"math/rand"
	"strconv"
	"sync"
	"time"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/sirupsen/logrus"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/extension/rate"
	"github.com/wdvxdr1123/ZeroBot/message"

	"github.com/FloatTech/NanoBot/v2/plugin/guard"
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
	//
	// 注意：实测用戳一戳事件的 msg_id 做被动回复时，平台会在客户端自动加上戳人者
	// 的 @（如「@星雨 请不要戳星雨 >_<」），请求体本身并没有 @ 字符。因此这里优先
	// 用 SendGroupProactiveText 主动发送，回复内容保持纯文本、不带 @。
	//
	// 该功能本质仍属于被动可回复：群未允许主动消息或主动发送失败时，回退到
	// ctx.SendChain 用基座为戳一戳建立的被动票据兜底，保证没有主动消息权限也能
	// 正常使用（被动兜底时平台可能自动加 @，这是平台行为）。
	engine.On("notice/notify/poke", zero.OnlyToMe).SetBlock(false).
		Handle(func(ctx *zero.Ctx) {
			if ctx.Event.GroupID == 0 {
				return // 仅群聊戳一戳
			}
			name := botName()
			reply := ""
			switch {
			case poke.Load(ctx.Event.GroupID).AcquireN(3):
				reply = "请不要戳" + name + " >_<"
			case poke.Load(ctx.Event.GroupID).Acquire():
				reply = "喂(#`O′) 戳" + name + "干嘛！"
			default:
				// 频繁触发，不回复
				return
			}
			sent := false
			if bot, ok := nb.BotOf(ctx.Event.SelfID); ok {
				if groupOID, ok := bot.IDs().OID(ctx.Event.GroupID); ok && guard.ProactiveAllowed(ctx) {
					c, cancel := context.WithTimeout(context.Background(), 15*time.Second)
					if _, err := bot.SendGroupProactiveText(c, groupOID, reply); err != nil {
						logrus.Debugf("[chat] 戳一戳主动回复失败（gid=%d），回退被动回复: %v", ctx.Event.GroupID, err)
					} else {
						sent = true
					}
					cancel()
				}
			}
			if !sent {
				// 主动消息未允许 / 主动发送失败：使用基座为戳一戳建立的被动票据兜底。
				// 平台可能在客户端展示上自动加 @戳人者，但功能在无主动权限时仍可用。
				ctx.SendChain(message.Text(reply))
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
