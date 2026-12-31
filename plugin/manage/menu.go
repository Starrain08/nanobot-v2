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
	"strconv"
	"strings"

	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	nb "github.com/FloatTech/NanoBot/v2/internal"
)

// 按钮 data 前缀，避免和 joinverify 等其它插件的回调混在一起。
const menuPrefix = "manage:"

// menuKeyboard 返回菜单的内联键盘。
//
// 按钮的 Permission.Type=0 指定用户：只有触发该菜单指令的人（ownerOID）能在
// 客户端点击；按钮 data 里同时带上触发者内部 UID，回调侧再做一次服务端校验，
// 双重保证其他人无法点击/重放按钮。
func menuKeyboard(admin bool, ownerUID int64, ownerOID string) nb.Keyboard {
	row := func(btns ...nb.Button) nb.Row { return nb.Row{Buttons: btns} }
	btn := func(label, action string) nb.Button {
		data := fmt.Sprintf("%s%s:%d", menuPrefix, action, ownerUID)
		b := nb.CallbackButton(label, data)
		if ownerOID != "" {
			b.Action.Permission = &nb.Permission{Type: 0, SpecifyUserIDs: []string{ownerOID}}
		} else {
			// 取不到 openid 时退化为仅管理者可点（失败关闭），不放开给所有人。
			b.Action.Permission = &nb.Permission{Type: 1}
		}
		return b
	}
	if !admin {
		return nb.Keyboard{Content: &nb.KeyboardContent{Rows: []nb.Row{
			row(btn("插件列表", "list"), btn("服务列表", "services")),
			row(btn("我的ID", "myid")),
		}}}
	}
	return nb.Keyboard{Content: &nb.KeyboardContent{Rows: []nb.Row{
		row(btn("插件列表", "list"), btn("服务列表", "services")),
		row(btn("我的ID", "myid"), btn("本群响应", "on"), btn("本群沉默", "off")),
		row(btn("测试模式", "testmode")),
	}}}
}

// parseMenuButtonData 解析 manage:<action>:<ownerUID>。
func parseMenuButtonData(data string) (action string, owner int64, ok bool) {
	rest := strings.TrimPrefix(data, menuPrefix)
	i := strings.LastIndex(rest, ":")
	if i <= 0 || i+1 >= len(rest) {
		return "", 0, false
	}
	owner, err := strconv.ParseInt(rest[i+1:], 10, 64)
	if err != nil || owner == 0 {
		return "", 0, false
	}
	return rest[:i], owner, true
}

// callerOpenID 返回当前消息发送者的 openid（按钮 Permission 指定用户要用）。
func callerOpenID(ctx *zero.Ctx) string {
	if ctx == nil || ctx.Event == nil {
		return ""
	}
	if b, ok := nb.BotOf(ctx.Event.SelfID); ok {
		if oid, ok := b.IDs().OID(ctx.Event.UserID); ok {
			return oid
		}
	}
	return ""
}

// menuMarkdown 是菜单正文（按钮已经带了名字，这里只留简短说明）。
func menuMarkdown() string {
	return "## 插件管理\n\n" +
		"点击下方按钮执行；需要带参数的操作请用文字指令：\n" +
		"`/启用 插件名` · `/禁用 插件名` · `/还原 插件名` · `/用法 插件名`\n\n" +
		"> 按钮仅本群管理员可用"
}

// menuMarkdownPublic 是功能/插件菜单正文（面向所有群员，只读）。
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

// publicActions 是功能/插件菜单里普通群员可点的只读按钮。
// 注意 testmode 不在其中：测试模式入口仅管理员可用。
var publicActions = map[string]bool{
	"list":     true,
	"services": true,
	"myid":     true,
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
		hit, ok := nb.InteractionOf(ctx)
		if !ok {
			hit, ok = bot.LastInteraction(gid)
		}
		if !ok || !strings.HasPrefix(hit.Data, menuPrefix) {
			return // 不是管理菜单的按钮，交给别的插件
		}
		action, ownerUID, ownerOK := parseMenuButtonData(hit.Data)
		if !ownerOK {
			replyEvent(ctx, hit.EventID, "这个按钮已失效，请重新发送菜单指令。")
			return
		}
		// 点击者以当前事件为准（快照里的 hit 可能已被同群下一次点击覆盖）。
		uid := ctx.Event.UserID
		if uid == 0 {
			uid = hit.UID
		}
		// 只允许触发这条菜单指令的人本人点击；即使同群其他管理员也不能代点。
		if uid != ownerUID {
			replyEvent(ctx, hit.EventID, "这个按钮仅菜单指令触发者本人可点击；请自己发送对应的菜单指令。")
			return
		}
		// 管理菜单上的只读按钮（来自功能/插件菜单）允许普通群员点击；其余按钮
		// （含管理菜单里的同名按钮与「测试模式」入口）仍要求本群管理员/群主/超管。
		if action == "testmode" {
			if !interactionAdmin(ctx, gid, uid) {
				replyEvent(ctx, hit.EventID, "这个按钮仅本群管理员可用；查插件可以用 /插件列表、/服务列表。")
				return
			}
			// 注入「测试模式」指令：以管理角色注入，让后续 handler 仍按权限校验。
			if bot2, ok := nb.BotOf(ctx.Event.SelfID); ok {
				_ = bot2.InjectGroupCommand(hit.GID, uid, "测试模式", "admin")
			} else {
				replyEvent(ctx, hit.EventID, "拿不到机器人实例")
			}
			return
		}
		if !publicActions[action] && !interactionAdmin(ctx, gid, uid) {
			replyEvent(ctx, hit.EventID, "这个按钮仅本群管理员可用；查插件可以用 /插件列表、/服务列表。")
			return
		}

		text, err := menuAction(ctx, bot, gid, uid, action)
		if err != nil {
			text = "执行失败：" + err.Error()
		}
		if action == "list" {
			// 插件列表使用 Markdown 块引用列表展示，与 /插件列表 文字指令保持一致。
			replyEventMarkdown(ctx, hit.EventID, text)
			return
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

// replyEventMarkdown 用 event_id 被动回复 Markdown（按钮回调的只读信息页）。
func replyEventMarkdown(ctx *zero.Ctx, eventID, md string) {
	if eventID == "" || ctx.Event.GroupID == 0 {
		ctx.SendChain(nb.MarkdownSegment(md))
		return
	}
	ctx.SendGroupMessage(ctx.Event.GroupID, []message.Segment{
		nb.EventReplySegment(eventID),
		nb.MarkdownSegment(md),
	})
}

// menuAction 执行一个按钮对应的动作，返回要回复的文本。
func menuAction(ctx *zero.Ctx, bot *nb.Bot, gid, uid int64, action string) (string, error) {
	switch action {
	case "list":
		return pluginListMarkdown(gid), nil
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
