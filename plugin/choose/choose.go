// Package choose 选择困难症帮手
package choose

import (
	"math/rand"
	"strconv"
	"strings"

	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"

	"github.com/FloatTech/NanoBot/v2/internal/textutil"

	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

func init() {
	engine := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "选择困难症帮手",
		Help: "例: 选择可口可乐还是百事可乐\n" +
			"选择肯德基还是麦当劳还是必胜客",
	})
	engine.On("message", func(ctx *zero.Ctx) bool {
		_, ok := chooseArgs(ctx)
		return ok
	}).SetBlock(true).Handle(handle)
}

func chooseArgs(ctx *zero.Ctx) (string, bool) {
	if ctx == nil || ctx.Event == nil {
		return "", false
	}
	plain := strings.TrimSpace(textutil.Plain(ctx))
	if !strings.HasPrefix(plain, "选择") {
		return "", false
	}
	args := strings.TrimSpace(strings.TrimPrefix(plain, "选择"))
	if args == "" {
		return "", false
	}
	parts := strings.Split(args, "还是")
	if len(parts) < 2 {
		return "", false
	}
	for _, part := range parts {
		if strings.TrimSpace(part) == "" {
			return "", false
		}
	}
	return args, true
}

func handle(ctx *zero.Ctx) {
	args, ok := chooseArgs(ctx)
	if !ok {
		return
	}
	rawOptions := strings.Split(args, "还是")
	var options = make([]string, 0)
	for count, option := range rawOptions {
		options = append(options, strconv.Itoa(count+1)+", "+option)
	}
	result := rawOptions[rand.Intn(len(rawOptions))]
	name := ctx.Event.Sender.NickName
	ctx.SendChain(message.Text("> ", name, "\n",
		"你的选项有:", "\n",
		strings.Join(options, "\n"), "\n",
		"你最终会选: ", result,
	))
}
