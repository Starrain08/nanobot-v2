package manage

// /启用 /禁用 /还原：按群控制单个服务（通过 control.AutoRegister 注册的那些）。
//
// 之前这三个指令只写在了帮助文本里，实际没有任何处理器把它们接上
// （上游 ZeroBot-Plugin 的 manager 提供，移植时漏掉了），所以用户发出去
// "毫无反应、状态也不变"。这里补齐，直接调用 zbpctrl 的
// Enable / Disable / Reset，状态落在 data/Control/plugins.db 里持久化。

import (
	"strings"

	"github.com/FloatTech/zbputils/control"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

func registerEnable() {
	engine.On("message", commandExact("启用", "enable"), zero.UserOrGrpAdmin, addressed, slash).
		SetBlock(true).FirstPriority().Handle(func(ctx *zero.Ctx) { enableSwitch(ctx, 1) })

	engine.On("message", commandExact("禁用", "disable"), zero.UserOrGrpAdmin, addressed, slash).
		SetBlock(true).FirstPriority().Handle(func(ctx *zero.Ctx) { enableSwitch(ctx, 0) })

	engine.On("message", commandExact("还原", "restore"), zero.UserOrGrpAdmin, addressed, slash).
		SetBlock(true).FirstPriority().Handle(func(ctx *zero.Ctx) { enableSwitch(ctx, -1) })
}

// enableSwitch: op = 1 启用, 0 禁用, -1 还原默认。
func enableSwitch(ctx *zero.Ctx, op int) {
	name := strings.TrimSpace(ctx.State["args"].(string))
	if name == "" {
		ctx.SendChain(message.Reply(ctx.Event.MessageID),
			message.Text("用法：/启用 插件名  |  /禁用 插件名  |  /还原 插件名\n（先 /插件列表 看有哪些插件）"))
		return
	}
	c, ok := control.Lookup(name)
	if !ok {
		ctx.SendChain(message.Reply(ctx.Event.MessageID),
			message.Text("没有名为「"+name+"」的插件。\n发 /插件列表 可以看本群可用的插件名。"))
		return
	}
	grp := scope(ctx)

	switch op {
	case 1:
		c.Enable(grp)
	case 0:
		c.Disable(grp)
	default:
		c.Reset(grp)
	}

	state := "已启用"
	switch op {
	case 0:
		state = "已禁用"
	case -1:
		def := "默认禁用"
		if !c.Options.DisableOnDefault {
			def = "默认启用"
		}
		state = "已恢复" + def
	}
	now := "● 启用中"
	if !c.IsEnabledIn(grp) {
		now = "○ 已禁用"
	}
	ctx.SendChain(message.Reply(ctx.Event.MessageID),
		message.Text("「"+name+"」"+state+"（本群当前："+now+"）\n用 /插件列表 可查看全部状态。"))
}
