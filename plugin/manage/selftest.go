package manage

// 自检：一条指令看清"事件到没到、回复发没发出去、服务开没开"。
//
// 「指令没反应」时，问题只可能在这几层：WebSocket 没收到事件、事件到了但
// 插件被响应开关挡住、或者发送被平台拒绝。这个命令把三层状态一次打出来，
// 而且它自己走裸引擎（不受响应开关影响），所以总能回你。

import (
	"fmt"
	"sort"
	"strings"

	"github.com/FloatTech/zbputils/control"
	zero "github.com/wdvxdr1123/ZeroBot"

	nb "github.com/FloatTech/NanoBot/v2/internal"
)

func init() {
	// 用「框架自检」而不是「自检」：上游 aifalse 插件的指令就是「自检」，
	// 这里排在 FirstPriority，用同名会把 aifalse 完全挡住。
	engine.On("message", commandExact("框架自检", "selftest"), zero.UserOrGrpAdmin, addressed, slash).
		SetBlock(true).FirstPriority().Handle(selfTest)
}

func selfTest(ctx *zero.Ctx) {
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		reply(ctx, "拿不到机器人实例")
		return
	}
	t := bot.Telemetry()

	var b strings.Builder
	b.WriteString("运行自检\n")
	fmt.Fprintf(&b, "· 传输：%s，intents=%d，selfID=%d\n", t.Transport, t.Intents, t.SelfID)
	fmt.Fprintf(&b, "· 运行时长：%s\n", t.Uptime.Round(1e9*60))
	fmt.Fprintf(&b, "· 收到事件：%d 条", t.Events)
	if t.LastEvent != "" {
		fmt.Fprintf(&b, "（最近：%s）", t.LastEvent)
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "· 发送消息：成功 %d，失败 %d\n", t.SendsOK, t.SendsFailed)

	keys := make([]string, 0, len(t.EventsByKey))
	for k := range t.EventsByKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "    - %s × %d\n", k, t.EventsByKey[k])
	}

	// 本群响应开关（control 层）
	grp := ctx.Event.GroupID
	if grp != 0 {
		if control.CanResponse(grp) {
			b.WriteString("· 本群响应：已开启\n")
		} else {
			b.WriteString("· 本群响应：**已关闭**（发 /响应 开启）\n")
		}
	} else if control.CanResponse(0) {
		b.WriteString("· 全局响应：已开启\n")
	} else {
		b.WriteString("· 全局响应：**已关闭**（发 /全局响应 开启）\n")
	}

	// 服务注册情况
	total := len(collect())
	fmt.Fprintf(&b, "· 已注册服务：%d 个\n", total)

	switch {
	case t.Events == 0:
		b.WriteString("\n结论：一条事件都没收到 —— 检查 WebSocket 是否在线、intents 是否包含群消息。")
	case t.SendsFailed > 0 && t.SendsOK == 0:
		b.WriteString("\n结论：能收不能发 —— 看日志里的 [api] send_group_msg / send_private_msg / send_msg 错误码。")
	default:
		b.WriteString("\n结论：收发链路正常，问题在具体插件或权限。")
	}

	reply(ctx, b.String())
}
