// Package btn 是「消息按钮」可用性自测插件。
//
// 2026-11-30 实测结论：群聊里的自定义按钮、回调按钮全部可用
// （发得出去、点得动、INTERACTION_CREATE 能收到、回应后不再转圈），无需额外申请。
//
// 官方「消息按钮」接口页仍写着自定义按钮「内邀开通」，与 FAQ（2026-11：
// 「已开放到所有机器人」）矛盾，属文档滞后。本插件保留下来当作回归自检：
// 以后平台要是又收紧，跑一次 /按钮测试 + 点一下回调按钮就能立刻看出来。
package btn

import (
	testmenu "github.com/FloatTech/NanoBot/v2/internal/testmenu"
	"log"
	"time"

	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	nb "github.com/FloatTech/NanoBot/v2/internal"
)

func init() {
	testmenu.Register("按钮测试", "发一条带按钮的 markdown 验证按钮能力", true)
	testmenu.Register("按钮状态", "查看最近一次按钮回调", true)
	// 裸插件：这是测试插件，不该出现在 /服务列表 里。
	engine := zero.New()

	engine.OnFullMatch("按钮测试", zero.OnlyGroup, zero.AdminPermission).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			ownerOID := ""
			if bot, ok := nb.BotOf(ctx.Event.SelfID); ok {
				ownerOID, _ = bot.IDs().OID(ctx.Event.UserID)
			}
			kb := nb.Keyboard{
				Content: &nb.KeyboardContent{
					Rows: []nb.Row{
						{Buttons: []nb.Button{
							{ // 指令按钮：点一下等于发「@机器人 打劫 123456」
								ID:         "t_cmd",
								RenderData: &nb.RenderData{Label: "指令按钮", VisitedLabel: "已点击", Style: 1},
								Action: &nb.Action{
									Type: 2, Data: "打劫 123456",
									Permission:    &nb.Permission{Type: 2},
									UnsupportTips: "客户端不支持指令按钮",
								},
							},
							{ // 跳转按钮
								ID:         "t_url",
								RenderData: &nb.RenderData{Label: "跳转按钮", VisitedLabel: "已点击", Style: 1},
								Action: &nb.Action{
									Type: 0, Data: "https://q.qq.com",
									Permission:    &nb.Permission{Type: 2},
									UnsupportTips: "客户端不支持跳转按钮",
								},
							},
							{ // 回调按钮：点了会推 INTERACTION_CREATE，需要回应
								ID:         "t_cb",
								RenderData: &nb.RenderData{Label: "回调按钮", VisitedLabel: "已回调", Style: 1},
								Action: &nb.Action{
									Type: 1, Data: "btn-test:" + time.Now().Format("150405"),
									Permission:    &nb.Permission{Type: 2},
									UnsupportTips: "客户端不支持回调按钮",
								},
							},
						}},
					},
				},
			}

			// 按钮只允许触发「按钮测试」指令的人本人点击。
			for r := range kb.Content.Rows {
				for i := range kb.Content.Rows[r].Buttons {
					btn := &kb.Content.Rows[r].Buttons[i]
					if btn.Action != nil {
						if ownerOID != "" {
							btn.Action.Permission = &nb.Permission{Type: 0, SpecifyUserIDs: []string{ownerOID}}
						} else {
							btn.Action.Permission = &nb.Permission{Type: 1}
						}
					}
				}
			}
			ctx.SendChain(
				nb.MarkdownSegment("## 按钮能力测试\n"+
					"能看到下面这排按钮 → 自定义按钮**已开放**。\n\n"+
					"按钮仅限触发「按钮测试」的本人点击；其他人点击会提示「无权限操作」，属于正常的本人限定。\n\n"+
					"点击「回调按钮」：\n"+
					"· 提示「操作成功」→ 回调链路正常；\n"+
					"· 一直没有回应/转圈 → 检查机器人是否收到 INTERACTION_CREATE 并回应（基座默认会自动回应 code=0），可再发送「按钮状态」查看最近一次回调。\n"+
					"回调按钮当前已开放使用，无需额外申请权限。"),
				nb.KeyboardSegment(kb),
			)
		})

	engine.OnFullMatch("按钮状态", zero.OnlyGroup, zero.AdminPermission).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			bot, ok := nb.BotOf(ctx.Event.SelfID)
			if !ok {
				ctx.SendChain(message.Text("拿不到机器人实例"))
				return
			}
			hit, ok := bot.LastInteraction(ctx.Event.GroupID)
			if !ok {
				ctx.SendChain(message.Reply(ctx.Event.MessageID),
					message.Text("还没收到过按钮回调。"))
				return
			}
			ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(
				"最近一次按钮回调：\n",
				"· 时间：", hit.At.Format("2006-01-02 15:04:05"), "\n",
				"· 按钮 id：", hit.ButtonID, "\n",
				"· 按钮 data：", hit.Data, "\n",
				"· 用户：", ctx.CardOrNickName(hit.UID),
			))
		})

	// INTERACTION_CREATE 由基座转成 notice_type=interaction 的 notice 事件；
	// 按钮的 id/data 从基座取（ZeroBot 的 Event 结构放不下这些字段）。
	engine.OnNotice().SetBlock(false).Handle(func(ctx *zero.Ctx) {
		if ctx.Event.NoticeType != "interaction" {
			return
		}
		bot, ok := nb.BotOf(ctx.Event.SelfID)
		if !ok {
			return
		}
		hit, ok := nb.InteractionOf(ctx)
		if !ok {
			hit, ok = bot.LastInteraction(ctx.Event.GroupID)
		}
		if !ok {
			return
		}
		log.Printf("[btn] 收到按钮回调 id=%s button_id=%q data=%q user=%d group=%d",
			hit.ID, hit.ButtonID, hit.Data, hit.UID, hit.GID)
	})
}
