// Package shindan 测定小功能（shindanmaker）。
package shindan

import (
	"context"
	"errors"
	"fmt"
	"github.com/FloatTech/NanoBot/v2/internal/testmenu"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
	"github.com/sirupsen/logrus"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/textutil"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
)

var client = New(Config{})

// warmAttempts 是启动预热的尝试次数；全部失败会打 ERROR。
const warmAttempts = 3

// measureSem 保证同一时间只有一个浏览器在跑测定：
// 多个群同时触发时排队，等太久就告诉用户稍后再试，避免堆出一长串浏览器进程。
var measureSem = make(chan struct{}, 1)

func acquireMeasure(wait time.Duration) bool {
	select {
	case measureSem <- struct{}{}:
		return true
	case <-time.After(wait):
		return false
	}
}

func releaseMeasure() { <-measureSem }

// 各测定对应的 shindanmaker 页面 id（与上游一致）
var pages = map[string]int64{
	"异世界转生":   587874,
	"今天是什么少女": 162207,
	"卖萌":      360578,
	"今日老婆":    1075116,
}

func init() {
	testmenu.Register("测定诊断", "检查站点/cookie 是否可用", false)
	// 启动后台预热 + 保活：让"用户发指令 → 收到结果"尽量接近原版（几秒内）。
	go warmLoop()
	// 进程退出时关掉常驻 Edge。以前这一步写在 cmd/nanobot/main.go 里，导致
	// main 必须具名 import 本包（注释掉 import 就编译失败）；改成自注册后，
	// 停用本插件只需要注释 main.go 里那一行 import。
	nb.RegisterShutdown(CloseBrowser)

	en := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "shindan测定",
		Help: "- 今天是什么少女[@xxx]\n" +
			"- 异世界转生[@xxx]\n" +
			"- 卖萌[@xxx]\n" +
			"- 今日老婆[@xxx]\n" +
			"注：shindanmaker 有 Cloudflare 人机验证。可用三种方式打通：" +
			"环境变量 NB_SHINDAN_PROXY 配海外代理；data/shindan/cookie.txt 放浏览器 Cookie（含 cf_clearance）；" +
			"NB_SHINDAN_BASE 指向自建镜像",
	})

	// 诊断命令：按插件的真实流程跑一次测定，直接回答"能不能绕过 CF"。
	// 回复保持两三行，方便群里看。
	en.OnFullMatchGroup([]string{"测定诊断", "shindan诊断"}, zero.OnlyGroup).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			if !acquireMeasure(30 * time.Second) {
				ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("正在测定中，稍后再试~"))
				return
			}
			defer releaseMeasure()

			ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text("自检中…"))
			c, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			ok, cost, reason := client.SelfCheck(c)

			head := "❌ 未通过 · " + cost.Round(time.Second).String()
			if ok {
				head = "✅ 通过 · " + cost.Round(time.Second).String()
			}
			line1 := head
			if reason != "" {
				line1 += "（" + reason + "）"
			}
			detail := client.ModeLabel()
			if v := solverURL(); v != "" {
				detail = "外部过盾 " + v
			}
			if px := proxyAddr(); px != "" {
				detail += " · 代理已配置"
			} else {
				detail += " · 无代理"
			}
			if !ok && !headfulRequested() {
				detail += "\n可试：设 NB_SHINDAN_HEADFUL=1 再启动"
			}
			if d := solveCoolDown(); d > 0 {
				detail += fmt.Sprintf("\n冷却中：%v 后再试（连续失败会退避，避免越试越糟）", d.Round(time.Second))
			}
			ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(line1+"\n"+detail))
		})

	for word, id := range pages {
		id, word := id, word
		en.On("message", shindanWordRule(word)).SetBlock(true).Limit(ctxext.LimitByUser).
			Handle(func(ctx *zero.Ctx) {
				targetUID, name := measureTarget(ctx)
				if name == "" {
					name = "无名"
				}
				if !acquireMeasure(45 * time.Second) {
					ctx.SendChain(message.Reply(ctx.Event.MessageID),
						message.Text("前面还有人正在测定，请稍后再试~"))
					return
				}
				defer releaseMeasure()

				// 首次要过 Cloudflare 挑战（约 30 秒），先给个回执
				if !client.HasSession() {
					ctx.SendChain(message.Text("测定中…（首次需要过一下站点验证，约 30 秒）"))
				}
				res, err := client.Shindan(id, name)
				if err != nil {
					logrus.Warnf("[shindan] %s(%d) 失败: %v", word, id, err)
					if errors.Is(err, ErrChallenge) {
						ctx.SendChain(message.Text(
							"测定失败：shindanmaker 触发了 Cloudflare 人机验证。\n" +
								"解决办法：用浏览器打开 https://shindanmaker.com ，" +
								"完成验证后复制 Cookie，写入 data/shindan/cookie.txt 再试。\n" +
								"（配置后可在测试模式里确认）"))
						return
					}
					ctx.SendChain(message.Text("测定失败：" + err.Error()))
					return
				}
				sendResult(ctx, res, targetUID, ctx.Event.UserID)
			})
	}
}

// warmLoop 启动后预热一次浏览器会话，之后定期保活。
//
// 冷启动要过 Cloudflare 挑战（约 30 秒），预热后用户第一条命令也能在几秒内出结果；
// 空闲超过 sessionIdle 会关掉浏览器释放内存，下次命令再重建（profile 里留着 cookie，
// 重建时通常可以跳过挑战）。
// inTestBinary reports whether this process is a `go test` binary.
//
// 与 internal/bootstrap 的 inTest 用同一套判据：Go 的测试二进制名固定是
// 包名 + ".test"（Windows 再加 .exe），比看环境变量可靠——测试环境未必有人
// 记得设置 NB_SHINDAN_NOWARM。
func inTestBinary() bool {
	name := os.Args[0]
	return strings.HasSuffix(name, ".test") || strings.HasSuffix(name, ".test.exe")
}

func warmLoop() {
	defer func() {
		if r := recover(); r != nil {
			logrus.Errorf("[shindan] 预热协程异常: %v", r)
		}
	}()
	if os.Getenv("NB_SHINDAN_NOWARM") != "" {
		return // 测试/离线环境可关闭预热
	}
	// 测试进程默认不预热。以前 `go test ./...` 会真的启动 Edge、访问 shindanmaker，
	// 并在包目录里留下几百 MB 的浏览器 profile（实测 e2e/ported/data 399MB）；
	// 需要实测预热的 live 用例显式设 NB_SHINDAN_WARM=1。
	if inTestBinary() && os.Getenv("NB_SHINDAN_WARM") == "" {
		return
	}
	// 等机器人自身的连接/初始化稳定下来
	time.Sleep(20 * time.Second)

	// 预热最多试 3 次：开机时磁盘/CPU 忙，首次创建 profile 经常会第一次起不来。
	// 每次失败都记 WARN（要能看见），三次都失败则记 ERROR（说明浏览器确实起不来）。
	var lastErr error
	for attempt := 1; attempt <= warmAttempts; attempt++ {
		// 每失败一次就降一级：无头+GPU → 无头+软件 WebGL → 有头
		if attempt > 1 {
			if escalateMode() {
				CloseBrowser()
			}
		}
		if err := Warmup(); err == nil {
			logrus.Infoln("[shindan] 浏览器会话已预热")
			lastErr = nil
			break
		} else {
			lastErr = err
			logrus.Warnf("[shindan] 预热第 %d/%d 次未成功（%v），%d 秒后重试",
				attempt, warmAttempts, err, attempt*20)
			time.Sleep(time.Duration(attempt*20) * time.Second)
		}
	}
	if lastErr != nil {
		// 三次都失败：打错误级别，这已经不是"慢一点"，而是浏览器确实起不来
		logrus.Errorf("[shindan] 预热连续 %d 次失败，浏览器可能无法启动（命令仍会重试）: %v",
			warmAttempts, lastErr)
	}
	ticker := time.NewTicker(keepAliveEvery)
	defer ticker.Stop()
	for range ticker.C {
		KeepAlive()
	}
}

func boolText(b bool) string {
	if b {
		return "已配置"
	}
	return "未配置"
}

// sendResult 先发文字（太长就截断），再把结果里的图片逐个发出。
// measureTarget 决定"用谁的名字去测定"。
//
//  1. 消息里 @ 了别人（跳过机器人和自己）→ 用那个人的昵称；
//  2. 指令后面跟了文字（如「今天是什么少女 张三」）→ 用这段文字；
//  3. 都没有 → 触发指令的人自己。
//
// 绝不使用 ctx.NickName()：它内部按 Message[1] 取 at、再回落到
// ctx.Event.Sender.NickName，Sender 为空指针时会 panic（群里只发指令、
// 不 at 任何人时正是这种消息）。
// shindanWordRule 匹配测定关键字：只有关键字本身，或关键字后跟空白再接目标名字。
// 避免“卖萌是什么意思”“今日老婆是谁”等普通聊天误触发测定并占用浏览器。
func shindanWordRule(word string) zero.Rule {
	return func(ctx *zero.Ctx) bool {
		if ctx == nil || ctx.Event == nil {
			return false
		}
		plain := strings.TrimSpace(textutil.Plain(ctx))
		if plain == word {
			if ctx.State != nil {
				ctx.State["args"] = ""
			}
			return true
		}
		if !strings.HasPrefix(plain, word) {
			return false
		}
		rest := strings.TrimPrefix(plain, word)
		r, _ := utf8.DecodeRuneInString(rest)
		if !unicode.IsSpace(r) {
			return false
		}
		if ctx.State != nil {
			ctx.State["args"] = strings.TrimLeftFunc(rest, unicode.IsSpace)
		}
		return true
	}
}

func measureTarget(ctx *zero.Ctx) (uid int64, name string) {
	uid = ctx.Event.UserID

	// 1) @ 别人
	for _, seg := range ctx.Event.Message {
		if seg.Type != "at" {
			continue
		}
		id, _ := strconv.ParseInt(seg.Data["qq"], 10, 64)
		if id == 0 || id == ctx.Event.SelfID || id == uid {
			continue
		}
		if n := personName(ctx, id); n != "" {
			return id, n
		}
		return id, ""
	}

	// 2) 指令后面跟的名字
	if args, ok := ctx.State["args"].(string); ok {
		if v := trimName(args); v != "" {
			return uid, v
		}
	}

	// 3) 自己
	return uid, personName(ctx, uid)
}

// trimName 去掉首尾空白与可能的 @ 残留。
func trimName(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, "\"'“”「」")
	s = strings.TrimSpace(strings.TrimPrefix(s, "@"))
	return s
}

// personName 取某个人的昵称：先查事件缓存，再查事件里的 sender。
func personName(ctx *zero.Ctx, uid int64) string {
	if bot, ok := nb.BotOf(ctx.Event.SelfID); ok {
		if info, ok := bot.PersonOf(uid); ok && info.Nickname != "" {
			return info.Nickname
		}
	}
	if ctx.Event.Sender != nil && uid == ctx.Event.UserID && ctx.Event.Sender.NickName != "" {
		return ctx.Event.Sender.NickName
	}
	return ""
}

func sendResult(ctx *zero.Ctx, res *Result, targetUID, senderUID int64) {
	text := strings.TrimSpace(res.Text)
	if text == "" {
		text = "（无文字结果）"
	}
	if r := []rune(text); len(r) > 1200 {
		text = string(r[:1200]) + "…"
	}
	// 测的是别人时，先说清是谁的结果
	if targetUID != 0 && targetUID != senderUID {
		ctx.SendChain(message.At(targetUID), message.Text("\n"+text))
	} else {
		ctx.SendChain(message.Text(text))
	}
	for _, u := range res.Images {
		ctx.SendChain(message.Image(u))
	}
}

// 让 unused import 检查通过（time 用于日志格式化的未来扩展）
var _ = time.Now
var _ = nb.BotOf
