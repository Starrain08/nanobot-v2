package manage

// 响应 / 沉默 / 全局响应 / 全局沉默。
//
// 权限对齐 ZeroBot-Plugin 里同名命令：
//
//	响应 / 沉默        群管或私聊本人，且需要 @ 机器人
//	全局响应 / 全局沉默 仅超管，且需要 @ 机器人
//
// 语义也和 ZBP 一致：响应/沉默作用于当前群；全局的两个作用于所有群和私聊。
// 基座额外修了一处：zbpctrl 的 CanResponse 先看每群自己的记录，只写 gid=0 的
// 「全局沉默」压不住已经显式开启过的群，所以这里会连同这些群一起关掉。

import (
	"strconv"
	"strings"

	"github.com/FloatTech/zbputils/control"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	plugins "github.com/FloatTech/NanoBot/v2/plugin"
)

func registerSwitch() {
	engine.On("message", commandExact("响应", "response"), zero.UserOrGrpAdmin, addressed, slash).
		SetBlock(true).FirstPriority().Handle(func(ctx *zero.Ctx) { switchOn(ctx, true) })

	engine.On("message", commandExact("沉默", "silence"), zero.UserOrGrpAdmin, addressed, slash).
		SetBlock(true).FirstPriority().Handle(func(ctx *zero.Ctx) { switchOn(ctx, false) })

	engine.On("message", commandExact("全局响应", "allresponse"), zero.SuperUserPermission, addressed, slash).
		SetBlock(true).FirstPriority().Handle(func(ctx *zero.Ctx) { globalSwitch(ctx, true) })

	engine.On("message", commandExact("全局沉默", "allsilence"), zero.SuperUserPermission, addressed, slash).
		SetBlock(true).FirstPriority().Handle(func(ctx *zero.Ctx) { globalSwitch(ctx, false) })
}

// switchOn 处理当前会话的响应开关。
func switchOn(ctx *zero.Ctx, on bool) {
	gid := ctx.Event.GroupID
	if gid == 0 {
		// 私聊：control 层的开关键就是全局键（Handler 收到的是 GroupID=0），
		// 所以私聊里改开关等于改全局，只能由超管操作。
		if !zero.SuperUserPermission(ctx) {
			reply(ctx, "私聊受全局开关控制，请联系管理员发送 /全局响应 或 /全局沉默")
			return
		}
		globalSwitch(ctx, on)
		return
	}

	name := botNickName()
	if on {
		if control.CanResponse(gid) {
			reply(ctx, "本群已经在工作啦")
			return
		}
		if err := control.Response(gid); err != nil {
			reply(ctx, "ERROR: "+err.Error())
			return
		}
		plugins.MarkGranted(gid) // 记入名单，「全局沉默」时要一起关掉
		reply(ctx, name+"将开始在本群工作啦~")
		return
	}
	if !control.CanResponse(gid) {
		reply(ctx, "本群已经在休息啦")
		return
	}
	if err := control.Silence(gid); err != nil {
		reply(ctx, "ERROR: "+err.Error())
		return
	}
	reply(ctx, name+"将开始在本群休息啦~")
}

// globalSwitch 处理全局开关：影响所有群和私聊。
func globalSwitch(ctx *zero.Ctx, on bool) {
	name := botNickName()
	if on {
		plugins.SetGlobalOff(false)
		if err := control.Response(0); err != nil {
			// already in response：仍然是"全部开启"的状态，不当作失败
			if control.CanResponse(0) {
				reply(ctx, "全部位置已经在工作啦")
				return
			}
			reply(ctx, "ERROR: "+err.Error())
			return
		}
		reply(ctx, name+"将开始在全部位置工作啦~")
		return
	}

	plugins.SetGlobalOff(true)
	scopes := plugins.SilenceAll()
	_ = control.Silence(0)
	reply(ctx, name+"已将全部位置设为休息（一并关闭了 "+strconv.Itoa(len(scopes))+" 个已开启的会话）")
}

func reply(ctx *zero.Ctx, text string) {
	ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(text))
}

// botNickName 安全地取机器人昵称：bots.yaml 没配昵称时不能下标越界 panic。
func botNickName() string {
	if len(zero.BotConfig.NickName) > 0 && zero.BotConfig.NickName[0] != "" {
		return zero.BotConfig.NickName[0]
	}
	return "机器人"
}

// commandExact 比 zero.CommandRule 更严格：命令词后面必须是结尾或空白。
//
// ZeroBot 的 CommandRule 是纯前缀匹配，于是 "/响应堆" 会被当成 "/响应"、
// "/用法xxx" 会被当成 "/用法 xxx"；manage 的命令又都是 FirstPriority + SetBlock，
// 会把别的插件的同类命令吃掉。这里要求"命令词 + 边界"，正常用法（空格分隔参数）
// 完全不受影响。
func commandExact(commands ...string) zero.Rule {
	return func(ctx *zero.Ctx) bool {
		if len(ctx.Event.Message) == 0 || ctx.Event.Message[0].Type != "text" {
			return false
		}
		first := ctx.Event.Message[0].Data["text"]
		for _, cmd := range commands {
			if !strings.HasPrefix(first, cmd) {
				continue
			}
			rest := first[len(cmd):]
			if rest != "" && !strings.HasPrefix(rest, " ") && !strings.HasPrefix(rest, "\u3000") {
				continue
			}
			ctx.State["command"] = cmd
			arg := strings.TrimLeft(rest, " \u3000")
			if len(ctx.Event.Message) > 1 {
				arg += ctx.Event.Message[1:].ExtractPlainText()
			}
			ctx.State["args"] = arg
			return true
		}
		return false
	}
}

// switchText 执行"本群响应/沉默"并返回给用户的提示（按钮回调共用）。
func switchText(ctx *zero.Ctx, gid int64, on bool) string {
	name := botNickName()
	if on {
		if control.CanResponse(gid) {
			return "本群已经在工作啦"
		}
		if err := control.Response(gid); err != nil {
			return "ERROR: " + err.Error()
		}
		plugins.MarkGranted(gid)
		return name + "将开始在本群工作啦~"
	}
	if !control.CanResponse(gid) {
		return "本群已经在休息啦"
	}
	if err := control.Silence(gid); err != nil {
		return "ERROR: " + err.Error()
	}
	return name + "将开始在本群休息啦~"
}
