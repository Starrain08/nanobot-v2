// Package testmode 测试模式菜单（回调按钮版）。
//
// 与管理菜单同一套机制：按钮是**回调按钮**，点击后平台推 INTERACTION_CREATE，
// 这里再做权限校验，然后通过 Bot.InjectGroupCommand 以点击者身份注入一条群指令，
// 让原有 handler/权限/回复链路原样执行。
package testmode

import (
	"fmt"
	"strings"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/testmenu"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

func init() {
	// 裸插件：和原 echo 一样不受 zbpctrl 的响应开关影响。
	engine := zero.New()

	testmenu.Register("ping", "连通性自检，回 pong", false)
	testmenu.Register("echo <文本>", "原样回显文本", false)
	testmenu.Register("whoami", "显示 self/user/group 会话信息", false)

	engine.OnFullMatchGroup([]string{"测试模式", "测试菜单"}).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			if ctx.Event.GroupID == 0 {
				renderText(ctx)
				return
			}
			ctx.SendChain(nb.MarkdownText(testmenu.MenuMarkdown()),
				nb.KeyboardSegment(testmenu.Keyboard()))
		})

	engine.OnFullMatch("ping", zero.OnlyToMe).SetBlock(true).
		Handle(func(ctx *zero.Ctx) { ctx.SendChain(message.Text("pong")) })

	engine.OnPrefix("echo ", zero.OnlyToMe).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			ctx.SendChain(message.Text(ctx.State["args"].(string)))
		})

	engine.OnFullMatch("whoami", zero.OnlyToMe).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			kind := "私聊"
			if ctx.Event.GroupID != 0 {
				kind = "群聊"
			}
			ctx.SendChain(message.Text(fmt.Sprintf(
				"%s | self=%d user=%d group=%d", kind, ctx.Event.SelfID, ctx.Event.UserID, ctx.Event.GroupID,
			)))
		})

	// 回调按钮：点击后执行对应测试。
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
		if !ok || !strings.HasPrefix(hit.Data, testmenu.Prefix) {
			return // 不是测试模式的按钮
		}
		cmd := strings.TrimPrefix(hit.Data, testmenu.Prefix)
		item, ok := testmenu.Find(cmd)
		if !ok {
			reply(ctx, hit.EventID, "未知的测试指令")
			return
		}
		if item.Admin && !interactionAdmin(ctx, hit.GID, hit.UID) {
			reply(ctx, hit.EventID, "这个测试仅本群管理员可用。")
			return
		}
		if strings.HasPrefix(cmd, "echo") {
			reply(ctx, hit.EventID, "echo 需要参数，请直接发送：echo 文本")
			return
		}
		role := "member"
		if interactionAdmin(ctx, hit.GID, hit.UID) {
			role = "admin"
		}
		if err := bot.InjectGroupCommand(hit.GID, hit.UID, cmd, role); err != nil {
			reply(ctx, hit.EventID, "执行失败："+err.Error())
			return
		}
		reply(ctx, hit.EventID, "已执行："+cmd)
	})
}

// renderText 是私聊兜底（没有键盘）。
func renderText(ctx *zero.Ctx) {
	var b strings.Builder
	b.WriteString("【测试模式】可用自检指令：\n")
	for _, it := range testmenu.All() {
		b.WriteString("- ")
		if it.Admin {
			b.WriteString("(管理员) ")
		}
		b.WriteString(it.Command)
		if it.Desc != "" {
			b.WriteString("：")
			b.WriteString(it.Desc)
		}
		b.WriteString("\n")
	}
	ctx.SendChain(message.Text(strings.TrimRight(b.String(), "\n")))
}

// reply 用 event_id 被动回复一条文本。
func reply(ctx *zero.Ctx, eventID, text string) {
	if eventID == "" {
		ctx.SendChain(message.Text(text))
		return
	}
	ctx.SendGroupMessage(ctx.Event.GroupID, []message.Segment{
		nb.EventReplySegment(eventID),
		message.Text(text),
	})
}

// interactionAdmin 判断点击者是否本群管理员/群主。
func interactionAdmin(ctx *zero.Ctx, gid, uid int64) bool {
	if gid == 0 {
		return true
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
