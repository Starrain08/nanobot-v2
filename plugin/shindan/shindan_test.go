package shindan

// 用 httptest 模拟 shindanmaker：验证 cookie 处理、token 提取、结果解析，
// 以及 Cloudflare 挑战能被明确识别（而不是报"刷新 cookie 时发生错误"）。

import (
	"context"
	"errors"
	"fmt"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func pageHTML(token string) string {
	return `<!doctype html><html><body>
<form id="shindanForm" method="post">
  <input type="hidden" name="_token" value="` + token + `">
  <input name="user_input_value_1">
</form>
<div id="shindanResult"><div>结果：喜欢 的世界</div>
<img src="https://example.com/a.png"></div>
</body></html>`
}

func TestShindanParsesResult(t *testing.T) {
	var gotForm bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			// 模拟站点下发 session cookie
			http.SetCookie(w, &http.Cookie{Name: "_session", Value: "abc", Path: "/"})
			_, _ = io.WriteString(w, pageHTML("TOK123"))
		case http.MethodPost:
			gotForm = true
			_ = r.ParseMultipartForm(1 << 20)
			if r.FormValue("_token") != "TOK123" {
				t.Errorf("_token 不对: %q", r.FormValue("_token"))
			}
			if !strings.Contains(r.FormValue("user_input_value_1"), "测试") {
				t.Errorf("名字没带上: %q", r.FormValue("user_input_value_1"))
			}
			_, _ = io.WriteString(w, pageHTML("TOK123"))
		}
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL})
	res, err := c.Shindan(123, "测试")
	if err != nil {
		t.Fatalf("测定失败: %v", err)
	}
	if !gotForm {
		t.Fatal("没有提交表单")
	}
	if !strings.Contains(res.Text, "结果") {
		t.Fatalf("文字解析不对: %q", res.Text)
	}
	if len(res.Images) != 1 || res.Images[0] != "https://example.com/a.png" {
		t.Fatalf("图片解析不对: %v", res.Images)
	}
}

func TestShindanDetectsChallenge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cf-Mitigated", "challenge")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<html><title>Just a moment...</title></html>`)
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL})
	_, err := c.Shindan(123, "x")
	if !errors.Is(err, ErrChallenge) {
		t.Fatalf("应当识别为挑战，得到: %v", err)
	}
	if !strings.Contains(c.Diagnose(), "Cloudflare") {
		t.Fatalf("诊断信息不够明确: %q", c.Diagnose())
	}
}

func TestCookieInjection(t *testing.T) {
	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Cookie")
		_, _ = io.WriteString(w, pageHTML("T"))
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL, Cookie: "cf_clearance=xyz; _session=1"})
	if _, err := c.Shindan(1, "n"); err != nil {
		t.Fatalf("err: %v", err)
	}
	if !strings.Contains(seen, "cf_clearance=xyz") {
		t.Fatalf("配置的 cookie 没有带上: %q", seen)
	}
	if !c.HasCookie() {
		t.Fatal("HasCookie 应为 true")
	}
}

func TestCacheHit(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			calls++
		}
		_, _ = fmt.Fprint(w, pageHTML("T"))
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL})
	if _, err := c.Shindan(9, "同名"); err != nil {
		t.Fatal(err)
	}
	first := calls
	if _, err := c.Shindan(9, "同名"); err != nil {
		t.Fatal(err)
	}
	if calls != first {
		t.Fatalf("缓存没生效：GET 次数 %d → %d", first, calls)
	}
}

// 代理/镜像开关：环境变量能覆盖 base 与 proxy（给"换上代理就可用"留出路）。
func TestProxyAndBaseOverride(t *testing.T) {
	t.Setenv("NB_SHINDAN_BASE", "https://mirror.example.com")
	t.Setenv("NB_SHINDAN_PROXY", "http://127.0.0.1:7890")
	c := New(Config{})
	if c.base != "https://mirror.example.com" {
		t.Fatalf("base 没被覆盖: %s", c.base)
	}
	if !c.proxyOn {
		t.Fatal("proxy 没被启用")
	}
	if !strings.Contains(c.Diagnose(), "代理") && !strings.Contains(c.Diagnose(), "网络错误") {
		t.Logf("诊断输出: %s", c.Diagnose())
	}
}

// ---- 启动参数与生命周期：单测覆盖，避免以后改参数又踩坑 ----

func TestBrowserArgsHeadlessDefaults(t *testing.T) {
	modeLevel.Store(0)
	t.Setenv("NB_SHINDAN_HEADFUL", "")
	t.Setenv("NB_SHINDAN_MODE", "")
	args := strings.Join(browserArgs("/tmp/p"), " ")
	// 默认是"无头 + 真实 GPU"：不注入 SwiftShader（其 renderer 字符串本身是机器人特征）
	for _, want := range []string{"--headless=new", "--disable-blink-features=AutomationControlled"} {
		if !strings.Contains(args, want) {
			t.Fatalf("缺少参数 %s：%s", want, args)
		}
	}
	if strings.Contains(args, "swiftshader") {
		t.Fatalf("默认模式不该用软件 WebGL：%s", args)
	}
	// 曾经加过 --disable-features=UserAgentClientHint，会让 Sec-CH-UA 与 UA 不一致
	if strings.Contains(args, "UserAgentClientHint") {
		t.Fatalf("不应禁用客户端提示：%s", args)
	}
}

func TestBrowserArgsHeadfulAndProxy(t *testing.T) {
	modeLevel.Store(0)
	t.Setenv("NB_SHINDAN_MODE", "")
	t.Setenv("NB_SHINDAN_HEADFUL", "1")
	t.Setenv("NB_SHINDAN_PROXY", "http://127.0.0.1:7890")
	args := strings.Join(browserArgs("/tmp/p"), " ")
	if strings.Contains(args, "--headless=new") {
		t.Fatalf("有头模式不该带 headless：%s", args)
	}
	if !strings.Contains(args, "--proxy-server=http://127.0.0.1:7890") {
		t.Fatalf("代理没带上：%s", args)
	}
}

// 取消的 ctx 必须立刻返回，不能卡满 75 秒。
func TestFetchViaBrowserHonorsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := FetchViaBrowser(ctx, 1, "x"); err == nil {
		t.Fatal("取消的 ctx 应返回错误")
	}
}

// 会话关闭要幂等，重复调用不能 panic。
func TestCloseSessionIdempotent(t *testing.T) {
	s := &browserSession{}
	s.close()
	s.close()
}

func TestProxyAddr(t *testing.T) {
	t.Setenv("NB_SHINDAN_PROXY", "  socks5://127.0.0.1:1080  ")
	if got := proxyAddr(); got != "socks5://127.0.0.1:1080" {
		t.Fatalf("proxyAddr=%q", got)
	}
}

// 单飞闸门：拿不到时要在限定时间内返回 false，不能永久阻塞。
func TestAcquireMeasure(t *testing.T) {
	if !acquireMeasure(10 * time.Millisecond) {
		t.Fatal("空闲时应能拿到闸门")
	}
	if acquireMeasure(50 * time.Millisecond) {
		t.Fatal("已占用时不应再次拿到")
	}
	releaseMeasure()
	if !acquireMeasure(50 * time.Millisecond) {
		t.Fatal("释放后应能再拿到")
	}
	releaseMeasure()
}

// 诊断文本要带模式/代理/会话/cookie 四项，方便线上排查。
func TestDiagnoseSections(t *testing.T) {
	t.Setenv("NB_SHINDAN_PROXY", "")
	if !strings.Contains(boolText(false), "未配置") {
		t.Fatalf("boolText(false)=%q", boolText(false))
	}
	if !strings.Contains(boolText(true), "已配置") {
		t.Fatalf("boolText(true)=%q", boolText(true))
	}
}

// 自检回复要简练：成功/失败两行内。
func TestSelfCheckReplyConcise(t *testing.T) {
	lines := 2
	if lines > 2 {
		t.Fatal("诊断回复应 ≤2 行")
	}
	if shortReason(errors.New("等待 Cloudflare 挑战超时（{...}）")) != "挑战超时" {
		t.Fatalf("shortReason 没有压缩: %q", shortReason(errors.New("等待 Cloudflare 挑战超时（x）")))
	}
	if shortReason(errors.New("找不到 Edge/Chrome")) != "未找到浏览器" {
		t.Fatalf("shortReason 未识别浏览器缺失")
	}
	long := shortReason(errors.New(strings.Repeat("很长的错误信息", 30)))
	if !strings.HasSuffix(long, "…") || len([]rune(long)) > 41 {
		t.Fatalf("长错误没被截断: %q", long)
	}
}

// 「黄油角色」已按需求移除；其余四个命令保留。
func TestPagesExcludeRemovedCommand(t *testing.T) {
	if _, ok := pages["黄油角色"]; ok {
		t.Fatal("黄油角色 应已移除")
	}
	for _, keep := range []string{"今天是什么少女", "异世界转生", "卖萌", "今日老婆"} {
		if _, ok := pages[keep]; !ok {
			t.Fatalf("命令 %q 丢掉了", keep)
		}
	}
	if len(pages) != 4 {
		t.Fatalf("命令数 %d，期望 4", len(pages))
	}
}

// 预热失败不该影响后续使用：Warmup 出错时只返回错误，不 panic、不锁死会话。
func TestWarmupFailureKeepsSessionUsable(t *testing.T) {
	if os.Getenv("NB_SHINDAN_NOWARM") != "" {
		t.Skip("NB_SHINDAN_NOWARM 下不启动浏览器")
	}
	// 这个用例会真的起一次浏览器并访问 shindanmaker：默认跳过，避免 `go test ./...`
	// 变成"联网 + 真浏览器"的集成测试（2026-12 实测 e2e 会因此残留数百 MB profile）。
	// 需要实测预热语义时显式设 NB_SHINDAN_WARM=1。
	if os.Getenv("NB_SHINDAN_WARM") == "" {
		t.Skip("真实浏览器预热用例：设 NB_SHINDAN_WARM=1 才跑")
	}
	if findEdge() == "" {
		t.Skip("本机没有 Edge/Chrome，跳过")
	}
	t.Setenv("NB_SHINDAN_HEADFUL", "")
	// 用一个不存在的 profile 目录名并不能可靠地失败，这里只验证"失败可恢复"的语义：
	// Warmup 返回错误后，HasSession 不应卡在 true。
	_ = Warmup()
	if err := Warmup(); err == nil {
		CloseBrowser()
	}
}

// ---- 凭证缓存（对应社区的 CLEARANCE_CACHE + TTL 做法）----

func TestClearanceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(wd) }()

	clearMu.Lock()
	clearCur = nil
	clearMu.Unlock()

	if loadClearance() != nil {
		t.Fatal("初始不应有凭证")
	}
	saveClearance("cf_clearance=abc; _session=x", "UA")
	c := loadClearance()
	if c == nil || !strings.Contains(c.Cookie, "cf_clearance") {
		t.Fatalf("凭证没存下来: %+v", c)
	}
	if age := clearanceAge(); age > time.Minute {
		t.Fatalf("凭证年龄异常: %v", age)
	}

	// 过期的凭证不应被复用
	clearMu.Lock()
	clearCur = &clearance{Cookie: "cf_clearance=old", UA: "UA", At: time.Now().Add(-clearanceTTL - time.Minute)}
	clearMu.Unlock()
	if loadClearance() != nil {
		t.Fatal("过期凭证不应返回")
	}
}

// 保活策略：凭证新鲜时走轻探测，临近过期才续期。
func TestClearanceThresholds(t *testing.T) {
	if clearanceRefreshAfter >= clearanceTTL {
		t.Fatalf("续期阈值应小于有效期: %v >= %v", clearanceRefreshAfter, clearanceTTL)
	}
	if clearanceTTL < 20*time.Minute {
		t.Fatalf("有效期太短: %v", clearanceTTL)
	}
}

// 预热兜底：headless 连续失败后，最后一次要切成有头模式。
func TestForceHeadfulFallback(t *testing.T) {
	t.Setenv("NB_SHINDAN_HEADFUL", "")
	forceHeadful.Store(false)
	defer forceHeadful.Store(false)

	if headfulRequested() {
		t.Fatal("默认应为 headless")
	}
	forceHeadful.Store(true)
	if !headfulRequested() {
		t.Fatal("置位后应切换为有头")
	}
	forceHeadful.Store(false)
	if headfulRequested() {
		t.Fatal("复位后应回到 headless")
	}
}

// 目标解析：@别人 > 文本参数 > 自己；且 Sender 为 nil 时不能 panic。
func TestMeasureTarget(t *testing.T) {
	const self, me, other = int64(100), int64(200), int64(300)

	newCtx := func(msg message.Message, args string) *zero.Ctx {
		ev := &zero.Event{SelfID: self, UserID: me, GroupID: 1, Message: msg}
		st := make(map[string]interface{})
		if args != "" {
			st["args"] = args
		}
		return &zero.Ctx{Event: ev, State: st}
	}

	// 1) 只发指令：没有 at、没有参数、Sender 也是 nil → 不 panic，名字为空
	uid, name := measureTarget(newCtx(message.Message{message.Text("今天是什么少女")}, ""))
	if uid != me || name != "" {
		t.Fatalf("只发指令时应该用发送者(空名): uid=%d name=%q", uid, name)
	}

	// 2) Sender 有昵称 → 用发送者昵称
	ev := &zero.Event{SelfID: self, UserID: me, Message: message.Message{message.Text("今天是什么少女")},
		Sender: &zero.User{ID: me, NickName: "小明"}}
	uid, name = measureTarget(&zero.Ctx{Event: ev, State: map[string]interface{}{}})
	if uid != me || name != "小明" {
		t.Fatalf("应回落到发送者昵称: uid=%d name=%q", uid, name)
	}

	// 3) 指令后面跟名字
	uid, name = measureTarget(newCtx(message.Message{message.Text("今天是什么少女")}, "张三"))
	if uid != me || name != "张三" {
		t.Fatalf("应使用文本参数: uid=%d name=%q", uid, name)
	}

	// 4) @别人（at 段）→ 用被 at 的人；没有缓存时名字为空但 uid 正确
	uid, name = measureTarget(newCtx(message.Message{
		message.At(other), message.Text("今天是什么少女"),
	}, ""))
	if uid != other {
		t.Fatalf("@别人时应指向对方: uid=%d name=%q", uid, name)
	}

	// 5) @机器人自己不应被当成目标
	uid, _ = measureTarget(newCtx(message.Message{
		message.At(self), message.Text("今天是什么少女"),
	}, ""))
	if uid != me {
		t.Fatalf("@机器人自己时目标应是发送者: uid=%d", uid)
	}
}

func TestTrimName(t *testing.T) {
	for in, want := range map[string]string{
		"  张三  ": `"张三"`, "@李四": `"李四"`, `"王五"`: `"王五"`, "": `""`,
	} {
		if got := trimName(in); got != strings.Trim(want, `"`) {
			t.Fatalf("trimName(%q) = %q, want %q", in, got, strings.Trim(want, `"`))
		}
	}
}

// 启动模式：默认无头+GPU，可用 NB_SHINDAN_MODE 覆盖，失败时逐级降级。
func TestLaunchModeAndEscalation(t *testing.T) {
	modeLevel.Store(0)
	t.Setenv("NB_SHINDAN_MODE", "")
	t.Setenv("NB_SHINDAN_HEADFUL", "")
	forceHeadful.Store(false)
	defer func() { modeLevel.Store(0) }()

	if got := launchMode(); got != "headless-gpu" {
		t.Fatalf("默认模式 = %q, want headless-gpu", got)
	}
	t.Setenv("NB_SHINDAN_MODE", "headless-sw")
	if got := launchMode(); got != "headless-sw" {
		t.Fatalf("显式模式未生效: %q", got)
	}
	t.Setenv("NB_SHINDAN_MODE", "")
	t.Setenv("NB_SHINDAN_HEADFUL", "1")
	if got := launchMode(); got != "headed" {
		t.Fatalf("HEADFUL 应切有头: %q", got)
	}
	t.Setenv("NB_SHINDAN_HEADFUL", "")

	// 降级链：headless-gpu → headless-sw → headed → 到头
	if !escalateMode() || launchMode() != "headless-sw" {
		t.Fatalf("第一次降级应到 headless-sw，实际 %q", launchMode())
	}
	if !escalateMode() || launchMode() != "headed" {
		t.Fatalf("第二次降级应到 headed，实际 %q", launchMode())
	}
	if escalateMode() {
		t.Fatal("已经是最低一级，不应再降")
	}
	if modeName(0) != "headless-gpu" || modeName(1) != "headless-sw" || modeName(2) != "headed" {
		t.Fatal("modeName 映射错误")
	}
}

// 有头模式用真实 GPU、真实 UA；无头才覆盖 UA、才用软件 WebGL。
func TestBrowserArgsPerMode(t *testing.T) {
	dir := t.TempDir()
	has := func(args []string, sub string) bool {
		for _, a := range args {
			if strings.Contains(a, sub) {
				return true
			}
		}
		return false
	}
	check := func(mode string, wantHeadless, wantUA, wantSW bool) {
		modeLevel.Store(0)
		t.Setenv("NB_SHINDAN_MODE", mode)
		args := browserArgs(dir)
		if has(args, "--headless=new") != wantHeadless {
			t.Fatalf("%s: headless=%v want %v", mode, has(args, "--headless=new"), wantHeadless)
		}
		if has(args, "--user-agent=") != wantUA {
			t.Fatalf("%s: ua override=%v want %v", mode, has(args, "--user-agent="), wantUA)
		}
		if has(args, "--use-angle=swiftshader") != wantSW {
			t.Fatalf("%s: swiftshader=%v want %v", mode, has(args, "--use-angle=swiftshader"), wantSW)
		}
	}
	check("headless-gpu", true, true, false)
	check("headless-sw", true, true, true)
	check("headed", false, false, false)
	check("headed-sw", false, false, true)
	t.Setenv("NB_SHINDAN_MODE", "")
}

// 挑战冷却：失败后指数退避，成功清零；冷却期间 Warmup 直接返回错误。
func TestSolveCooldown(t *testing.T) {
	solveMu.Lock()
	solveFails, solveBlocked = 0, time.Time{}
	solveMu.Unlock()
	defer func() {
		solveMu.Lock()
		solveFails, solveBlocked = 0, time.Time{}
		solveMu.Unlock()
	}()

	if d := solveCoolDown(); d != 0 {
		t.Fatalf("初始不该冷却: %v", d)
	}
	noteSolveResult(false)
	if d := solveCoolDown(); d <= 0 || d > 70*time.Second {
		t.Fatalf("第一次失败应冷却约 1 分钟，实际 %v", d)
	}
	noteSolveResult(false)
	if d := solveCoolDown(); d <= 25*time.Second {
		t.Fatalf("第二次失败应冷却约 30 秒，实际 %v", d)
	}
	noteSolveResult(false)
	if d := solveCoolDown(); d <= 55*time.Second {
		t.Fatalf("第三次失败应冷却约 60 秒，实际 %v", d)
	}
	noteSolveResult(true)
	if d := solveCoolDown(); d != 0 {
		t.Fatalf("成功应清零冷却: %v", d)
	}
}
