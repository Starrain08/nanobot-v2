// Package runcode 在线运行代码。
//
// 上游用 AnimeAPI/runoob，实测该接口现在返回 401（公开密钥失效）。
// 本移植改为**多后端自动降级**：
//
//	judge0  ce.judge0.com（keyless，语言最全）
//	paiza   api.paiza.io（guest 模式，国内可达性更好）
//
// 服务器实测 judge0 会被中间设备重置（wsarecv 10054），所以不能只依赖一家；
// 这里按"上次成功的后端优先"的顺序尝试，全都失败时如实告诉用户。
package runcode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/FloatTech/NanoBot/v2/internal/textutil"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

// attemptTimeout 是单个后端的超时（含编译+运行）。
const attemptTimeout = 20 * time.Second

// judge0Langs / paizaLangs 是同一批用户可见语言名到各后端的语言 ID 映射。
// 不在表里的语言名视为不支持。
var judge0Langs = map[string]int{
	"go": 60, "golang": 60,
	"python": 71, "py": 71, "py2": 70, "python2": 70,
	"c": 50, "c++": 54, "cpp": 54, "c#": 51, "csharp": 51,
	"java": 62, "lua": 64,
	"javascript": 63, "js": 63, "typescript": 74, "ts": 74,
	"php": 68, "shell": 46, "bash": 46,
	"kotlin": 78, "rust": 73, "ruby": 72, "swift": 83,
	"r": 80, "perl": 85, "pascal": 86, "scala": 81, "erlang": 82,
}

var paizaLangs = map[string]string{
	"go": "go", "golang": "go",
	"python": "python3", "py": "python3",
	"c": "c", "c++": "cpp", "cpp": "cpp", "c#": "csharp", "csharp": "csharp",
	"java":       "java",
	"javascript": "javascript", "js": "javascript", "typescript": "typescript", "ts": "typescript",
	"php": "php", "shell": "bash", "bash": "bash",
	"kotlin": "kotlin", "rust": "rust", "ruby": "ruby", "swift": "swift",
	"r": "r", "perl": "perl", "scala": "scala", "erlang": "erlang",
}

// templates 是各语言的迷你模板（上游取自 runoob，这里给最简版）。
var templates = map[string]string{
	"go":         "package main\n\nimport \"fmt\"\n\nfunc main() {\n    fmt.Println(\"Hello, World!\")\n}",
	"python":     "print(\"Hello, World!\")",
	"c":          "#include <stdio.h>\n\nint main() {\n    printf(\"Hello, World!\\n\");\n    return 0;\n}",
	"c++":        "#include <iostream>\n\nint main() {\n    std::cout << \"Hello, World!\" << std::endl;\n    return 0;\n}",
	"java":       "public class Main {\n    public static void main(String[] args) {\n        System.out.println(\"Hello, World!\");\n    }\n}",
	"javascript": "console.log(\"Hello, World!\");",
	"shell":      "echo \"Hello, World!\"",
}

// lastGood 记住上次成功的后端，失败时自动换一家并下调优先级。
var lastGood atomic.Value // string

var client = &http.Client{Timeout: attemptTimeout}

func init() {
	logrus.Info("[runcode] init start")
	control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "在线代码运行",
		Help: "runcode <语言> <代码>\n" +
			"runcode <语言> help  → 查看该语言的模板\n" +
			"支持: go python py2 c c++ c# java lua javascript typescript\n" +
			"      php shell kotlin rust ruby swift r perl pascal scala erlang",
	}).ApplySingle(ctxext.DefaultSingle).
		On("message", runcodeRule).Limit(ctxext.LimitByUser).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			lang, code, ok := parseRuncode(textutil.Plain(ctx))
			if !ok {
				return
			}

			_, okJudge := judge0Langs[lang]
			_, okPaiza := paizaLangs[lang]
			if !okJudge && !okPaiza {
				ctx.SendChain(message.Text("语言不是受支持的编程语种呢~（支持: ",
					strings.Join(supportedLangs(), " "), "）"))
				return
			}
			if code == "help" {
				tpl, has := templates[lang]
				if !has {
					tpl = "（该语言暂无内置模板，直接发代码即可）"
				}
				ctx.SendChain(message.Text("> ", ctx.Event.Sender.NickName, " ", lang, " 模板：\n",
					"runcode ", lang, "\n", tpl))
				return
			}

			// 运行可能要 10 秒以上，放到 goroutine 里，别让处理器超时被砍
			go func() {
				out, err := run(lang, code)
				if err != nil {
					ctx.SendChain(message.Text("> ", ctx.Event.Sender.NickName, "\nERROR: ", err))
					return
				}
				ctx.SendChain(message.Text("> ", ctx.Event.Sender.NickName, "\n", cutTooLong(out)))
			}()
		})
}

var runcodeRE = regexp.MustCompile(`^runcode\s+(\S+)\s+([\s\S]+)$`)

// runcodeRule 只看文本段（前置 @ 段会让锚定正则失效）。
func runcodeRule(ctx *zero.Ctx) bool {
	_, _, ok := parseRuncode(textutil.Plain(ctx))
	return ok
}

func parseRuncode(text string) (lang, code string, ok bool) {
	m := runcodeRE.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return "", "", false
	}
	return strings.ToLower(strings.TrimSpace(m[1])), message.UnescapeCQText(strings.TrimSpace(m[2])), true
}

// run 依次尝试各后端，返回第一个成功的结果。
func run(lang, code string) (string, error) {
	type be struct {
		name string
		fn   func(string, string) (string, error)
	}
	backends := []be{
		{"judge0", runJudge0},
		{"paiza", runPaiza},
	}
	// 上次成功的放最前面，减少一次必然失败的等待
	if lg, _ := lastGood.Load().(string); lg == "paiza" {
		backends[0], backends[1] = backends[1], backends[0]
	}
	var lastErr error
	for _, b := range backends {
		out, err := b.fn(lang, code)
		if err == nil {
			lastGood.Store(b.name)
			return out, nil
		}
		lastErr = fmt.Errorf("%s: %w", b.name, err)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("没有可用的在线运行服务")
	}
	return "", fmt.Errorf("在线运行服务都不可用（%v），请稍后再试", lastErr)
}

// runJudge0 走 Judge0 CE 的同步接口。
func runJudge0(lang, code string) (string, error) {
	id, ok := judge0Langs[lang]
	if !ok {
		return "", fmt.Errorf("judge0 不支持 %s", lang)
	}
	payload, _ := json.Marshal(map[string]any{
		"source_code": code, "language_id": id,
		"cpu_time_limit": 10, "wall_time_limit": 20, "memory_limit": 262144,
	})
	ctx, cancel := context.WithTimeout(context.Background(), attemptTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://ce.judge0.com/submissions?wait=true", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("返回 %d: %.120s", resp.StatusCode, string(body))
	}
	var r struct {
		Stdout        string `json:"stdout"`
		Stderr        string `json:"stderr"`
		CompileOutput string `json:"compile_output"`
		Message       string `json:"message"`
		Status        struct {
			Description string `json:"description"`
		} `json:"status"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return "", fmt.Errorf("解析结果失败: %w", err)
	}
	return joinOutput(r.CompileOutput, r.Stdout, r.Stderr, r.Message, r.Status.Description), nil
}

// runPaiza 走 paiza.io 的 guest 接口（创建任务后轮询）。
func runPaiza(lang, code string) (string, error) {
	pid, ok := paizaLangs[lang]
	if !ok {
		return "", fmt.Errorf("paiza 不支持 %s", lang)
	}
	form := url.Values{
		"source_code": {code},
		"language":    {pid},
		"api_key":     {"guest"},
	}
	ctx, cancel := context.WithTimeout(context.Background(), attemptTimeout)
	defer cancel()
	resp, err := client.PostForm("https://api.paiza.io/runners/create", form)
	if err != nil {
		return "", err
	}
	var created struct {
		ID    string `json:"id"`
		Error string `json:"error"`
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if err := json.Unmarshal(body, &created); err != nil {
		return "", fmt.Errorf("创建任务失败: %w", err)
	}
	if created.ID == "" {
		return "", fmt.Errorf("创建任务失败: %s", created.Error)
	}
	// 轮询结果：通常 1-5 秒
	deadline := time.Now().Add(attemptTimeout - 2*time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(800 * time.Millisecond)
		u := "https://api.paiza.io/runners/get_details?id=" + url.QueryEscape(created.ID) + "&api_key=guest"
		r2, err := client.Get(u)
		if err != nil {
			continue
		}
		var det struct {
			Status      string `json:"status"`
			Stdout      string `json:"stdout"`
			Stderr      string `json:"stderr"`
			BuildStderr string `json:"build_stderr"`
			ExitCode    string `json:"exit_code"`
		}
		b2, _ := io.ReadAll(io.LimitReader(r2.Body, 1<<20))
		r2.Body.Close()
		if json.Unmarshal(b2, &det) != nil {
			continue
		}
		if det.Status != "completed" {
			continue
		}
		out := joinOutput(det.BuildStderr, det.Stdout, det.Stderr, "", "")
		if det.ExitCode != "" && det.ExitCode != "0" {
			out += "\n【退出码】" + det.ExitCode
		}
		return out, nil
	}
	_ = ctx
	return "", fmt.Errorf("运行超时")
}

// joinOutput 把编译输出/标准输出/错误拼成一条可读文本。
func joinOutput(compileOut, stdout, stderr, message, status string) string {
	var b strings.Builder
	add := func(title, s string) {
		if s = strings.TrimSpace(s); s == "" {
			return
		}
		if title != "" {
			b.WriteString("【" + title + "】\n")
		}
		b.WriteString(s + "\n")
	}
	add("编译输出", compileOut)
	add("", stdout)
	add("stderr", stderr)
	add("", message)
	out := strings.TrimSpace(b.String())
	if out == "" {
		if status != "" {
			return "（程序没有任何输出，状态：" + status + "）"
		}
		return "（程序没有任何输出）"
	}
	if status != "" && status != "Accepted" {
		out += "\n【状态】" + status
	}
	return out
}

// supportedLangs 返回去重排序后的语言名（给错误提示用）。
func supportedLangs() []string {
	seen := make(map[string]bool, len(judge0Langs)+len(paizaLangs))
	out := make([]string, 0, len(seen))
	for k := range judge0Langs {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for k := range paizaLangs {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// cutTooLong 截断过长输出：最多 30 行 / 1000 字符。
func cutTooLong(text string) string {
	temp := []rune(text)
	count := 0
	for i := range temp {
		switch {
		case temp[i] == 13 && i < len(temp)-1 && temp[i+1] == 10:
		case temp[i] == 10, temp[i] == 13:
			count++
		}
		if count > 30 || i > 1000 {
			if i == 0 {
				return "............"
			}
			return string(temp[:i]) + "\n............\n............"
		}
	}
	return string(temp)
}
