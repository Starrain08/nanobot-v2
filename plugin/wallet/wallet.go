// Package wallet 钱包
package wallet

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/FloatTech/AnimeAPI/wallet"
	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/textutil"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	"github.com/FloatTech/floatbox/binary"
	"github.com/FloatTech/floatbox/file"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
	"github.com/FloatTech/zbputils/img/text"
	"github.com/golang/freetype"
	"github.com/sirupsen/logrus"
	"github.com/wcharczuk/go-chart/v2"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

// replyTo 让钱包的回复 @ 指令触发者。
//
// 群里多人同时查钱包/转账时，光看一段余额文本分不清在回谁，所以每条回复都
// 带上 @；@ 的是"谁发的指令"，而不是消息里提到的那个人。
// markdown 才能渲染真 @，见 nb.MarkdownReplyTo。
// targetOf 取消息里被 @ 的人，跳过 @机器人自己。
//
// 上游用固定下标 Message[1] 找 at，但群里 @ 机器人触发时 index 0 就是机器人
// 自己，下标会错位；这里改成扫描所有 at 段。
func targetOf(ctx *zero.Ctx) int64 {
	for _, seg := range ctx.Event.Message {
		if seg.Type != "at" {
			continue
		}
		id, err := strconv.ParseInt(seg.Data["qq"], 10, 64)
		if err != nil || id == ctx.Event.SelfID {
			continue
		}
		return id
	}
	return 0
}

// walletTextAfter 返回纯文本中指令关键字之后的部分（忽略 @ 段）。
func walletTextAfter(ctx *zero.Ctx, keyword string) (string, bool) {
	if ctx == nil || ctx.Event == nil {
		return "", false
	}
	plain := strings.TrimSpace(textutil.Plain(ctx))
	if !strings.HasPrefix(plain, keyword) {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(plain, keyword)), true
}

// isWalletBalanceCommand 只接受完整指令“查看钱包余额”或“查看我的钱包”（可带 @xxx）。
func isWalletBalanceCommand(ctx *zero.Ctx) bool {
	plain := strings.TrimSpace(textutil.Plain(ctx))
	return plain == "查看钱包余额" || plain == "查看我的钱包"
}

// isWalletAmountCommand 要求关键字后紧跟金额数字（允许 + 或 -），避开
// “钱包转账什么时候到账”“管理钱包余额怎么算”等普通聊天；也允许通过 @ 指定目标。
func isWalletAmountCommand(keyword string) zero.Rule {
	return func(ctx *zero.Ctx) bool {
		rest, ok := walletTextAfter(ctx, keyword)
		if !ok {
			return false
		}
		rest = strings.TrimSpace(rest)
		if rest != "" {
			r := rest[0]
			if r == '+' || r == '-' || (r >= '0' && r <= '9') {
				return true
			}
		}
		// 只 @ 了某人但暂未写金额：仍算指令调用，由 handler 给出金额异常提示。
		return rest == "" && targetOf(ctx) != 0
	}
}

func replyTo(ctx *zero.Ctx, a ...interface{}) {
	ctx.SendChain(message.Reply(ctx.Event.MessageID),
		nb.MarkdownReplyTo(ctx, ctx.Event.UserID, fmt.Sprint(a...)))
}

func init() {
	en := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "钱包",
		Help: "- 查看钱包排名\n" +
			"- 设置硬币名称XX\n" +
			"- 管理钱包余额[+金额|-金额][@xxx]\n" +
			"- 查看我的钱包|查看钱包余额[@xxx]\n" +
			"- 钱包转账[金额][@xxx]\n" +
			"注：仅超级用户能“管理钱包余额”\n",
		PrivateDataFolder: "wallet",
	})
	cachePath := en.DataFolder() + "cache/"
	coinNameFile := en.DataFolder() + "coin_name.txt"
	go func() {
		_ = os.RemoveAll(cachePath)
		err := os.MkdirAll(cachePath, 0755)
		if err != nil {
			// 裸 goroutine 里的 panic 会直接终止整个进程（ZeroBot 的 recover
			// 覆盖不到）：缓存目录建不出来只影响绘图，不能让机器人陪葬。
			logrus.Errorf("[wallet] 创建缓存目录失败，钱包绘图暂不可用: %v", err)
			return
		}
		// 更改硬币名称
		coinName := "ATRI币" // 旧版本数据/读取失败时的默认值
		if file.IsExist(coinNameFile) {
			content, err := os.ReadFile(coinNameFile)
			if err != nil {
				logrus.Warnf("[wallet] 读取货币名称失败，沿用 %q: %v", coinName, err)
			} else {
				coinName = binary.BytesToString(content)
			}
		}
		wallet.SetWalletName(coinName)
	}()

	en.OnFullMatch("查看钱包排名", zero.OnlyGroup).Limit(ctxext.LimitByGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			gid := strconv.FormatInt(ctx.Event.GroupID, 10)
			today := time.Now().Format("20060102")
			drawedFile := cachePath + gid + today + "walletRank.png"
			if file.IsExist(drawedFile) {
				ctx.SendChain(message.Image("file:///" + file.BOTPATH + "/" + drawedFile))
				return
			}
			// 无缓存获取群员列表
			temp := ctx.GetThisGroupMemberListNoCache().Array()
			usergroup := make([]int64, len(temp))
			for i, info := range temp {
				usergroup[i] = info.Get("user_id").Int()
			}
			// 获取钱包信息
			st, err := wallet.GetGroupWalletOf(true, usergroup...)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			if len(st) == 0 {
				ctx.SendChain(message.Text("ERROR: 当前没人获取过", wallet.GetWalletName()))
				return
			} else if len(st) > 10 {
				st = st[:10]
			}
			_, err = file.GetLazyData(text.FontFile, control.Md5File, true)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			b, err := os.ReadFile(text.FontFile)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			font, err := freetype.ParseFont(b)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			f, err := os.Create(drawedFile)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			var bars []chart.Value
			for _, v := range st {
				if v.Money != 0 {
					bars = append(bars, chart.Value{
						Label: ctx.CardOrNickName(v.UID),
						Value: float64(v.Money),
					})
				}
			}
			err = chart.BarChart{
				Font:  font,
				Title: wallet.GetWalletName() + "排名(1天只刷新1次)",
				Background: chart.Style{
					Padding: chart.Box{
						Top: 40,
					},
				},
				YAxis: chart.YAxis{
					Range: &chart.ContinuousRange{
						Min: 0,
						Max: math.Ceil(bars[0].Value/10) * 10,
					},
				},
				Height:   500,
				BarWidth: 50,
				Bars:     bars,
			}.Render(chart.PNG, f)
			_ = f.Close()
			if err != nil {
				_ = os.Remove(drawedFile)
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			ctx.SendChain(message.Image("file:///" + file.BOTPATH + "/" + drawedFile))
		})
	en.OnPrefix("设置硬币名称", zero.OnlyToMe, zero.SuperUserPermission).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			coinName := strings.TrimSpace(ctx.State["args"].(string))
			err := os.WriteFile(coinNameFile, binary.StringToBytes(coinName), 0644)
			if err != nil {
				ctx.SendChain(message.Text("ERROR: ", err))
				return
			}
			wallet.SetWalletName(coinName)
			ctx.SendChain(message.Text("记住啦~"))
		})

	en.On("message", zero.SuperUserPermission, isWalletAmountCommand("管理钱包余额")).SetBlock(true).Limit(ctxext.LimitByGroup).
		Handle(func(ctx *zero.Ctx) {
			param, _ := walletTextAfter(ctx, "管理钱包余额")

			// 捕获修改的金额
			re := regexp.MustCompile(`^[+-]?\d+$`)
			amount, err := strconv.Atoi(re.FindString(param))
			if err != nil {
				replyTo(ctx, "输入的金额异常")
				return
			}

			// 捕获用户QQ号，只支持@事件；没 @ 别人就改自己的
			target := targetOf(ctx)
			if target == 0 {
				target = ctx.Event.UserID
			}
			uidStr := strconv.FormatInt(target, 10)

			uidInt, err := strconv.ParseInt(uidStr, 10, 64)
			if err != nil {
				replyTo(ctx, "QQ号处理失败")
				return
			}
			if amount+wallet.GetWalletOf(uidInt) < 0 {
				replyTo(ctx, "管理失败：对方钱包余额不足，扣款失败")
				return
			}
			err = wallet.InsertWalletOf(uidInt, amount)
			if err != nil {
				replyTo(ctx, "管理失败，钱包坏掉了: ", err)
				return
			}
			replyTo(ctx, "钱包余额修改成功，已修改用户: ", uidStr, " 的钱包，修改金额为：", amount)
		})

	// 保留用户习惯,兼容旧语法“查看我的钱包”；只匹配完整指令（可带 @xxx，Plain 忽略 at 段），
	// 不再让“查看我的钱包余额”等普通聊天误触发。
	en.On("message", isWalletBalanceCommand).SetBlock(true).Limit(ctxext.LimitByGroup).
		Handle(func(ctx *zero.Ctx) {
			var uidStr string
			if target := targetOf(ctx); target != 0 {
				uidStr = strconv.FormatInt(target, 10)
			} else {
				uidStr = strconv.FormatInt(ctx.Event.UserID, 10)
			}
			uidInt, err := strconv.ParseInt(uidStr, 10, 64)
			if err != nil {
				replyTo(ctx, "QQ号处理失败")
				return
			}
			money := wallet.GetWalletOf(uidInt)
			replyTo(ctx, "QQ号：", uidStr, "（", ctx.CardOrNickName(uidInt), "）的钱包有 ", money, wallet.GetWalletName())
		})

	en.On("message", zero.OnlyGroup, isWalletAmountCommand("钱包转账")).SetBlock(true).Limit(ctxext.LimitByGroup).
		Handle(func(ctx *zero.Ctx) {
			param, _ := walletTextAfter(ctx, "钱包转账")

			// 捕获修改的金额,amount扣款金额恒正（要注意符号）
			re := regexp.MustCompile(`^[+]?\d+$`)
			amount, err := strconv.Atoi(re.FindString(param))
			if err != nil || amount <= 0 {
				replyTo(ctx, "输入额异常，请检查金额或at是否正常")
				return
			}

			// 捕获收款方，只支持@事件
			target := targetOf(ctx)
			if target == 0 {
				replyTo(ctx, "获取被转方信息失败")
				return
			}
			uidStr := strconv.FormatInt(target, 10)

			uidInt, err := strconv.ParseInt(uidStr, 10, 64)
			if err != nil {
				replyTo(ctx, "QQ号处理失败")
				return
			}

			// 开始转账流程
			if amount > wallet.GetWalletOf(ctx.Event.UserID) {
				replyTo(ctx, "钱包余额不足，转账失败")
				return
			}

			err = wallet.InsertWalletOf(ctx.Event.UserID, -amount)
			if err != nil {
				replyTo(ctx, "转账失败，扣款异常: ", err)
				return
			}

			err = wallet.InsertWalletOf(uidInt, amount)
			if err != nil {
				replyTo(ctx, "转账失败，转账时银行被打劫: ", err)
				return
			}
			replyTo(ctx, "转账成功：成功给 ", ctx.CardOrNickName(uidInt), " 转账 ", amount, wallet.GetWalletName())
		})
}
