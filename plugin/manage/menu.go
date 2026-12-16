package manage

// 管理菜单的按钮版本。
//
// 设计要点：
//   - 按钮是「回调按钮」，点击后平台推送 INTERACTION_CREATE；
//   - 点击者必须是本群管理员/群主（按钮回调没有 ZeroBot 的权限规则，得自己查）；
//   - 回复走 **event_id 被动回复**（INTERACTION_CREATE 是官方支持 event_id 的类型），
//     不占用 msg_id 的 5 次额度，也不消耗主动消息配额。

import (
	"fmt"
	"strings"

	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	nb "github.com/FloatTech/NanoBot/v2/internal"
)

// 按钮 data 前缀，避免和 joinverify 等其它插件的回调混在一起。
const menuPrefix = "manage:"

// menuKeyboard 返回管理菜单的内联键盘。
//
// admin=false 时只给只读按钮（插件列表/服务列表/我的ID）：
// 普通群员能看"有哪些插件"，但不能开关插件、改响应状态。
func menuKeyboard(admin bool) nb.Keyboard {
	row := func(btns ...nb.Button) nb.Row { return nb.Row{Buttons: btns} }
	btn := func(label, action string) nb.Button { return nb.CallbackButton(label, menuPrefix+action) }
	if !admin {
		return nb.Keyboard{Content: &nb.KeyboardContent{Rows: []nb.Row{
			row(btn("插件列表", "list"), btn("服务列表", "services")),
			row(btn("我的ID", "myid")),
		}}}
	}
	return nb.Keyboard{Content: &nb.KeyboardContent{Rows: []nb.Row{
		row(btn("插件列表", "list"), btn("服务列表", "services")),
		row(btn("我的ID", "myid"), btn("本群响应", "on"), btn("本群沉默", "off")),
		row(nb.CallbackButton("测试模式", menuPrefix+"testmode")),
	}}}
}

// menuMarkdown 是菜单正文（按钮已经带了名字，这里只留简短说明）。
func menuMarkdown() string {
	return "## 插件管理\n\n" +
		"点击下方按钮执行；需要带参数的操作请用文字指令：\n" +
		"`/启用 插件名` · `/禁用 插件名` · `/还原 插件名` · `/用法 插件名`\n\n" +
		"> 按钮仅本群管理员可用"
}

// menuMarkdownPublic 是普通群员看到的菜单正文。
func menuMarkdownPublic() string {
	return "## 插件一览\n\n" +
		"点击下方按钮查看本群已启用的插件与服务清单。\n" +
		"（也可以直接用 /插件列表、/服务列表、/我的ID）\n\n" +
		"> 启用/禁用、响应开关等操作仅本群管理员可用"
}

// messageAdmin 判断当前消息的发送者能否管理插件（超管或群管理员）。
func messageAdmin(ctx *zero.Ctx) bool {
	if zero.SuperUserPermission(ctx) {
		return true
	}
	if ctx.Event.GroupID == 0 {
		return false
	}
	role := ctx.GetGroupMemberInfo(ctx.Event.GroupID, ctx.Event.UserID, false).Get("role").Str
	return role == "owner" || role == "admin"
}

// publicActions 是普通群员也能点的按钮。
var publicActions = map[string]bool{
	"list":     true,
	"services": true,
	"myid":     true,
	"testmode": true,
}

// registerMenuInteraction 处理管理菜单的按钮回调。
func registerMenuInteraction() {
	engine.OnNotice().SetBlock(false).Handle(func(ctx *zero.Ctx) {
		if ctx.Event.NoticeType != "interaction" {
			return
		}
		bot, ok := nb.BotOf(ctx.Event.SelfID)
		if !ok {
			return
		}
		gid := ctx.Event.GroupID
		hit, ok := bot.LastInteraction(gid)
		if !ok || !strings.HasPrefix(hit.Data, menuPrefix) {
			return // 不是管理菜单的按钮，交给别的插件
		}
		action := strings.TrimPrefix(hit.Data, menuPrefix)

		if action == "testmode" {
			// 注入「测试模式」指令：菜单由 testmode 自己以 event_id 被动回复发出。
			if bot2, ok := nb.BotOf(ctx.Event.SelfID); ok {
				_ = bot2.InjectGroupCommand(hit.GID, hit.UID, "测试模式", "member")
			}
			return
		}

		if !publicActions[action] && !interactionAdmin(ctx, gid, hit.UID) {
			replyEvent(ctx, hit.EventID, "这个按钮仅本群管理员可用；查插件可以用 /插件列表、/服务列表。")
			return
		}

		text, err := menuAction(ctx, bot, gid, hit.UID, action)
		if err != nil {
			text = "执行失败：" + err.Error()
		}
		replyEvent(ctx, hit.EventID, text)
	})
}

// interactionAdmin 判断点击按钮的人是不是本群管理员/群主。
//
// 按钮回调没有 ZeroBot 的 AdminPermission，必须自己查；查不到角色时按
// "不是管理员"处理，避免普通成员乱点。
func interactionAdmin(ctx *zero.Ctx, gid, uid int64) bool {
	if gid == 0 {
		return true // 私聊里点按钮的用户就是使用者本人
	}
	if bot, ok := nb.BotOf(ctx.Event.SelfID); ok {
		for _, s := range bot.SuperUserIDs() {
			if s == uid {
				return true
			}
		}
	}
	role := ctx.GetGroupMemberInfo(gid, uid, false).Get("role").Str
	return role == "owner" || role == "admin"
}

// replyEvent 用 event_id 被动回复一条文本消息。
//
// eventID 必须是**事件最外层**的 id（InteractionHit.EventID）。用 interaction_id
// 会被平台拒绝：40034025 请求参数 event_id 无效。
func replyEvent(ctx *zero.Ctx, eventID, text string) {
	if eventID == "" {
		// 拿不到外层 id 就退化成普通消息，至少别让用户点了没反应
		ctx.SendChain(message.Text(text))
		return
	}
	ctx.SendGroupMessage(ctx.Event.GroupID, []message.Segment{
		nb.EventReplySegment(eventID),
		message.Text(text),
	})
}

// menuAction 执行一个按钮对应的动作，返回要回复的文本。
func menuAction(ctx *zero.Ctx, bot *nb.Bot, gid, uid int64, action string) (string, error) {
	switch action {
	case "list":
		return pluginListText(gid), nil
	case "services":
		return serviceText(gid), nil
	case "events":
		return eventDiagText(bot), nil
	case "media":
		return mediaText(bot), nil
	case "myid":
		return myIDText(uid), nil
	case "on", "off":
		return switchText(ctx, gid, action == "on"), nil
	}
	return "", fmt.Errorf("未知的按钮动作 %q", action)
}
