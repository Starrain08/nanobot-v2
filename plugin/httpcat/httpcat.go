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
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

var httpClient = &http.Client{Timeout: 10 * time.Second}

func init() {
	engine := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "HTTP状态码猫图",
		Help:             "- http <状态码>\n例: http 404",
	})
	engine.OnPrefix("http").SetBlock(true).Handle(func(ctx *zero.Ctx) {
		statusCodeStr := strings.TrimSpace(ctx.State["args"].(string))
		// 用户发出的 http/https 链接（如 https://example.com），不是 http 指令，静默忽略
		if strings.HasPrefix(statusCodeStr, "s://") || strings.HasPrefix(statusCodeStr, "://") {
			return
		}
		statusCode, err := strconv.Atoi(statusCodeStr)
		if err != nil {
			ctx.SendChain(message.Text("请输入正确的HTTP状态码,例如: http 404"))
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
