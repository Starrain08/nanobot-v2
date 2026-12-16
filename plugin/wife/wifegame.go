package wife

// 猜老婆：把当日老婆的图做模糊，让群里猜名字。

import (
	"bytes"
	"image"
	"image/png"
	"math/rand"
	"strings"
	"time"

	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
	"github.com/disintegration/imaging"

	"github.com/FloatTech/NanoBot/v2/internal/imgutil"
	nbdata "github.com/FloatTech/NanoBot/v2/internal/zbpdata"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

// sizeList 是各难度的模糊半径基数（0 表示不糊）。
var sizeList = []int{0, 3, 5, 8}

var enguess = control.AutoRegister(&ctrl.Options[*zero.Ctx]{
	DisableOnDefault: false,
	Brief:            "从老婆库猜老婆",
	Help:             "- 猜老婆",
}).ApplySingle(ctxext.NewGroupSingle("已经有正在进行的游戏..."))

func init() {
	enguess.OnFullMatch("猜老婆", getJSON).SetBlock(true).Limit(ctxext.LimitByUser).
		Handle(func(ctx *zero.Ctx) {
			if len(cards) == 0 {
				ctx.SendChain(message.Text("老婆库还没准备好，请稍后再试"))
				return
			}
			class := 3
			card := cards[rand.Intn(len(cards))]
			pic, err := nbdata.Get("data", nbdata.RepoWife, "Wife/wives/"+card, "wives/"+card)
			if err != nil {
				ctx.SendChain(message.Text("[猜老婆]error:\n", err))
				return
			}
			work, name := card2name(card)
			name = strings.ToLower(name)
			img, _, err := image.Decode(bytes.NewReader(pic))
			if err != nil {
				ctx.SendChain(message.Text("[猜老婆]error:\n", err))
				return
			}
			q, err := mosaic(img, class)
			if err != nil {
				ctx.SendChain(message.Text("[猜老婆]图片生成失败:\n", err))
				return
			}
			ctx.SendChain(message.ImageBytes(imgutil.DownscaleJPEG(q, 720, 85)))
			ctx.SendChain(message.Text("请回答该二次元角色名字\n以“xxx酱”格式回答\n发送“跳过”结束猜题"))

			var next *zero.FutureEvent
			if ctx.Event.GroupID == 0 {
				next = zero.NewFutureEvent("message", 999, false, zero.RegexRule(`^(·)?[^酱]+酱|^跳过$`), ctx.CheckSession())
			} else {
				next = zero.NewFutureEvent("message", 999, false, zero.RegexRule(`^(·)?[^酱]+酱|^跳过$`), zero.CheckGroup(ctx.Event.GroupID))
			}
			recv, cancel := next.Repeat()
			defer cancel()

			tick := time.NewTimer(105 * time.Second)
			after := time.NewTimer(120 * time.Second)
			defer tick.Stop()
			defer after.Stop()

			for {
				select {
				case <-tick.C:
					ctx.SendChain(message.Text("[猜老婆]你还有15s作答时间"))

				case <-after.C:
					ctx.Send(
						message.ReplyWithMessage(ctx.Event.MessageID,
							message.Text("[猜老婆]倒计时结束，游戏结束...\n角色是:\n", name, "\n出自《", work, "》\n"),
							message.ImageBytes(imgutil.DownscaleJPEG(pic, 720, 85)),
						),
					)
					return

				case c := <-recv:
					msg := strings.ReplaceAll(c.Event.Message.String(), "酱", "")
					if msg == "" {
						continue
					}
					if msg == "跳过" {
						ctx.Send(message.ReplyWithMessage(c.Event.MessageID,
							message.Text("已跳过猜题\n角色是:\n", name, "\n出自《", work, "》\n"),
							message.ImageBytes(pic)))
						return
					}
					class--
					if strings.Contains(name, strings.ToLower(msg)) {
						ctx.Send(message.ReplyWithMessage(c.Event.MessageID,
							message.Text("太棒了,你猜对了!\n角色是:\n", name, "\n出自《", work, "》\n"),
							message.ImageBytes(pic)))
						return
					}
					if class < 1 {
						ctx.Send(message.ReplyWithMessage(c.Event.MessageID,
							message.Text("很遗憾,次数到了,游戏结束!\n角色是:\n", name, "\n出自《", work, "》\n"),
							message.ImageBytes(pic)))
						return
					}
					q, err = mosaic(img, class)
					if err != nil {
						ctx.SendChain(message.Text("回答错误,你还有", class, "次机会\n请继续作答\n(提示：", work, ")"))
						continue
					}
					hint := ""
					if class == 2 {
						hint = "(提示：" + work + ")\n"
					}
					ctx.SendChain(
						message.Text("回答错误,你还有", class, "次机会\n", hint, "请继续作答(难度降低)\n"),
						message.ImageBytes(imgutil.DownscaleJPEG(q, 720, 85)),
					)
				}
			}
		})
}

// mosaic 按难度把图片高斯模糊（level 越大越清楚，0 为原图）。
func mosaic(img image.Image, level int) ([]byte, error) {
	if level < 0 {
		level = 0
	}
	if level >= len(sizeList) {
		level = len(sizeList) - 1
	}
	src := img
	if r := sizeList[level] * 3; r > 0 {
		src = imaging.Blur(img, float64(r))
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, src); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
