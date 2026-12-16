package shindan

// 浏览器环境相关的小工具：找浏览器、等调试端口、开标签页。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sirupsen/logrus"
)

// browserUA 是给浏览器和 HTTP 客户端共用的 UA。
//
// 重要：UA 里的版本号必须和**本机实际浏览器版本**一致。写死 158 时，
// 开发机（Edge 158）能过 Cloudflare，但服务器上装的是别的版本，
// 挑战会一直循环——因为挑战脚本会拿 navigator.userAgent 和实际能力对照。
// 所以这里在运行时探测版本，探测不到才退回一个保守值。
var browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0"

var uaOnce sync.Once

// launchMode 是浏览器运行模式，可用 NB_SHINDAN_MODE 覆盖：
//
//	headless-sw   无头 + 软件 WebGL（SwiftShader）——默认，最省事
//	headless-gpu  无头 + 真实 GPU（ANGLE/D3D11）
//	headed        有头 + 真实 GPU，窗口放到屏幕外，不抢焦点
//	headed-sw     有头 + 软件 WebGL
//
// 选它的原因：SwiftShader 的 WebGL renderer 字符串本身就是机器人特征，
// 而无头浏览器又必须靠它才有 WebGL。哪种组合最稳必须实测，见 README。
func launchMode() string {
	if v := forcedLaunchMode(); v != "" {
		return v
	}
	// 实测（Windows 11 + AMD 核显，每次全新 profile 强制过挑战）：
	//   headless-gpu 2/2 成功，平均 9.2s ← 最快
	//   headless-sw  2/2 成功，平均 20.4s（首轮 31.9s）
	//   headed-sw    2/2 成功，平均 15.0s
	//   headed       1/2 成功（有一轮拿不到结果页）
	// 所以默认用无头 + 真实 GPU；真机没有可用 GPU 时会由 warmLoop 自动降级。
	switch launchModeLevel() {
	case 1:
		return "headless-sw"
	case 2:
		return "headed"
	}
	return "headless-gpu"
}

// forcedLaunchMode 返回用户显式指定的模式（NB_SHINDAN_MODE）。
func forcedLaunchMode() string {
	if headfulRequested() {
		return "headed"
	}
	v := strings.ToLower(strings.TrimSpace(os.Getenv("NB_SHINDAN_MODE")))
	switch v {
	case "headless-sw", "headless-gpu", "headed", "headed-sw":
		return v
	}
	return ""
}

// modeLevel 用于运行期降级：0=无头+GPU，1=无头+软件 WebGL，2=有头。
var modeLevel atomic.Int32

func launchModeLevel() int32 { return modeLevel.Load() }

// escalateMode 把模式降一级；已经是最后一级返回 false。
func escalateMode() bool {
	for {
		cur := modeLevel.Load()
		if cur >= 2 {
			return false
		}
		if modeLevel.CompareAndSwap(cur, cur+1) {
			logrus.Warnf("[shindan] 模式降级：%s → %s", modeName(cur), modeName(cur+1))
			return true
		}
	}
}

func modeName(level int32) string {
	switch level {
	case 1:
		return "headless-sw"
	case 2:
		return "headed"
	}
	return "headless-gpu"
}

// modeHeadful 报告当前模式是否要开窗口。
func modeHeadful(mode string) bool {
	return mode == "headed" || mode == "headed-sw"
}

// modeSoftwareGL 报告是否使用软件 WebGL。
func modeSoftwareGL(mode string) bool {
	return mode == "headless-sw" || mode == "headed-sw"
}

// ensureUA 探测本机浏览器版本并生成匹配的 UA（只做一次）。
func ensureUA() string {
	uaOnce.Do(func() {
		bin := findEdge()
		if bin == "" {
			return
		}
		major, err := browserMajorVersion(bin)
		if err != nil || major == "" {
			logrus.Warnf("[shindan] 探测浏览器版本失败，使用兜底 UA: %v", err)
			return
		}
		if strings.Contains(strings.ToLower(bin), "chrome") {
			browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
				"(KHTML, like Gecko) Chrome/" + major + ".0.0.0 Safari/537.36"
		} else {
			browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
				"(KHTML, like Gecko) Chrome/" + major + ".0.0.0 Safari/537.36 Edg/" + major + ".0.0.0"
		}
		logrus.Infof("[shindan] 浏览器 UA 按本机版本生成: %s", browserUA)
	})
	return browserUA
}

// browserMajorVersion 通过 `<browser> --version` 拿到主版本号。
func browserMajorVersion(bin string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return "", err
	}
	// 输出形如 "Microsoft Edge 158.0.4370.45" / "Google Chrome 131.0.6778.86"
	fields := strings.Fields(strings.TrimSpace(string(out)))
	for i := len(fields) - 1; i >= 0; i-- {
		if v := fields[i]; strings.Contains(v, ".") {
			if idx := strings.Index(v, "."); idx > 0 {
				return v[:idx], nil
			}
		}
	}
	return "", fmt.Errorf("无法解析版本输出: %q", strings.TrimSpace(string(out)))
}

// findEdge 找本机的 Edge/Chrome。
func findEdge() string {
	cands := []string{
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
		"/usr/bin/google-chrome", "/usr/bin/chromium", "/usr/bin/chromium-browser",
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
	}
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	for _, name := range []string{"msedge", "google-chrome", "chromium"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

// waitDevToolsPort 读 DevToolsActivePort 拿到调试端口。
func waitDevToolsPort(path string, timeout time.Duration) (string, error) {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
		if b, err := os.ReadFile(path); err == nil {
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			if len(lines) >= 1 && lines[0] != "" {
				return lines[0], nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "", errors.New("浏览器没有开放调试端口")
}

// newTab 走 CDP 的 HTTP 入口新建标签页，返回它的 websocket 地址。
func newTab(base, pageURL string) (wsURL, targetID string, err error) {
	req, err := http.NewRequest(http.MethodPut, base+"/json/new?"+pageURL, nil)
	if err != nil {
		return "", "", err
	}
	// 带上超时：浏览器假死时不能永久阻塞在启动流程里（此时还持着 sessMu）
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		if resp, err = client.Get(base + "/json/new?" + pageURL); err != nil { // 旧版只支持 GET
			return "", "", fmt.Errorf("新建标签页失败: %w", err)
		}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var t struct {
		ID                   string `json:"id"`
		WebSocketDebuggerURL string `json:"webSocketDebuggerURL"`
	}
	if err := json.Unmarshal(body, &t); err != nil || t.WebSocketDebuggerURL == "" {
		return "", "", fmt.Errorf("解析标签页信息失败: %s", strings.TrimSpace(string(body))[:minInt(200, len(body))])
	}
	return t.WebSocketDebuggerURL, t.ID, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// proxyAddr 返回浏览器该用的代理（与 HTTP 客户端共用 NB_SHINDAN_PROXY）。
//
// 服务器上 Cloudflare 的 managed challenge 过不去时，最有效的手段是让
// 浏览器从「能过挑战的出口」出去，例如海外/住宅代理。
func proxyAddr() string {
	return strings.TrimSpace(os.Getenv("NB_SHINDAN_PROXY"))
}

// headfulRequested 是否改用有头浏览器。
//
// 默认 headless（配合软件 WebGL 已能在服务器上过挑战，且不弹窗、不动鼠标）；
// 遇到挑战仍然过不去时，可以设 NB_SHINDAN_HEADFUL=1 退回"有头 + 光标抖动"。
func headfulRequested() bool {
	v := strings.TrimSpace(os.Getenv("NB_SHINDAN_HEADFUL"))
	return v == "1" || strings.EqualFold(v, "true") || forceHeadful.Load()
}
