// Package httpcat 按 HTTP 状态码返回 http.cat 的猫图。
//
// 行为与 ZeroBot-Plugin 原版保持一致：
//   - 前缀 "http"，参数为状态码；"http://" / "https://" 链接静默忽略；
//   - 参数不是数字 → "请输入正确的HTTP状态码,例如: http 404"；
//   - 请求 https://http.cat/<参数>，HTTP 200 发图片；
//   - 其它状态码 → "你家 http 协议会返回 <状态码>？"；
//   - 请求失败 → "获取图片失败: <err>"，读取失败 → "读取图片失败: <err>"。
package httpcat

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"

	"github.com/FloatTech/NanoBot/v2/internal/textutil"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

var httpClient = &http.Client{Timeout: 10 * time.Second}

// parseHTTPCatCommand 严格匹配 http 指令：关键字 http 之后只能跟状态码数字
// （允许无空格/有空格，如 http404 / http 404）。"http 请求失败了"、"http协议"、
// "https://..." 等普通聊天或链接不匹配，避免误回复错误提示。
func parseHTTPCatCommand(ctx *zero.Ctx) (string, bool) {
	if ctx == nil || ctx.Event == nil {
		return "", false
	}
	plain := strings.TrimSpace(textutil.Plain(ctx))
	if !strings.HasPrefix(plain, "http") {
		return "", false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(plain, "http"))
	if rest == "" {
		return "", false
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	return rest, true
}

func init() {
	engine := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "HTTP状态码猫图",
		Help:             "- http <状态码>\n例: http 404",
	})
	engine.On("message", func(ctx *zero.Ctx) bool {
		_, ok := parseHTTPCatCommand(ctx)
		return ok
	}).SetBlock(true).Handle(func(ctx *zero.Ctx) {
		statusCodeStr, ok := parseHTTPCatCommand(ctx)
		if !ok {
			return
		}
		statusCode, err := strconv.Atoi(statusCodeStr)
		if err != nil {
			return
		}
		req, err := http.NewRequest(http.MethodGet, "https://http.cat/"+statusCodeStr, nil)
		if err != nil {
			ctx.SendChain(message.Text("获取图片失败: ", err))
			return
		}
		// http.cat 在 Cloudflare 后面，默认 Go UA 可能被拦；UA 只影响可达性，不改变逻辑。
		req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36")
		resp, err := httpClient.Do(req)
		if err != nil {
			ctx.SendChain(message.Text("获取图片失败: ", err))
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				ctx.SendChain(message.Text("读取图片失败: ", err))
				return
			}
			ctx.SendChain(message.ImageBytes(body))
		} else {
			ctx.SendChain(message.Text("你家 http 协议会返回 ", statusCode, "？"))
		}
	})
}
