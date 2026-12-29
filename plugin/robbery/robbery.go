// Package robbery 打劫群友，改编自 ZeroBot-Plugin/plugin/robbery。
//
// 与上游的差异只有两处：
//
//  1. 目标解析用 at 段（官方 API 的 @ 是 <qqbot-at-user id="openid"/>，
//     上游匹配的 [CQ:at,qq=数字] 在官方协议里永远不会出现）；
//  2. 不再用 sql.Sqlite 的 Create 反复建表，改成首次打开时建一次。
package robbery

import (
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/FloatTech/AnimeAPI/wallet"
	fcext "github.com/FloatTech/floatbox/ctxext"
	"github.com/FloatTech/floatbox/math"
	sql "github.com/FloatTech/sqlite"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/plugin/guard"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
)

type robberyRepo struct {
	sync.RWMutex
	db sql.Sqlite
}

type robberyRecord struct {
	UserID   int64  `db:"user_id"`   // 劫匪
	VictimID int64  `db:"victim_id"` // 受害者
	Time     string `db:"time"`      // 时间
}

func init() {
	// 需要「接收所有消息」才能用：正文里 @ 的是别人，没开时消息根本到不了机器人。
	// 只匹配真正的打劫指令（完整「打劫」、仅跟 @ 目标、或仅跟纯数字目标）；
	// 不能写成 ^打劫/前缀匹配 —— 否则“打劫结算……”或“打劫 @某人 备注”这类
	// 普通聊天会被 guard 误拦/插件误触发。raw_message 中 @ 是 [CQ:at,...]。
	const ws = `[\s　]*`
	guard.RequireRecvAll(`^(?:\[CQ:at,[^\]]*\]` + ws + `)*打劫(?:` + ws + `(?:\[CQ:at,[^\]]*\]` + ws + `)*|` + ws + `[0-9]+` + ws + `)$`)

	var police robberyRepo
	engine := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault:  false,
		Brief:             "打劫别人的钱包",
		Help:              "- 打劫[对方Q号|@对方QQ]\n" + "- 每天每人只能打劫一次 / 被打劫一次\n",
		PrivateDataFolder: "robbery",
	}).ApplySingle(ctxext.NewGroupSingle("别着急，警察局门口排长队了！"))
	getdb := fcext.DoOnceOnSuccess(func(ctx *zero.Ctx) bool {
		police.db = sql.New(engine.DataFolder() + "robbery.db")
		err := police.db.Open(time.Hour)
		if err == nil {
			err = police.db.Create("criminal_record", &robberyRecord{})
			if err != nil {
				ctx.SendChain(message.Text("[ERROR]:", err))
				return false
			}
			return true
		}
		ctx.SendChain(message.Text("[ERROR]:", err))
		return false
	})

	// 用 textutil.Plain 忽略前置 @ 段再匹配：按钮「指令按钮」会填入
	// "@机器人 打劫 123456"，官方协议下这是 [at(机器人)][text(打劫 ...)]，
	// 旧的 ^打劫 正则/OnRegex 锚定在 CQ 字符串开头会匹配失败导致无响应。
	engine.On("message", zero.OnlyGroup, isRobberyCommand, getdb).SetBlock(true).Limit(ctxext.LimitByUser).
		Handle(func(ctx *zero.Ctx) {
			uid := ctx.Event.UserID
			victimID := robberyTarget(ctx)
			if victimID == 0 {
				ctx.SendChain(message.Reply(ctx.Event.MessageID),
					message.Text("打劫谁？@对方 或者 打劫 对方的QQ号\n"+
						"（本群没开「接收所有消息」时，指令前面要先 @机器人）"))
				return
			}
			if victimID == uid || victimID == ctx.Event.SelfID {
				ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("不能打劫自己"))
				return
			}

			ok, err := police.getRecord(victimID, uid)
			if err != nil {
				ctx.SendChain(message.Text("[ERROR]:", err))
				return
			}
			if ok == 1 {
				ctx.SendChain(message.Text("对方今天已经被打劫了，给人家留点后路吧"))
				return
			}
			if ok >= 2 {
				ctx.SendChain(message.Text("你今天已经成功打劫过了，贪心没有好果汁吃！"))
				return
			}

			// 穷人保护
			victimWallet := wallet.GetWalletOf(victimID)
			if victimWallet < 1000 {
				ctx.SendChain(message.Text("对方太穷了！打劫失败"))
				return
			}

			// 40% 成功率
			if rand.Intn(100) >= 40 {
				fine := wallet.GetWalletOf(uid)
				if fine >= 1000 {
					fine = 1000
				}
				ctx.SendChain(message.Text("打劫失败,罚款1000"))
				if err := wallet.InsertWalletOf(uid, -fine); err != nil {
					ctx.SendChain(message.Text("[ERROR]:罚款失败，钱包坏掉力:\n", err))
				}
				return
			}

			userIncrMoney := math.Min(rand.Intn(victimWallet/20)+500, 10000)
			victimDecrMoney := userIncrMoney / (rand.Intn(4) + 1)

			if err := wallet.InsertWalletOf(victimID, -victimDecrMoney); err != nil {
				ctx.SendChain(message.Text("[ERROR]:钱包坏掉力:\n", err))
				return
			}
			if err := wallet.InsertWalletOf(uid, +userIncrMoney); err != nil {
				ctx.SendChain(message.Text("[ERROR]:打劫失败，脏款掉入虚无\n", err))
				return
			}
			if err := police.insertRecord(victimID, uid); err != nil {
				// QQ 官方群消息的文本类型不解析 <@openid>（会原样显示成 "<@...>"），
				// 真正 @ 人必须走 markdown 的 <qqbot-at-user id="..." />。
				ctx.SendChain(nb.MarkdownReplyTo(ctx, uid, "[ERROR]:犯罪记录写入失败\n"+err.Error()))
			}

			ctx.SendChain(nb.MarkdownReplyTo(ctx, uid, "打劫成功，钱包增加："+strconv.Itoa(userIncrMoney)+wallet.GetWalletName()))
			ctx.SendChain(nb.MarkdownReplyTo(ctx, victimID, "保险公司对您进行了赔付，您实际损失："+strconv.Itoa(victimDecrMoney)+wallet.GetWalletName()))
		})
}

// isRobberyCommand 判断消息是否是打劫指令，而不是普通聊天里恰好出现关键词。
//
// 只接受以下严格形式（忽略前置 @机器人；@ 在官方事件里是独立 at 段）：
//   - 裸「打劫」/「@机器人 打劫」——缺目标时提示“打劫谁？”；
//   - 「打劫 123456」「打劫123456」「打劫　123456」——文本里只能有阿拉伯数字目标；
//   - 「打劫 @某人」「@机器人 打劫 @某人」——只能 @ 目标，at 段后不能再跟任何
//     非空白文字（“打劫 @某人 备注”属于普通聊天，必须返回 false）。
//
// 不匹配「打劫结算的结果……」「打劫是一种……」「打劫 你好」「打劫！」，也不匹配
// 带备注的「打劫 @某人 备注」或「打劫 123456 备注」。
func isRobberyCommand(ctx *zero.Ctx) bool {
	if ctx == nil || ctx.Event == nil {
		return false
	}
	seen := false       // 是否已经读到「打劫」命令文本
	sawTarget := false  // 命令后是否已有 at 段
	digitsOnly := false // 文本里是否已有纯数字目标
	for _, seg := range ctx.Event.Message {
		switch seg.Type {
		case "at":
			if !seen {
				continue // 前置 @机器人（或 @ 别人后再发指令）不参与正文
			}
			if digitsOnly || sawTarget {
				return false // 已带数字目标或重复 @，不属于支持的打劫形式
			}
			sawTarget = true
		case "text":
			txt := seg.Data["text"]
			if !seen {
				txt = strings.TrimLeftFunc(txt, unicode.IsSpace)
				if txt == "" {
					continue // 前置空白文本段
				}
				if !strings.HasPrefix(txt, "打劫") {
					return false
				}
				seen = true
				txt = strings.TrimPrefix(txt, "打劫")
			}
			rest := strings.TrimFunc(txt, unicode.IsSpace)
			if rest == "" {
				continue
			}
			// 文本里只允许纯数字目标；@ 之后的任何文字（包括数字备注）都不允许。
			if sawTarget {
				return false
			}
			for _, r := range rest {
				if r < '0' || r > '9' {
					return false
				}
			}
			digitsOnly = true
		default:
			// 命令后出现图片、表情、引用等其它段：不是纯打劫指令。
			if seen {
				return false
			}
		}
	}
	return seen
}

// robberyTarget 从消息里取出被打劫的人。
//
// 优先取 @ 段（官方协议只给 openid，@ 会解析成 at 段），
// 其次是消息文本里的纯数字（"打劫 123456"）。
func robberyTarget(ctx *zero.Ctx) int64 {
	// 官方协议下，"@机器人 打劫 @某人" 的消息里第一个 at 段是机器人自己，
	// 所以要跳过自己；如果整条消息只 @ 了机器人（打劫 @自己），
	// 那就把自己返回给调用方，让它回"不能打劫自己"。
	var onlySelf int64
	for _, seg := range ctx.Event.Message {
		if seg.Type != "at" {
			continue
		}
		id, err := strconv.ParseInt(seg.Data["qq"], 10, 64)
		if err != nil || id == 0 {
			continue
		}
		if id == ctx.Event.SelfID {
			onlySelf = id
			continue
		}
		return id
	}
	var digits strings.Builder
	for _, seg := range ctx.Event.Message {
		if seg.Type != "text" {
			continue
		}
		for _, r := range seg.Data["text"] {
			if r >= '0' && r <= '9' {
				digits.WriteRune(r)
			} else if digits.Len() > 0 {
				// 取第一段连续数字就够了，避免把别的数字拼进来
				break
			}
		}
		if digits.Len() > 0 {
			break
		}
	}
	if id, err := strconv.ParseInt(digits.String(), 10, 64); err == nil && id != 0 {
		return id
	}
	return onlySelf
}

// getRecord 的返回值：0 可以打劫；1 受害者今天被打劫过；2 劫匪今天打劫过；3 两者都是。
func (repo *robberyRepo) getRecord(victimID, uid int64) (ok int, err error) {
	repo.Lock()
	defer repo.Unlock()
	if err = repo.db.Create("criminal_record", &robberyRecord{}); err != nil {
		return 1, err
	}
	limitID := "WHERE victim_id = ? OR user_id = ?"
	if !repo.db.CanFind("criminal_record", limitID, victimID, uid) {
		return 0, nil
	}
	var cdInfo robberyRecord
	err = repo.db.FindFor("criminal_record", &cdInfo, limitID, func() error {
		if time.Now().Format("2006/01/02") != cdInfo.Time {
			// 跨天就清掉
			err = repo.db.Del("criminal_record", limitID, victimID, uid)
			return nil
		}
		if cdInfo.UserID == uid {
			ok += 2
		}
		if cdInfo.VictimID == victimID {
			ok++
		}
		return nil
	}, victimID, uid)
	return ok, err
}

func (repo *robberyRepo) insertRecord(victimID, uid int64) error {
	repo.Lock()
	defer repo.Unlock()
	return repo.db.Insert("criminal_record", &robberyRecord{
		UserID:   uid,
		VictimID: victimID,
		Time:     time.Now().Format("2006/01/02"),
	})
}
