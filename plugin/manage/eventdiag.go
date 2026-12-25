package manage

// /事件诊断：打印最近收到的网关事件类型。
//
// 用来回答"入群/退群没反应到底是没推还是没处理"——
// 如果列表里根本没有 GROUP_MEMBER_ADD/GROUP_MEMBER_REMOVE，
// 那就是平台侧没推送（intents 或权限问题），插件再改也没用。

import (
	"fmt"
	"strings"

	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	nb "github.com/FloatTech/NanoBot/v2/internal"
)

func registerEventDiag() {
	engine.On("message", commandExact("事件诊断", "event_diag"), zero.UserOrGrpAdmin, addressed, slash).
		SetBlock(true).FirstPriority().Handle(eventDiag)
}

func eventDiag(ctx *zero.Ctx) {
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		ctx.SendChain(message.Text("拿不到机器人实例"))
		return
	}
	ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(eventDiagText(bot)))
}

// eventDiagText 生成事件诊断文本（文字指令与按钮共用）。
func eventDiagText(bot *nb.Bot) string {
	events := bot.RecentEvents(20)
	if len(events) == 0 {
		return "还没有收到过任何网关事件。"
	}
	var b strings.Builder
	b.WriteString("最近收到的事件（最旧在前）：\n")
	memberSeen := false
	for _, e := range events {
		fmt.Fprintf(&b, "· %s  %s\n", e.At.Format("15:04:05"), e.Type)
		if strings.Contains(e.Type, "MEMBER") {
			memberSeen = true
		}
	}
	b.WriteString("\n")
	if memberSeen {
		b.WriteString("✅ 事件里有 MEMBER 相关类型，说明平台会推群成员事件。")
	} else {
		b.WriteString("⚠️ 还没有收到 MEMBER 相关事件。若刚做过进退群测试，请检查：\n" +
			"   · 机器人网关 intents 是否包含 GROUP_MEMBER_EVENT（1<<24），旧构建可能缺少这一位；\n" +
			"   · 网关是否在线/是否发生断线丢事件；\n" +
			"   · 再发一次进退群测试后查看 /事件诊断。")
	}
	return b.String()
}
