// Package manager 群管
package manager

import (
	"context"
	"math/rand"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	"github.com/FloatTech/floatbox/math"
	sql "github.com/FloatTech/sqlite"
	ctrl "github.com/FloatTech/zbpctrl"
	// 必须排在 control 之前：prio 的 init 先注入优先级表，否则 control 会
	// 报警「不在ab记录中」并把优先级设成 10。
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"

	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/textutil"
	"github.com/FloatTech/NanoBot/v2/plugin/guard"
	"github.com/FloatTech/NanoBot/v2/plugin/manager/timer"
)

const (
	hint = "====群管====\n" +
		"- 禁言@QQ 1分钟\n" +
		"- 解除禁言 @QQ\n" +
		"- 我要自闭 1分钟\n" +

		"- 踢出群聊@QQ\n" +
		"- 私聊转发 0000 XXX\n" +
		"- 在MM月dd日的hh点mm分时(用http://url)提醒大家XXX\n" +
		"- 在MM月[每周 | 周几]的hh点mm分时(用http://url)提醒大家XXX\n" +
		"- 取消在MM月dd日的hh点mm分的提醒\n" +
		"- 取消在MM月[每周 | 周几]的hh点mm分的提醒\n" +
		"- 在\"cron\"时(用[url])提醒大家[xxx]\n" +
		"- 取消在\"cron\"的提醒\n" +
		"- 列出所有提醒\n" +
		"- 翻牌\n" +
		"- 设置欢迎语XXX 可选添加 [{at}] [{nickname}] [{avatar}] [{uid}] [{gid}] [{groupname}]\n" +
		"- 测试欢迎语\n" +
		"- 设置告别辞 参数同设置欢迎语\n" +
		"- 测试告别辞\n" +
		"- 开启入群退群消息提示（群主/管理员；也可写 开启入群、退群消息提示）\n" +
		"- 关闭入群退群消息提示（群主/管理员；也可写 关闭入群、退群消息提示）\n" +
		"Tips: {at}艾特被欢迎者 {nickname}被欢迎者昵称 {avatar}被欢迎者头像（markdown 图片） {uid}被欢迎者ID {gid}当前群ID {groupname}群名\n" +
		"注：官方 API 没有 QQ 号，{uid}/{gid} 是 openid 映射后的内部 ID；欢迎语以 markdown 发送，@ 与头像才能正常显示"
)

var (
	// dbReady 表示数据库/时钟是否初始化成功；失败时相关指令直接提示，
	// 不能解引用 nil 的 db 或零值的 clock（clock.timers 为 nil map）。
	dbReady bool
	db      sql.Sqlite
	clock   timer.Clock
)

// needDB 在数据库/时钟未就绪时给用户一句提示并返回 false，
// 避免解引用 nil db 或零值 clock（clock.timers 是 nil map，会 panic）。
func needDB(ctx *zero.Ctx) bool {
	if dbReady {
		return true
	}
	ctx.SendChain(message.Text("群管功能暂时不可用（数据库未初始化），请稍后再试"))
	return false
}

func init() { // 插件主体
	// 需要先看到群里全部消息才能拿到被引用消息的真实 message_id。
	// 接入 guard 前置检查：未开启全量消息时统一提示，不让撤回逻辑误执行。
	guard.RequireRecvAll(`撤回\s*\[引用`)
	// 定时提醒到点属于主动推送：创建阶段先由 guard 统一检查群主动消息权限，
	// 不允许时直接提示开启指引并拦截，不再进入下方 handler。
	guard.RequireProactive(
		`^在(.{1,2})月(.{1,3}日|每?周.?)的(.{1,3})点(.{1,3})分时(用.+)?提醒大家(.*)`,
		`^在"(.*)"时(用.+)?提醒大家(.*)`,
		// 开启入群/退群提示后，欢迎语/告别辞只能靠主动消息发送；开启前先由 guard 检查。
		`^开启\s*入群[、/]?\s*退群\s*(消息)?提示$`,
	)

	engine := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault:  false,
		Brief:             "群管插件",
		Help:              hint,
		PrivateDataFolder: "manager",
	})

	// 数据库与时钟**同步**初始化：失败只禁用群管功能，绝不 panic
	// （原来在裸 goroutine 里 panic 会直接终止整个进程）。
	func() {
		defer func() {
			if r := recover(); r != nil {
				logrus.Errorf("[manager] 群管数据库初始化失败，相关功能已禁用: %v", r)
				dbReady = false
			}
		}()
		db = sql.New(engine.DataFolder() + "config.db")
		if err := db.Open(time.Hour); err != nil {
			logrus.Errorf("[manager] 打开 config.db 失败，群管功能已禁用: %v", err)
			dbReady = false
			return
		}
		clock = timer.NewClock(&db)
		for _, c := range []struct {
			name string
			v    interface{}
		}{
			{"welcome", &welcome{}},
			{"member", &member{}},
			{"farewell", &welcome{}},
			{"notice_setting", &noticeSetting{}},
		} {
			if err := db.Create(c.name, c.v); err != nil {
				logrus.Errorf("[manager] 建表 %s 失败，群管功能已禁用: %v", c.name, err)
				dbReady = false
				return
			}
		}
		dbReady = true
	}()

	// 踢出群聊
	engine.OnRegex(`^踢出群聊.*?(\d+)`, zero.OnlyGroup, zero.AdminPermission).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			uid := math.Str2Int64(ctx.State["regex_matched"].([]string)[1])
			nickname := displayName(ctx, uid)
			if nickname == "该成员" {
				nickname = strconv.FormatInt(uid, 10)
			}
			// 官方接口会失败（40103011 机器人开关没开 / 40103012 群主关了权限），
			// 只有拿到成功响应才说"被放逐"。
			rsp := ctx.CallAction("set_group_kick", zero.Params{
				"group_id":           ctx.Event.GroupID,
				"user_id":            uid,
				"reject_add_request": false,
			})
			if rsp.RetCode != 0 {
				ctx.SendChain(message.Reply(ctx.Event.MessageID),
					message.Text("踢出失败："+rsp.Wording+"（需要机器人是管理员，且群主允许「移除群成员」）"))
				return
			}
			ctx.SendChain(message.Text("残念~ " + nickname + " 被放逐"))
		})
		// 禁言
	engine.OnMessage(zero.NewPattern(nil).Text("^禁言").At().Text("(\\d+)\\s*(.*)").AsRule(), zero.OnlyGroup, zero.AdminPermission).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			parsed := ctx.State[zero.KeyPattern].([]zero.PatternParsed)
			duration := math.Str2Int64(parsed[2].Text()[1])
			switch parsed[2].Text()[2] {
			case "分钟":
				//
			case "小时":
				duration *= 60
			case "天":
				duration *= 60 * 24
			default:
				//
			}
			if duration >= 43200 {
				duration = 43199 // qq禁言最大时长为一个月
			}
			ctx.SetThisGroupBan(
				math.Str2Int64(parsed[1].At()), // 要禁言的人的qq
				duration*60,                    // 要禁言的时间（分钟）
			)
			ctx.SendChain(message.Text("小黑屋收留成功~"))
		})
	// 解除禁言
	engine.OnRegex(`^解除禁言.*?(\d+)`, zero.OnlyGroup, zero.AdminPermission).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			ctx.SetThisGroupBan(
				math.Str2Int64(ctx.State["regex_matched"].([]string)[1]), // 要解除禁言的人的qq
				0,
			)
			ctx.SendChain(message.Text("小黑屋释放成功~"))
		})
	// 自闭禁言
	engine.OnRegex(`^(我要自闭|禅定).*?(\d+)(.*)`, zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			duration := math.Str2Int64(ctx.State["regex_matched"].([]string)[2])
			switch ctx.State["regex_matched"].([]string)[3] {
			case "分钟", "min", "mins", "m":
				break
			case "小时", "hour", "hours", "h":
				duration *= 60
			case "天", "day", "days", "d":
				duration *= 60 * 24
			default:
				break
			}
			if duration >= 43200 {
				duration = 43199 // qq禁言最大时长为一个月
			}
			ctx.SetThisGroupBan(
				ctx.Event.UserID,
				duration*60, // 要自闭的时间（分钟）
			)
			ctx.SendChain(message.Text("那我就不手下留情了~"))
		})
	// 撤回
	// 群聊中直接回复消息结尾带上撤回（与上游 ZeroBot-Plugin 行为一致）
	engine.On("message", zero.OnlyGroup, zero.AdminPermission, func(ctx *zero.Ctx) bool {
		return isRecallReply(ctx)
	}).SetBlock(true).Handle(func(ctx *zero.Ctx) {
		q := quotedSegment(ctx)
		if q == nil {
			return
		}
		if q.Data["resolved"] != "1" {
			ctx.SendChain(message.Reply(ctx.Event.MessageID),
				message.Text("撤回失败：找不到被引用消息的 ID，请确认群已开启「接收所有消息」或该消息未被机器人看到。"))
			return
		}
		if ts, err := strconv.ParseInt(q.Data["time"], 10, 64); err == nil && ts > 0 &&
			time.Since(time.Unix(ts, 0)) > 2*time.Minute {
			ctx.SendChain(message.Reply(ctx.Event.MessageID),
				message.Text("撤回失败：已超出消息撤回时限（发送超过 2 分钟）"))
			return
		}
		mid, err := strconv.ParseInt(q.Data["id"], 10, 64)
		if err != nil {
			return
		}
		rsp := ctx.CallAction("delete_msg", zero.Params{"message_id": mid, "group_id": ctx.Event.GroupID})
		if rsp.RetCode != 0 {
			msg := rsp.Wording
			if msg == "" {
				msg = rsp.Message
			}
			ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("撤回失败："+msg))
		}
	})
	// 私聊转发
	engine.OnRegex(`^私聊转发.*?(\d+)\s(.*)`, zero.SuperUserPermission).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			// 对CQ码进行反转义
			content := ctx.State["regex_matched"].([]string)[2]
			content = strings.ReplaceAll(content, "&#91;", "[")
			content = strings.ReplaceAll(content, "&#93;", "]")
			ctx.SendPrivateMessage(
				math.Str2Int64(ctx.State["regex_matched"].([]string)[1]), // 需要发送的人的qq
				content, // 需要发送的信息
			)
			ctx.SendChain(message.Text("📧 --> " + ctx.State["regex_matched"].([]string)[1]))
		})
	// 定时提醒
	engine.OnRegex(`^在(.{1,2})月(.{1,3}日|每?周.?)的(.{1,3})点(.{1,3})分时(用.+)?提醒大家(.*)`, zero.AdminPermission, zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			if !needDB(ctx) {
				return
			}
			// 提醒是若干分钟后主动推送，需要群允许机器人主动消息；
			// 否则到点会静默失败（平台 40034105 / 40034027）。
			if !guard.ProactiveAllowed(ctx) {
				ctx.SendChain(message.Reply(ctx.Event.MessageID),
					message.Text("本群未允许机器人主动发消息，定时提醒到点将发不出去。\n"+
						"请群主在机器人资料页 → 设置 中打开「允许主动发送」后再设置提醒。"))
				return
			}
			dateStrs := ctx.State["regex_matched"].([]string)
			ts := timer.GetFilledTimer(dateStrs, ctx.Event.SelfID, ctx.Event.GroupID, false)
			if ts.En() {
				go clock.RegisterTimer(ts, true, false)
				ctx.SendChain(message.Text("记住了~"))
			} else {
				ctx.SendChain(message.Text("参数非法:" + ts.Alert))
			}
		})
	// 定时 cron 提醒
	engine.OnRegex(`^在"(.*)"时(用.+)?提醒大家(.*)`, zero.AdminPermission, zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			if !needDB(ctx) {
				return
			}
			// 提醒是若干分钟后主动推送，需要群允许机器人主动消息；
			// 否则到点会静默失败（平台 40034105 / 40034027）。
			if !guard.ProactiveAllowed(ctx) {
				ctx.SendChain(message.Reply(ctx.Event.MessageID),
					message.Text("本群未允许机器人主动发消息，定时提醒到点将发不出去。\n"+
						"请群主在机器人资料页 → 设置 中打开「允许主动发送」后再设置提醒。"))
				return
			}
			dateStrs := ctx.State["regex_matched"].([]string)
			var url, alert string
			switch len(dateStrs) {
			case 4:
				url = strings.TrimPrefix(dateStrs[2], "用")
				alert = dateStrs[3]
			case 3:
				alert = dateStrs[2]
			default:
				ctx.SendChain(message.Text("参数非法!"))
				return
			}
			logrus.Debugln("[manager] cron:", dateStrs[1])
			ts := timer.GetFilledCronTimer(dateStrs[1], alert, url, ctx.Event.SelfID, ctx.Event.GroupID)
			if clock.RegisterTimer(ts, true, false) {
				ctx.SendChain(message.Text("记住了~"))
			} else {
				ctx.SendChain(message.Text("参数非法:" + ts.Alert))
			}
		})
	// 取消定时
	engine.OnRegex(`^取消在(.{1,2})月(.{1,3}日|每?周.?)的(.{1,3})点(.{1,3})分的提醒`, zero.AdminPermission, zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			if !needDB(ctx) {
				return
			}
			dateStrs := ctx.State["regex_matched"].([]string)
			ts := timer.GetFilledTimer(dateStrs, ctx.Event.SelfID, ctx.Event.GroupID, true)
			ti := ts.GetTimerID()
			ok := clock.CancelTimer(ti)
			if ok {
				ctx.SendChain(message.Text("取消成功~"))
			} else {
				ctx.SendChain(message.Text("没有这个定时器哦~"))
			}
		})
	// 取消 cron 定时
	engine.OnRegex(`^取消在"(.*)"的提醒`, zero.AdminPermission, zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			if !needDB(ctx) {
				return
			}
			dateStrs := ctx.State["regex_matched"].([]string)
			ts := timer.Timer{Cron: dateStrs[1], GrpID: ctx.Event.GroupID}
			ti := ts.GetTimerID()
			ok := clock.CancelTimer(ti)
			if ok {
				ctx.SendChain(message.Text("取消成功~"))
			} else {
				ctx.SendChain(message.Text("没有这个定时器哦~"))
			}
		})
	// 列出本群所有定时
	engine.OnFullMatch("列出所有提醒", zero.AdminPermission, zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			if !needDB(ctx) {
				return
			}
			ctx.SendChain(message.Text(clock.ListTimers(ctx.Event.GroupID)))
		})
	// 随机点名
	engine.OnFullMatchGroup([]string{"翻牌"}, zero.OnlyGroup).SetBlock(true).Limit(ctxext.LimitByUser).
		Handle(func(ctx *zero.Ctx) {
			// 无缓存获取群员列表
			temp := ctx.GetThisGroupMemberListNoCache().Array()
			sort.SliceStable(temp, func(i, j int) bool {
				return temp[i].Get("last_sent_time").Int() < temp[j].Get("last_sent_time").Int()
			})
			if len(temp) == 0 {
				ctx.SendChain(message.Text("拿不到群成员列表（可能没有权限），稍后再试~"))
				return
			}
			temp = temp[math.Max(0, len(temp)-10):]
			if len(temp) == 0 {
				ctx.SendChain(message.Text("拿不到群成员列表（可能没有权限），稍后再试~"))
				return
			}
			who := temp[rand.Intn(len(temp))]
			if who.Get("user_id").Int() == ctx.Event.SelfID {
				ctx.SendChain(message.Text("幸运儿居然是我自己"))
				return
			}
			if who.Get("user_id").Int() == ctx.Event.UserID {
				ctx.SendChain(message.Text("哎呀，就是你自己了"))
				return
			}
			nick := who.Get("card").Str
			if nick == "" {
				nick = who.Get("nickname").Str
			}
			ctx.SendChain(
				message.Text(
					nick,
					" 就是你啦！",
				),
			)
		})
	// 开启/关闭入群、退群消息提示（群管理员/群主；超管也可）
	//
	// 默认开启（保持原有行为）。关闭后仅屏蔽 manager 的入群欢迎/退群告别提示，
	// 不影响入群验证等其他插件。开启命令依赖主动消息，已由 guard.RequireProactive
	// 在入口前置门控；关闭命令不需要主动消息权限，权限被关闭后仍可执行。
	engine.On("message", zero.OnlyGroup, zero.AdminPermission, joinLeaveNoticeRule).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			if !needDB(ctx) {
				return
			}
			m := joinLeaveNoticeRE.FindStringSubmatch(strings.TrimSpace(textutil.Plain(ctx)))
			if len(m) < 2 {
				return
			}
			enable := m[1] == "开启"
			if enable && !guard.ProactiveAllowed(ctx) {
				ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(
					"当前群未允许机器人主动发消息，入群/退群消息提示需要主动消息权限。\n"+
						"请群主在机器人资料页 → 设置 中打开「允许主动发送」后再试。"))
				return
			}
			if err := setJoinLeaveNotice(ctx.Event.GroupID, enable); err != nil {
				ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("设置入群退群消息提示失败："+err.Error()))
				return
			}
			if enable {
				ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(
					"已开启入群退群消息提示。\n新成员入群/成员退群时，将发送本群设置的欢迎语/告别辞（未设置时发送默认提示）。"))
			} else {
				ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(
					"已关闭入群退群消息提示。\n本群不再发送入群欢迎语和退群告别提示（不影响入群验证等其他功能）。"))
			}
		})

	// 入群欢迎
	//
	// 注意：GROUP_MEMBER_ADD 不支持 event_id 被动回复（平台 40034027），
	// 所以欢迎语只能走主动消息；本群没开主动消息时直接跳过，不刷错误日志。
	engine.OnNotice().SetBlock(false).
		Handle(func(ctx *zero.Ctx) {
			if !dbReady {
				return
			}
			if ctx.Event.NoticeType == "group_increase" && ctx.Event.SelfID != ctx.Event.UserID {
				if !needDB(ctx) {
					return
				}
				if !joinLeaveNoticeEnabled(ctx.Event.GroupID) {
					return
				}
				if !guard.ProactiveAllowed(ctx) {
					logrus.Debugln("[manager] 本群未允许主动消息，跳过入群欢迎语")
					return
				}
				var w welcome
				err := db.Find("welcome", &w, "WHERE gid = ?", ctx.Event.GroupID)
				if err == nil {
					sendWelcome(ctx, w.Msg)
				} else {
					ctx.SendChain(message.Text("欢迎~"))
				}
			}
		})
	// 退群提醒（同样是主动消息）
	engine.OnNotice().SetBlock(false).
		Handle(func(ctx *zero.Ctx) {
			if !dbReady {
				return
			}
			if ctx.Event.NoticeType == "group_decrease" {
				if !needDB(ctx) {
					return
				}
				if !joinLeaveNoticeEnabled(ctx.Event.GroupID) {
					return
				}
				if !guard.ProactiveAllowed(ctx) {
					logrus.Debugln("[manager] 本群未允许主动消息，跳过退群提醒")
					return
				}
				var w welcome
				err := db.Find("farewell", &w, "WHERE gid = ?", ctx.Event.GroupID)
				if err == nil {
					collectsend(ctx, nb.MarkdownSegment(welcomeMarkdown(ctx, w.Msg)))
				} else {
					userid := ctx.Event.UserID
					collectsend(ctx, message.Text(displayName(ctx, userid), "(", userid, ")", "离开了我们..."))
				}
			}
		})
	// 设置欢迎语
	engine.OnRegex(`^设置欢迎语([\s\S]*)$`, zero.OnlyGroup, zero.AdminPermission).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			if !needDB(ctx) {
				return
			}
			welcomestring := ctx.State["regex_matched"].([]string)[1]
			welcomestring = message.UnescapeCQCodeText(welcomestring)
			w := &welcome{
				GrpID: ctx.Event.GroupID,
				Msg:   welcomestring,
			}
			err := db.Insert("welcome", w)
			if err == nil {
				ctx.SendChain(message.Text("记住啦!"))
			} else {
				ctx.SendChain(message.Text("出错啦: ", err))
			}
		})
	// 测试欢迎语
	engine.OnFullMatch("测试欢迎语", zero.OnlyGroup, zero.AdminPermission).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			if !needDB(ctx) {
				return
			}
			var w welcome
			err := db.Find("welcome", &w, "WHERE gid = ?", ctx.Event.GroupID)
			if err == nil {
				sendWelcome(ctx, w.Msg)
			} else {
				ctx.SendChain(message.Text("欢迎~"))
			}
		})
	// 设置告别辞
	engine.OnRegex(`^设置告别辞([\s\S]*)$`, zero.OnlyGroup, zero.AdminPermission).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			if !needDB(ctx) {
				return
			}
			farewellstring := ctx.State["regex_matched"].([]string)[1]
			farewellstring = message.UnescapeCQCodeText(farewellstring)
			w := &welcome{
				GrpID: ctx.Event.GroupID,
				Msg:   farewellstring,
			}
			err := db.Insert("farewell", w)
			if err == nil {
				ctx.SendChain(message.Text("记住啦!"))
			} else {
				ctx.SendChain(message.Text("出错啦: ", err))
			}
		})
	// 测试告别辞
	engine.OnFullMatch("测试告别辞", zero.OnlyGroup, zero.AdminPermission).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			if !needDB(ctx) {
				return
			}
			var w welcome
			err := db.Find("farewell", &w, "WHERE gid = ?", ctx.Event.GroupID)
			if err == nil {
				sendWelcome(ctx, w.Msg)
			} else {
				userid := ctx.Event.UserID
				ctx.SendChain(message.Text(ctx.CardOrNickName(userid), "(", userid, ")", "离开了我们..."))
			}
		})
}

// joinLeaveNoticeRE 匹配开启/关闭入群、退群消息提示指令，兼容是否带顿号/斜杠、
// 以及“消息”二字可省略的写法。输入应为 textutil.Plain 后的纯文本。
var joinLeaveNoticeRE = regexp.MustCompile(`^(开启|关闭)\s*入群[、/]?\s*退群\s*(消息)?提示$`)

func joinLeaveNoticeRule(ctx *zero.Ctx) bool {
	return joinLeaveNoticeRE.MatchString(strings.TrimSpace(textutil.Plain(ctx)))
}

// noticeSetting 保存每个群的入群/退群消息提示开关；没有记录时默认开启，
// 以保持本插件原有行为。
type noticeSetting struct {
	GrpID   int64 `db:"gid"`
	Enabled int   `db:"enabled"`
}

// joinLeaveNoticeEnabled 返回某群是否开启入群/退群消息提示（默认 true）。
func joinLeaveNoticeEnabled(gid int64) bool {
	var st noticeSetting
	if err := db.Find("notice_setting", &st, "WHERE gid = ?", gid); err != nil {
		return true
	}
	return st.Enabled != 0
}

// setJoinLeaveNotice 写入某群的入群/退群消息提示开关。
func setJoinLeaveNotice(gid int64, enabled bool) error {
	val := 0
	if enabled {
		val = 1
	}
	res, err := db.Exec("UPDATE notice_setting SET enabled = ? WHERE gid = ?", val, gid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	return db.Insert("notice_setting", &noticeSetting{GrpID: gid, Enabled: val})
}

// welcomeMarkdown 把欢迎语/告别辞模板渲染成 **markdown 正文**。
//
// 官方文本消息（msg_type=0）不支持 @成员 和图片；上游那套 `[CQ:at]` /
// `[CQ:image]` 在官方 API 下只会被当成纯文本（于是显示成
// "欢迎<@openid>" 以及一张占位企鹅图）。所以这里改成 markdown：
//
//	{at}        → <qqbot-at-user id="member_openid" />
//	{avatar}    → ![avatar](头像URL)
//	{nickname}  → 群名片/昵称
//	{uid}       → 用户 IID（官方 API 没有 QQ 号）
//	{gid}       → 群 IID
//	{groupname} → 群名（拿不到就留空）
//
// displayName 取成员显示名，永不返回空串。
//
// 顺序：事件缓存/平台接口（bot.MemberNickname）→ ZeroBot 成员信息 → 兜底"该成员"。
// 退群事件本身不带昵称，从没发过言的人只能靠主动查接口；查不到也不能让
// {nickname} 渲染成空白。
func displayName(ctx *zero.Ctx, uid int64) string {
	if bot, ok := nb.BotOf(ctx.Event.SelfID); ok {
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		n := bot.MemberNickname(c, ctx.Event.GroupID, uid)
		cancel()
		if n != "" {
			return n
		}
		// 平台接口不可用时再用 ZeroBot 的成员信息（内部也是查接口/缓存）
		if n := ctx.CardOrNickName(uid); n != "" {
			return n
		}
	}
	if ctx.Event.Sender != nil && uid == ctx.Event.UserID && ctx.Event.Sender.NickName != "" {
		return ctx.Event.Sender.NickName
	}
	return "该成员"
}

func welcomeMarkdown(ctx *zero.Ctx, tpl string) string {
	uid := ctx.Event.UserID

	at := nb.MarkdownAt(ctx, uid)
	avatar := ""
	if bot, ok := nb.BotOf(ctx.Event.SelfID); ok {
		if u := bot.AvatarOf(uid); u != "" {
			avatar = nb.MarkdownImage("avatar", u, 160, 160)
		}
	}
	nickname := displayName(ctx, uid)
	gid := strconv.FormatInt(ctx.Event.GroupID, 10)
	// 群名要查接口：没有机器人实例时别去调（会空指针），留空即可
	groupname := ""
	if _, ok := nb.BotOf(ctx.Event.SelfID); ok {
		groupname = ctx.GetThisGroupInfo(true).Name
	}

	out := strings.ReplaceAll(tpl, "{at}", at)
	out = strings.ReplaceAll(out, "{avatar}", avatar)
	out = strings.ReplaceAll(out, "{nickname}", nickname)
	out = strings.ReplaceAll(out, "{uid}", strconv.FormatInt(uid, 10))
	out = strings.ReplaceAll(out, "{gid}", gid)
	out = strings.ReplaceAll(out, "{groupname}", groupname)
	// {qq} 是上游写法，官方没有 QQ 号，退化成 IID
	out = strings.ReplaceAll(out, "{qq}", strconv.FormatInt(uid, 10))
	return strings.TrimSpace(out)
}

// sendWelcome 渲染并发送欢迎语/告别辞（markdown，主动消息）。
func sendWelcome(ctx *zero.Ctx, tpl string) {
	text := welcomeMarkdown(ctx, tpl)
	if text == "" {
		return
	}
	ctx.SendGroupMessage(ctx.Event.GroupID, nb.MarkdownSegment(text))
}

// 主动消息能力检查统一走 guard.ProactiveAllowed（缓存优先，再问 bot_state）。
// 定时提醒创建由 guard.RequireProactive 在入口前置门控；真实入群欢迎/退群提醒
// 属于事件驱动发送，在 handler 内调用 guard.ProactiveAllowed 判断后跳过或发送。

// quotedSegment 返回基座追加的结构化引用段（引用解析结果）。
func quotedSegment(ctx *zero.Ctx) *message.Segment {
	for i := range ctx.Event.Message {
		if ctx.Event.Message[i].Type == "quoted" {
			return &ctx.Event.Message[i]
		}
	}
	return nil
}

// isRecallReply: 带引用、且用户正文（排除追加的引用摘要）以「撤回」结尾。
func isRecallReply(ctx *zero.Ctx) bool {
	if quotedSegment(ctx) == nil {
		return false
	}
	var text strings.Builder
	for _, seg := range ctx.Event.Message {
		if seg.Type != "text" || seg.Data["quote_summary"] == "1" {
			continue
		}
		text.WriteString(seg.Data["text"])
	}
	return strings.HasSuffix(strings.TrimSpace(text.String()), "撤回")
}
