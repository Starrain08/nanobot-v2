// Package funny 冷笑话 / 夸夸，数据来自 zbpdata/Funny。
//
// 移植自 ZeroBot-Plugin：数据改走基座 zbpdata，其余逻辑保持一致。
package funny

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sirupsen/logrus"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	"github.com/FloatTech/NanoBot/v2/internal/textutil"
	nbdata "github.com/FloatTech/NanoBot/v2/internal/zbpdata"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	fcext "github.com/FloatTech/floatbox/ctxext"
	sql "github.com/FloatTech/sqlite"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
)

type joke struct {
	ID   uint32 `db:"id"`
	Text string `db:"text"`
}

// isFunnyCommand 只接受「讲个笑话/夸夸」本身，或关键字后跟空白再接目标/人名；
// 防止“讲个笑话吗”“夸夸群是什么”这类普通聊天误触发。
func isFunnyCommand(ctx *zero.Ctx) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	plain := strings.TrimSpace(textutil.Plain(ctx))
	for _, word := range []string{"讲个笑话", "夸夸"} {
		if plain == word {
			return true
		}
		if strings.HasPrefix(plain, word) {
			rest := strings.TrimPrefix(plain, word)
			r, _ := utf8.DecodeRuneInString(rest)
			if unicode.IsSpace(r) {
				return true
			}
		}
	}
	return false
}

var db sql.Sqlite

func init() {
	en := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "讲个笑话",
		Help:             "- 讲个笑话[@xxx|qq号|人名] | 夸夸[@xxx|qq号|人名] ",
		PublicDataFolder: "Funny",
	})

	en.On("message", func(ctx *zero.Ctx) bool { return isFunnyCommand(ctx) }, fcext.DoOnceOnSuccess(func(ctx *zero.Ctx) bool {
		db = sql.New(en.DataFolder() + "jokes.db")
		if _, err := nbdata.Get("data", nbdata.RepoData, "Funny/jokes.db", "Funny/jokes.db"); err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return false
		}
		if err := db.Open(time.Hour); err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return false
		}
		if err := db.Create("jokes", &joke{}); err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return false
		}
		c, err := db.Count("jokes")
		if err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return false
		}
		logrus.Infoln("[funny]加载", c, "个笑话")
		return true
	})).SetBlock(true).Limit(ctxext.LimitByUser).Handle(func(ctx *zero.Ctx) {
		name := ctx.NickName()
		var j joke
		if err := db.Pick("jokes", &j); err != nil {
			ctx.SendChain(message.Text("ERROR: ", err))
			return
		}
		ctx.SendChain(message.Text(strings.ReplaceAll(j.Text, "%name", name)))
	})
}
