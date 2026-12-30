// Package cpstory cp 短打，移植自 ZeroBot-Plugin/plugin/cpstory。
//
// 与上游的差异：
//   - 「组cp@A@B」改成读 at 段：官方协议里 @ 是 <qqbot-at-user>，事件层解析成
//     at 段，正文里没有 QQ 号，上游那个 ^组cp.*?(\d+) 永远匹配不到；
//   - 修掉上游两处小错：磕cp 的 <> 替换把"受"换成了"攻"、报错时把 messageID
//     当正文发出去；
//   - 故事库仍从镜像懒加载 cp.db（GetLazyData 本地命中就不联网）。
package cpstory

import (
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sirupsen/logrus"

	fcext "github.com/FloatTech/floatbox/ctxext"
	sql "github.com/FloatTech/sqlite"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	"github.com/FloatTech/NanoBot/v2/internal/textutil"
	"github.com/FloatTech/NanoBot/v2/plugin/guard"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
)

var db sql.Sqlite

// cpstory 是一条故事模板：<攻>/<受> 是占位符。
type cpstory struct {
	ID    int64  `db:"id"`
	Gong  string `db:"gong"`
	Shou  string `db:"shou"`
	Story string `db:"story"`
}

func getRandomCpStory() (cs cpstory) {
	_ = db.Pick("cp_story", &cs)
	return
}

func init() {
	// 需要「接收所有消息」才能用：正文里 @ 的是别人，没开时消息根本到不了机器人。
	guard.RequireRecvAll(`^组cp(?:$|[\s　]|\[CQ:)`)

	engine := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "cp短打",
		Help:             "- 组cp @某人 @某人\n- 磕cp 名字1 名字2\n",
		PublicDataFolder: "CpStory",
	})

	getdb := fcext.DoOnceOnSuccess(func(ctx *zero.Ctx) bool {
		db = sql.New(engine.DataFolder() + "cp.db")
		// 镜像/本地已有 cp.db 就直接用
		_, _ = engine.GetLazyData("cp.db", true)
		if err := db.Open(time.Hour); err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return false
		}
		if err := db.Create("cp_story", &cpstory{}); err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return false
		}
		n, err := db.Count("cp_story")
		if err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return false
		}
		if n == 0 {
			ctx.SendChain(message.Text("故事库是空的，cp.db 可能没下载成功"))
			return false
		}
		logrus.Printf("[cpstory] 读取 %d 条故事", n)
		return true
	})

	// 组cp：优先读 at 段（@甲 @乙），退而读正文里的两个名字（组cp 甲 乙）。
	//
	// 官方协议下，群消息只有"@机器人"或"开了接收所有消息"才会送到机器人；
	// 所以普通群里的正确用法是「@机器人 组cp @甲 @乙」，这里两个都支持。
	engine.On("message", isGroupCpCommand, zero.OnlyGroup, getdb).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			var gong, shou string
			if ids := atIDs(ctx); len(ids) >= 2 {
				gong = nameOf(ctx, ids[0])
				shou = nameOf(ctx, ids[1])
			} else {
				args := strings.Fields(cpArgs(ctx, "组cp"))
				if len(args) >= 2 {
					gong, shou = args[0], args[1]
				}
			}
			if gong == "" || shou == "" {
				ctx.SendChain(message.Reply(ctx.Event.MessageID),
					message.Text("组cp 需要两个人：`@机器人 组cp @甲 @乙`\n"+
						"（本群没开「接收所有消息」时，指令前要先 @机器人；也可以直接写名字：组cp 甲 乙）"))
				return
			}
			ctx.SendChain(message.Text(fillStory(getRandomCpStory(), gong, shou)))
		})

	// 磕cp 名字1 名字2：关键字后必须是结尾或空白，避免“磕cp是什么意思”等普通聊天误触发。
	engine.On("message", isKeCpCommand, getdb).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			params := strings.Fields(cpArgs(ctx, "磕cp"))
			if len(params) < 2 {
				ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("请用空格分开两个人名，例如：磕cp 雪乃 大老师"))
				return
			}
			ctx.SendChain(message.Text(fillStory(getRandomCpStory(), params[0], params[1])))
		})
}

// cpArgs 返回指令关键字后的纯文本参数（忽略 @ 段；调用方保证关键字已匹配）。
func cpArgs(ctx *zero.Ctx, keyword string) string {
	plain := strings.TrimSpace(textutil.Plain(ctx))
	return strings.TrimSpace(strings.TrimPrefix(plain, keyword))
}

// isGroupCpCommand 接受「组cp」完整指令、后跟空白/参数，或紧跟 at 段。
// textutil.Plain 会忽略 at 段，所以「组cp@甲@乙」的纯文本就是「组cp」，能正常匹配；
// 而“组cp是什么意思”这种紧接汉字的普通聊天不匹配。
func isGroupCpCommand(ctx *zero.Ctx) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	plain := strings.TrimSpace(textutil.Plain(ctx))
	if !strings.HasPrefix(plain, "组cp") {
		return false
	}
	rest := strings.TrimPrefix(plain, "组cp")
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return unicode.IsSpace(r)
}

// isKeCpCommand 只接受「磕cp」或「磕cp + 空白 + 参数」；
// 防止“磕cp是什么意思”这种普通句子被 OnPrefix 当成指令。
func isKeCpCommand(ctx *zero.Ctx) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	plain := strings.TrimSpace(textutil.Plain(ctx))
	if !strings.HasPrefix(plain, "磕cp") {
		return false
	}
	rest := strings.TrimPrefix(plain, "磕cp")
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return unicode.IsSpace(r)
}

// nameOf 取昵称；机器人没见过这个人时回落成"某人"，
// 否则 CardOrNickName 返回空串，会把整个指令判成"没给名字"。
func nameOf(ctx *zero.Ctx, id int64) string {
	if n := strings.TrimSpace(ctx.CardOrNickName(id)); n != "" {
		return n
	}
	return "某人"
}

// atIDs 取出消息里的 at 段（跳过机器人自己）。
func atIDs(ctx *zero.Ctx) []int64 {
	out := make([]int64, 0, 2)
	for _, seg := range ctx.Event.Message {
		if seg.Type != "at" {
			continue
		}
		id, err := strconv.ParseInt(seg.Data["qq"], 10, 64)
		if err != nil || id == 0 || id == ctx.Event.SelfID {
			continue
		}
		out = append(out, id)
	}
	return out
}

// fillStory 把故事模板里的占位符换成两个人的名字。
func fillStory(cs cpstory, gong, shou string) string {
	text := strings.ReplaceAll(cs.Story, "<攻>", gong)
	text = strings.ReplaceAll(text, "<受>", shou)
	if cs.Gong != "" {
		text = strings.ReplaceAll(text, cs.Gong, gong)
	}
	if cs.Shou != "" {
		text = strings.ReplaceAll(text, cs.Shou, shou)
	}
	return text
}
