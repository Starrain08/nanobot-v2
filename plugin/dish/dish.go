// Package dish 程序员做饭指南，数据来自 Anduin2017/HowToCook（zbpdata/Dish）。
//
// 移植自 ZeroBot-Plugin：逻辑不变；数据改为走基座的 zbpdata（本地缓存 + 多镜像竞速）。
package dish

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sirupsen/logrus"

	"github.com/FloatTech/NanoBot/v2/internal/textutil"
	nbdata "github.com/FloatTech/NanoBot/v2/internal/zbpdata"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	sql "github.com/FloatTech/sqlite"
	ctrl "github.com/FloatTech/zbpctrl"
	zero "github.com/wdvxdr1123/ZeroBot"

	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
	"github.com/wdvxdr1123/ZeroBot/message"
)

type dish struct {
	ID        uint32 `db:"id"`
	Name      string `db:"name"`
	Materials string `db:"materials"`
	Steps     string `db:"steps"`
}

var (
	db          sql.Sqlite
	initialized = false
)

// dishNoSpaceSeparator 判断指令关键字后是否直接紧跟菜名（没有空白分隔）。
// 用于区分“怎么做红烧肉”这类无空格命令与“怎么做人”这类普通聊天。
func dishNoSpaceSeparator(ctx *zero.Ctx) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	plain := strings.TrimSpace(textutil.Plain(ctx))
	for _, kw := range []string{"怎么做", "烹饪"} {
		if !strings.HasPrefix(plain, kw) {
			continue
		}
		rest := strings.TrimPrefix(plain, kw)
		if rest == "" {
			return false
		}
		r, _ := utf8.DecodeRuneInString(rest)
		return !unicode.IsSpace(r)
	}
	return false
}

func init() {
	en := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "程序员做饭指南",
		Help:             "-怎么做[xxx]|烹饪[xxx]|随机菜谱|随便做点菜",
		PublicDataFolder: "Dish",
	})

	db = sql.New(en.DataFolder() + "dishes.db")
	if _, err := nbdata.Get("data", nbdata.RepoData, "Dish/dishes.db", "Dish/dishes.db"); err != nil {
		logrus.Warnln("[dish]获取菜谱数据库文件失败")
	} else if err = db.Open(time.Hour); err != nil {
		logrus.Warnln("[dish]连接菜谱数据库失败")
	} else if err = db.Create("dish", &dish{}); err != nil {
		logrus.Warnln("[dish]同步菜谱数据表失败")
	} else if count, err := db.Count("dish"); err != nil {
		logrus.Warnln("[dish]统计菜谱数据失败")
	} else {
		logrus.Infoln("[dish]加载", count, "条菜谱")
		initialized = true
	}

	en.OnPrefixGroup([]string{"怎么做", "烹饪"}).SetBlock(true).Limit(ctxext.LimitByUser).Handle(func(ctx *zero.Ctx) {
		// 兼容无空格菜名（怎么做红烧肉），但未知菜名且关键字后没有空白分隔的
		// 普通句子（“怎么做人”“烹饪是一门艺术”）不能回“本店没有……”。
		noSpace := dishNoSpaceSeparator(ctx)
		if !initialized {
			if !noSpace {
				ctx.SendChain(message.Text("客官，本店暂未开业"))
			}
			return
		}
		name := ctx.CardOrNickName(ctx.Event.UserID)
		dishName := ctx.State["args"].(string)
		if dishName == "" {
			return
		}
		if strings.ContainsAny(dishName, "'\"\\;") {
			return
		}
		var d dish
		query, arg := "WHERE name LIKE ?", "%"+dishName+"%"
		if noSpace {
			// 无空格连写只接受精确菜名（怎么做红烧肉）；避免“怎么做人”模糊命中含“人”的菜。
			query, arg = "WHERE name = ?", dishName
		}
		if err := db.Find("dish", &d, query, arg); err != nil {
			if noSpace {
				return // 普通聊天，静默忽略
			}
			ctx.SendChain(message.Text("客官，本店没有" + dishName))
			return
		}
		ctx.SendChain(message.Text(
			"已为客官", name, "找到", d.Name, "的做法辣！\n",
			"原材料：", d.Materials, "\n",
			"步骤：", d.Steps,
		))
	})

	en.OnFullMatchGroup([]string{"随机菜谱", "随便做点菜"}).SetBlock(true).Limit(ctxext.LimitByUser).Handle(func(ctx *zero.Ctx) {
		if !initialized {
			ctx.SendChain(message.Text("客官，本店暂未开业"))
			return
		}
		name := ctx.CardOrNickName(ctx.Event.UserID)
		var d dish
		if err := db.Pick("dish", &d); err != nil {
			ctx.SendChain(message.Text("小店好像出错了，暂时端不出菜来惹"))
			logrus.Warnln("[dish]随机菜谱请求出错：" + err.Error())
			return
		}
		ctx.SendChain(message.Text(
			"已为客官", name, "送上", d.Name, "的做法：\n",
			"原材料：", d.Materials, "\n",
			"步骤：", d.Steps,
		))
	})
}
