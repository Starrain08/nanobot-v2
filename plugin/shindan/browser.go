package shindan

// 常驻无头浏览器会话：挑战过一次后复用同一个浏览器（cookie/指纹/连接都还在），
// 相当于"拿一次 cookie 之后一段时间内反复用"，过期或出错就重建。
//
// 为什么不能只用 cookie + 纯 HTTP：实测 cookie 能让 GET 拿到 200，
// 但 POST 提交时表单里的 `_token`/`_form_elapsed` 是空值、由页面 JS 填充，
// 纯 HTTP 提交只会被服务端重新渲染成表单页（拿不到结果）。
// 所以复用"浏览器会话"而不是复用 cookie。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RomiChan/websocket"
	"github.com/sirupsen/logrus"
)

// 会话状态的原子快照，供 HasSession 无锁读取。
var (
	sessionAlive atomic.Bool
	lastUsedUnix atomic.Int64
	// solvedAtUnix 是当前会话过挑战成功的时刻：cf_clearance 约 30 分钟过期，
	// 我们在它过期**之前**主动换一份新会话（趁旧的还有效），避免"过期后被迫重解"。
	solvedAtUnix atomic.Int64
	// rotateAfter 是主动轮换的阈值（留 8 分钟余量给 30 分钟的 clearance）。
	rotateAfter = 22 * time.Minute
)

// touchSession 更新"最近使用时间"快照。
func touchSession(s *browserSession) {
	if s == nil {
		return
	}
	s.lastUsed = time.Now()
	lastUsedUnix.Store(s.lastUsed.Unix())
	sessionAlive.Store(true)
}

// clearSessionSnapshot 在会话关闭时清掉快照。
func clearSessionSnapshot() {
	sessionAlive.Store(false)
	lastUsedUnix.Store(0)
}

// keepAliveFails 记录保活连续失败次数。
var keepAliveFails atomic.Int32

// 挑战冷却：连续失败后必须等一段时间再试。
//
// 实测教训：短时间内反复导航过挑战（比如 5 分钟一轮、失败还立刻重试），
// Cloudflare 会把这条会话/出口打成"高风险"，之后每次 challenge 都过不去，
// 越重试越糟。唯一有效的做法是**退避**：1 分钟 → 3 分钟 → 10 分钟。
var (
	solveMu      sync.Mutex
	solveFails   int
	solveBlocked time.Time
)

// solveCoolDown 返回当前冷却剩余时间（0 表示可以立刻尝试）。
func solveCoolDown() time.Duration {
	solveMu.Lock()
	defer solveMu.Unlock()
	if d := time.Until(solveBlocked); d > 0 {
		return d
	}
	return 0
}

// noteSolveResult 记录一次过挑战的结果，成功清零、失败指数退避。
func noteSolveResult(ok bool) {
	solveMu.Lock()
	defer solveMu.Unlock()
	if ok {
		solveFails = 0
		solveBlocked = time.Time{}
		return
	}
	solveFails++
	clearClearance() // 失败意味着本地缓存的 clearance 已失效，别再用它
	var wait time.Duration
	switch {
	case solveFails == 1:
		wait = 10 * time.Second
	case solveFails == 2:
		wait = 30 * time.Second
	default:
		wait = 60 * time.Second
	}
	solveBlocked = time.Now().Add(wait)
	logrus.Warnf("[shindan] 过挑战失败 %d 次，冷却 %v 后再试", solveFails, wait)
}

// sessionIdle 是一次会话的最长空闲时间，超过就关掉重建（等价 cookie 过期）。
const sessionIdle = 30 * time.Minute

// keepAliveEvery 是保活间隔：定期打开一次页面，让 cookie 保持新鲜。
const keepAliveEvery = 5 * time.Minute

type browserSession struct {
	mu         sync.Mutex
	cmd        *exec.Cmd
	userDir    string
	baseURL    string // http://127.0.0.1:port
	wsURL      string
	targetID   string
	conn       *websocket.Conn
	msgID      int
	lastUsed   time.Time
	closed     bool
	persistent bool
	// probed 表示页面加载后又被 probe() GET 过一次。站点可能在每次 GET 时
	// 轮换表单 token，此时用页面里的旧 token 提交会 400，必须先重新导航。
	probed bool
}

var (
	sessMu  sync.Mutex
	session *browserSession
	// forceHeadful 在 headless 多次预热失败后置位：改成有头 + 光标抖动再试。
	// 只是运行期兜底，用户显式设的 NB_SHINDAN_HEADFUL 优先级更高。
	forceHeadful atomic.Bool
)

// FetchViaBrowser 用常驻的无头浏览器跑一次测定。
func FetchViaBrowser(ctx context.Context, id int64, name string) (*Result, error) {
	sessMu.Lock()
	defer sessMu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if session != nil && (session.closed || time.Since(session.lastUsed) > sessionIdle) {
		session.close()
		session = nil
		clearSessionSnapshot()
	}
	// 注意：这里**不能**先做 probe。probe 会 GET 一次测定页，而站点可能
	// 在每次 GET 时轮换表单 token；之后再提交旧页面里的 token 会直接 400。
	// 会话健康与否交给 measure 自己判断，失败后由下面分支换新会话重试。
	if session == nil {
		if d := solveCoolDown(); d > 0 {
			return nil, fmt.Errorf("挑战冷却中，还需 %v", d.Round(time.Second))
		}
		s, err := solveFreshLocked()
		if err != nil {
			return nil, err
		}
		_ = s
	}
	res, err := session.measure(ctx, id, name)
	if err != nil {
		// 出错就丢弃会话；如果是挑战问题，换一份干净 profile 重试一次
		session.close()
		session = nil
		clearSessionSnapshot()
		if errors.Is(err, ErrChallenge) && ctx.Err() == nil && solveCoolDown() == 0 {
			logrus.Warnf("[shindan] 测定遇到挑战失败，换新会话重试: %v", err)
			if s2, serr := solveFreshLocked(); serr == nil {
				res, err = s2.measure(ctx, id, name)
				if err == nil {
					touchSession(s2)
					return res, nil
				}
				s2.close()
				session = nil
				clearSessionSnapshot()
			}
		}
		return nil, err
	}
	touchSession(session)
	return res, nil
}

// CloseBrowser 主动释放常驻浏览器（进程退出前调用）。
func CloseBrowser() {
	sessMu.Lock()
	defer sessMu.Unlock()
	if session != nil {
		session.close()
		session = nil
	}
	clearSessionSnapshot()
}

// browserArgs 是浏览器启动参数的唯一来源。
//
// 关键参数都有实测依据：
//   - --headless=new + SwiftShader：新版 headless 默认没有 WebGL，Cloudflare 的
//     managed challenge 拿不到 WebGL 指纹就会一直循环；软件 WebGL 可解决。
//   - --user-agent 按本机真实版本生成：UA 与浏览器能力不符会被判伪造。
//   - --disable-features=Translate：保留 Sec-CH-UA（UA 与客户端提示必须一致）。
//   - NB_SHINDAN_PROXY：浏览器与 HTTP 客户端走同一个出口，cf_clearance 才不会失效。
func browserArgs(userDir string) []string {
	mode := launchMode()
	args := []string{
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-blink-features=AutomationControlled",
		"--window-size=1280,900",
		"--lang=zh-CN,zh",
		"--disable-features=Translate",
		"--user-data-dir=" + userDir,
		"--remote-debugging-port=0",
		"about:blank",
	}
	if modeHeadful(mode) {
		// 有头模式：真实 GPU、真实 UA，窗口挪到屏幕外，不抢焦点也不弹到用户面前
		args = append(args,
			"--window-position=-2400,-2400",
			"--disable-popup-blocking",
		)
	} else {
		args = append(args, "--headless=new")
		// 无头必须覆盖 UA：否则 navigator.userAgent 里带 HeadlessChrome。
		// 有头时用浏览器自己的 UA 才是"最真实"的做法。
		args = append(args, "--user-agent="+ensureUA())
	}
	if modeSoftwareGL(mode) {
		// 软件 WebGL：无头下没有 GPU，只能靠 SwiftShader 让挑战拿到 WebGL 指纹
		args = append(args,
			"--disable-gpu",
			"--enable-unsafe-swiftshader",
			"--use-gl=angle",
			"--use-angle=swiftshader",
		)
	}
	if runtime.GOOS == "linux" {
		args = append(args, "--no-sandbox")
	}
	if px := proxyAddr(); px != "" {
		args = append(args, "--proxy-server="+px)
	}
	return args
}

// launchBrowser 优先用持久 profile（cookie 能跨重启复用），失败再退临时 profile。
func launchBrowser() (*browserSession, error) {
	persistentDir := profileDir()
	if err := os.MkdirAll(persistentDir, 0o755); err != nil {
		tmp, terr := os.MkdirTemp("", "nb-shindan-")
		if terr != nil {
			return nil, terr
		}
		sess, serr := startSession(tmp, false, 0)
		if serr != nil {
			// 启动失败时 session 还没构造，close() 不会被调用 → 这里手动清临时目录，
			// 否则每次失败都在系统 temp 里留一份 Edge profile。
			_ = os.RemoveAll(tmp)
		}
		return sess, serr
	}
	sess, err := startSession(persistentDir, true, 0)
	if err == nil {
		return sess, nil
	}
	logrus.Warnf("[shindan] 持久 profile 启动失败（%v），改用临时 profile", err)
	tmp, terr := os.MkdirTemp("", "nb-shindan-")
	if terr != nil {
		return nil, err
	}
	sess, serr := startSession(tmp, false, 0)
	if serr != nil {
		_ = os.RemoveAll(tmp)
	}
	return sess, serr
}

// startSession 用指定 profile 启动浏览器并建立 CDP 连接。
// attempt 限制重试深度，避免端口异常时无限递归。
func startSession(userDir string, persistent bool, attempt int) (*browserSession, error) {
	bin := findEdge()
	if bin == "" {
		return nil, errors.New("找不到 Edge/Chrome")
	}
	// 上次被强杀时 profile 里会留下锁文件/过期端口，Edge 会拒绝启动 → 先清掉
	for _, stale := range []string{"SingletonLock", "SingletonCookie", "SingletonSocket", "lockfile", "DevToolsActivePort"} {
		_ = os.Remove(filepath.Join(userDir, stale))
	}
	cmd := exec.Command(bin, browserArgs(userDir)...)
	errBuf := &strings.Builder{}
	cmd.Stderr = errBuf
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动浏览器失败: %w", err)
	}
	// 首次创建 profile 时 Edge 启动会慢一些（尤其开机/新解压后），给足 35 秒
	port, err := waitDevToolsPort(filepath.Join(userDir, "DevToolsActivePort"), 35*time.Second)
	if err != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		return nil, fmt.Errorf("%w（stderr: %s）", err, strings.TrimSpace(errBuf.String()))
	}
	base := "http://127.0.0.1:" + port
	if !probeDevTools(base) {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		if attempt >= 1 {
			return nil, errors.New("浏览器调试端口连不上")
		}
		time.Sleep(1500 * time.Millisecond)
		return startSession(userDir, persistent, attempt+1)
	}
	wsURL, targetID, err := newTab(base, "about:blank")
	if err != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		return nil, err
	}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		return nil, fmt.Errorf("连接标签页失败: %w", err)
	}
	sess := &browserSession{
		cmd: cmd, userDir: userDir, baseURL: base, persistent: persistent,
		wsURL: wsURL, targetID: targetID, conn: conn, lastUsed: time.Now(),
	}
	if err := sess.prepare(); err != nil {
		sess.close()
		return nil, err
	}
	if c := loadClearance(); c != nil {
		sess.applyClearance(c)
	}
	logrus.Debugf("[shindan] 浏览器会话已启动（端口 %s，headful=%v）", port, headfulRequested())
	return sess, nil
}

func (s *browserSession) prepare() error {
	if _, err := s.call("Page.enable", nil); err != nil {
		return err
	}
	if _, err := s.call("Network.enable", nil); err != nil {
		return err
	}
	// 不再用 Emulation.setDeviceMetricsOverride 伪造视口：那是可检测的指纹，
	// 视口大小直接用 --window-size 定，DOM 坐标与窗口一致。
	return nil
}

func (s *browserSession) call(method string, params map[string]any) (map[string]any, error) {
	s.msgID++
	req := map[string]any{"id": s.msgID, "method": method}
	if params != nil {
		req["params"] = params
	}
	if err := s.conn.WriteJSON(req); err != nil {
		return nil, err
	}
	for {
		_ = s.conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		var resp map[string]any
		if err := s.conn.ReadJSON(&resp); err != nil {
			// 超时/断链后这条 websocket 已经不可用；继续用它只会让每条命令都
			// 干等 30 秒。立刻标记失效，调用方会重建会话。
			s.closed = true
			return nil, fmt.Errorf("%s: CDP 连接已失效: %w", method, err)
		}
		rid, ok := resp["id"].(float64)
		if !ok || int(rid) != s.msgID {
			continue
		}
		if e, ok := resp["error"].(map[string]any); ok {
			return nil, fmt.Errorf("%s: %v", method, e["message"])
		}
		if r, ok := resp["result"].(map[string]any); ok {
			return r, nil
		}
		return map[string]any{}, nil
	}
}

func (s *browserSession) evalString(expr string) (string, error) {
	r, err := s.call("Runtime.evaluate", map[string]any{
		"expression": expr, "returnByValue": true, "awaitPromise": true,
	})
	if err != nil {
		return "", err
	}
	if v, ok := r["result"].(map[string]any); ok {
		switch val := v["value"].(type) {
		case string:
			return val, nil
		case nil:
			return "", nil
		default:
			b, _ := json.Marshal(val)
			return string(b), nil
		}
	}
	return "", nil
}

// measure 在常驻会话里跑一次测定。
func (s *browserSession) measure(ctx context.Context, id int64, name string) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	pageURL := fmt.Sprintf("https://shindanmaker.com/%d", id)
	ready := false
	// 快速路径：页面已经停在这个测定页、且加载后没被 probe 过（否则 token 可能已失效）
	if !s.probed {
		if cur, err := s.evalString(`location.href`); err == nil && cur == pageURL {
			if v, err := s.evalString(`!!document.querySelector('#shindanForm')`); err == nil && v == "true" {
				ready = true
			}
		}
	}
	if !ready {
		s.probed = false
		if _, err := s.call("Page.navigate", map[string]any{"url": pageURL, "referrer": "https://shindanmaker.com/"}); err != nil {
			return nil, err
		}
		time.Sleep(500 * time.Millisecond)
		s.humanWarmup()
		// 1) 等挑战通过（表单出现）；期间轻微移动光标提供"真人"行为信号
		lastWiggle := time.Time{}
		for deadline := time.Now().Add(75 * time.Second); time.Now().Before(deadline); {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if v, err := s.evalString(`!!document.querySelector('#shindanForm')`); err == nil && v == "true" {
				ready = true
				break
			}
			if headfulRequested() && time.Since(lastWiggle) > 900*time.Millisecond {
				wiggleMouse()
				lastWiggle = time.Now()
			}
			time.Sleep(400 * time.Millisecond)
		}
	}
	if !ready {
		info, _ := s.evalString(`JSON.stringify({t:document.title,u:navigator.userAgent})`)
		return nil, fmt.Errorf("等待 Cloudflare 挑战超时（%s）", info)
	}

	// 2) 填名字
	if _, err := s.evalString(fmt.Sprintf(`(function(){
		var el=document.getElementById('user_input_value_1');
		if(!el) return 'noinput';
		el.focus(); el.value=%s;
		el.dispatchEvent(new Event('input',{bubbles:true}));
		return 'ok';
	})()`, jsonString(name))); err != nil {
		return nil, err
	}
	time.Sleep(time.Duration(400+rand.Intn(300)) * time.Millisecond)

	// 3) 真实鼠标点击提交
	if err := s.click("#shindanButtonSubmit"); err != nil {
		return nil, err
	}

	// 4) 等结果
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if v, err := s.evalString(`!!document.querySelector('#shindanResult')`); err == nil && v == "true" {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}

	// 5) 取文字与图片
	out, err := s.evalString(`(function(){
		var n=document.getElementById('shindanResult');
		if(!n) return '';
		var imgs=[]; n.querySelectorAll('img').forEach(function(i){ if(i.src) imgs.push(i.src); });
		return JSON.stringify({text:n.innerText, imgs:imgs});
	})()`)
	if err != nil {
		return nil, err
	}
	if out == "" {
		info, _ := s.evalString(`JSON.stringify({u:location.href,t:document.title})`)
		return nil, fmt.Errorf("没有拿到测定结果（%s）", info)
	}
	var payload struct {
		Text string   `json:"text"`
		Imgs []string `json:"imgs"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		return nil, err
	}
	res := &Result{Text: strings.TrimSpace(payload.Text), Images: payload.Imgs}
	if res.Text == "" && len(res.Images) == 0 {
		return nil, errors.New("结果为空")
	}
	s.persistClearance()
	// 测完**不再**导航回测定页：多一次导航就多一次挑战判定机会。
	// 结果页仍是 shindanmaker.com 的文档，保活探活照样能用；下一条指令会自己导航。
	return res, nil
}

func (s *browserSession) click(selector string) error {
	if _, err := s.call("Runtime.evaluate", map[string]any{
		"expression": fmt.Sprintf(`(function(){var e=document.querySelector(%q);if(e)e.scrollIntoView({block:'center'});return !!e})()`, selector),
	}); err != nil {
		return err
	}
	time.Sleep(400 * time.Millisecond)

	doc, err := s.call("DOM.getDocument", nil)
	if err != nil {
		return err
	}
	root, _ := doc["root"].(map[string]any)
	nodeID, _ := root["nodeId"].(float64)
	q, err := s.call("DOM.querySelector", map[string]any{"nodeId": int(nodeID), "selector": selector})
	if err != nil {
		return err
	}
	nid, _ := q["nodeId"].(float64)
	if nid == 0 {
		return fmt.Errorf("找不到元素 %s", selector)
	}
	box, err := s.call("DOM.getBoxModel", map[string]any{"nodeId": int(nid)})
	if err != nil {
		return err
	}
	model, _ := box["model"].(map[string]any)
	quad, _ := model["content"].([]any)
	if len(quad) < 8 {
		return fmt.Errorf("元素 %s 没有布局信息", selector)
	}
	num := func(i int) float64 {
		if v, ok := quad[i].(float64); ok {
			return v
		}
		return 0
	}
	x := (num(0) + num(2) + num(4) + num(6)) / 4
	y := (num(1) + num(3) + num(5) + num(7)) / 4
	for _, ev := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
		btn, clicks := "none", 0
		if ev != "mouseMoved" {
			btn = "left"
		}
		if ev == "mousePressed" {
			clicks = 1
		}
		if _, err := s.call("Input.dispatchMouseEvent", map[string]any{
			"type": ev, "x": x, "y": y, "button": btn, "clickCount": clicks,
		}); err != nil {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil
}

func (s *browserSession) close() {
	if s == nil || s.closed {
		return
	}
	s.closed = true
	if s.targetID != "" && s.baseURL != "" {
		// 必须带超时并关 body：close() 是在持 sessMu 时调用的，
		// 本机端口半死的话无超时的 http.Get 会把整个 shindan 插件卡死。
		client := &http.Client{Timeout: 2 * time.Second}
		if resp, err := client.Get(s.baseURL + "/json/close/" + s.targetID); err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
		}
	}
	if s.conn != nil {
		_ = s.conn.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
		_, _ = s.cmd.Process.Wait()
	}
	if s.userDir != "" && !s.persistent {
		_ = os.RemoveAll(s.userDir)
	}
	logrus.Debugf("[shindan] 浏览器会话已关闭")
}

// jsonString 把字符串安全地嵌进 JS 表达式。
func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// profileDir 是持久化的浏览器 profile 目录。
func profileDir() string {
	// Edge 要求 --user-data-dir 是绝对路径，相对路径会让它直接退出（调试端口都不开）
	p, err := filepath.Abs(filepath.Join("data", "shindan", "profile"))
	if err != nil {
		return filepath.Join("data", "shindan", "profile")
	}
	return p
}

// ResetProfile 清掉持久化 profile（挑战一直过不去时用）。
func ResetProfile() error { return os.RemoveAll(profileDir()) }

// solveFresh 用"干净浏览器"过一次挑战：先尝试当前/新建会话，失败就关掉浏览器、
// 重置 profile 再来一次。
//
// 实测（本机 + 服务器反馈）共同点：**冷启动成功率高，而在同一个被挑战打过的
// 会话里反复重试基本必败**——Cloudflare 会记住这个会话的"不良记录"。
// 所以失败一次就直接换新身份，而不是在原地硬撑。
func solveFreshLocked() (*browserSession, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		s, err := launchBrowser()
		if err != nil {
			lastErr = err
			break
		}
		if err := s.warmPage(); err != nil {
			lastErr = err
			s.close()
			// 第一轮失败：把这个"被记住"的 profile 丢掉，换一份干净的再试
			if attempt == 0 {
				logrus.Warnf("[shindan] 过挑战失败（%v），重置 profile 后重试", err)
				if rerr := ResetProfile(); rerr != nil {
					logrus.Warnf("[shindan] 重置 profile 失败: %v", rerr)
				}
				continue
			}
			break
		}
		session = s
		noteSolveResult(true)
		touchSession(s)
		solvedAtUnix.Store(time.Now().Unix())
		return s, nil
	}
	noteSolveResult(false)
	return nil, lastErr
}

// Warmup 预热：启动浏览器并打开一次页面，让第一个用户命令不必等挑战。
func Warmup() error {
	sessMu.Lock()
	defer sessMu.Unlock()
	if d := solveCoolDown(); d > 0 {
		return fmt.Errorf("挑战冷却中，还需 %v", d.Round(time.Second))
	}
	if session != nil && !session.closed {
		// 已有会话：探一下是否仍然可用。直接 return nil 会把"已经掉进挑战"的
		// 会话当成健康的，后面的保活就一直在失败里打转。
		if err := session.probe(); err == nil {
			touchSession(session)
			return nil
		}
		logrus.Infof("[shindan] 预热发现已有会话已失效，重建")
		session.close()
		session = nil
		clearSessionSnapshot()
	}
	s, err := solveFreshLocked()
	if err != nil {
		session = nil
		clearSessionSnapshot()
		return err
	}
	_ = s
	return nil
}

// warmPage 打开一次首页，等待挑战通过（不提交表单）。
func (s *browserSession) warmPage() error {
	if _, err := s.call("Page.navigate", map[string]any{
		"url": "https://shindanmaker.com/162207", "referrer": "https://shindanmaker.com/",
	}); err != nil {
		return err
	}
	time.Sleep(600 * time.Millisecond)
	s.humanWarmup()
	lastWiggle := time.Time{}
	lastAct := time.Now()
	clicked := false
	for deadline := time.Now().Add(75 * time.Second); time.Now().Before(deadline); {
		// 优先看 cookie：cf_clearance 出现说明挑战已过，这一步不需要执行 JS
		if s.hasClearanceCookie() {
			if v, err := s.evalString(`!!document.querySelector('#shindanForm')`); err == nil && v == "true" {
				s.persistClearance()
				return nil
			}
		}
		if v, err := s.evalString(`!!document.querySelector('#shindanForm')`); err == nil && v == "true" {
			s.persistClearance()
			return nil
		}
		if headfulRequested() && time.Since(lastWiggle) > 900*time.Millisecond {
			wiggleMouse()
			lastWiggle = time.Now()
		}
		if time.Since(lastAct) > 7*time.Second {
			if !clicked && s.clickTurnstileIfPresent() {
				clicked = true
			} else {
				s.humanWarmup() // 挑战迟迟不过：再补一点行为信号
			}
			lastAct = time.Now()
		}
		time.Sleep(500 * time.Millisecond)
	}
	return errors.New("预热时等待 Cloudflare 挑战超时")
}

// rotateSessionLocked 主动换一份新会话：**先**用临时 profile 起一个候选浏览器
// 过挑战，成功后才替换旧会话。旧会话在候选成功前一直可用，用户不会遇到"两个
// 都不能用"的空窗。
func rotateSessionLocked() bool {
	tmp, err := os.MkdirTemp("", "nb-shindan-rot-")
	if err != nil {
		return false
	}
	cand, err := startSession(tmp, false, 0)
	if err != nil {
		_ = os.RemoveAll(tmp)
		return false
	}
	if err := cand.warmPage(); err != nil {
		logrus.Infof("[shindan] 轮换失败（%v），继续用旧会话", err)
		cand.close()
		return false
	}
	old := session
	session = cand
	if old != nil && old != cand {
		old.close()
	}
	touchSession(cand)
	solvedAtUnix.Store(time.Now().Unix())
	noteSolveResult(true)
	keepAliveFails.Store(0)
	logrus.Infof("[shindan] 已轮换到新浏览器会话")
	return true
}

// KeepAlive 保活：会话存在且空闲不超时的情况下，隔一段时间打开一次页面，
// 既维持 cookie 新鲜度，也提前发现"挑战失效"。
func KeepAlive() {
	sessMu.Lock()
	defer sessMu.Unlock()
	if session == nil || session.closed {
		return
	}
	if time.Since(session.lastUsed) > sessionIdle {
		session.close()
		session = nil
		clearSessionSnapshot()
		return
	}

	// 临近 clearance 过期：主动轮换（先养候选再替换），比"过期后被迫重解"稳得多。
	if at := solvedAtUnix.Load(); at > 0 && time.Since(time.Unix(at, 0)) > rotateAfter {
		if rotateSessionLocked() {
			return
		}
		// 轮换失败：旧会话还能撑一会儿，下一轮再试
		return
	}

	// 一律先做一次同源 fetch 探活（约 0.5 秒，不导航）。
	// 探活就够判断"页面还能不能直接访问"，不需要像以前那样每 20 分钟主动导航一次
	// —— 每次导航都是一次新的挑战判定，正是保活通过率低的来源。
	if err := session.probe(); err == nil {
		touchSession(session)
		keepAliveFails.Store(0)
		return
	}

	// 探活失败：页面已经掉进挑战，必须重新过一次（这一步会导航）。
	// 但如果正在冷却，就别急着撞墙——导航本身就是"高风险信号"。
	if d := solveCoolDown(); d > 0 {
		logrus.Debugf("[shindan] 探活失败，但处于挑战冷却（还剩 %v），跳过本轮", d.Round(time.Second))
		return
	}
	// 探活失败：当前会话已经被打上"不良记录"，继续在它上面续期通过率很低。
	// 直接关掉、换一份干净 profile 重新过挑战（冷启动实测成功率高得多）。
	logrus.Infof("[shindan] 探活失败，换新会话重新过验证")
	session.close()
	session = nil
	clearSessionSnapshot()
	if _, err := solveFreshLocked(); err != nil {
		n := keepAliveFails.Add(1)
		logrus.Warnf("[shindan] 保活续期失败（连续 %d 次）: %v", n, err)
		return
	}
	keepAliveFails.Store(0)
}

// humanWarmup 在页面里做几秒"真人"动作：随机鼠标移动 + 少量滚动。
//
// Cloudflare 的 managed challenge 除了 JS 还会看行为信号；纯导航 + 干等着
// 容易被打回"验证中"，加点鼠标轨迹通过率明显更高（有头无头都有效）。
func (s *browserSession) humanWarmup() {
	rnd := rand.New(rand.NewSource(time.Now().UnixNano()))
	x, y := 320.0+rnd.Float64()*480, 240.0+rnd.Float64()*360
	for i := 0; i < 6; i++ {
		x += rnd.Float64()*120 - 60
		y += rnd.Float64()*120 - 60
		if x < 20 {
			x = 20
		}
		if y < 20 {
			y = 20
		}
		_, _ = s.call("Input.dispatchMouseEvent", map[string]any{
			"type": "mouseMoved", "x": x, "y": y, "buttons": 0,
		})
		time.Sleep(time.Duration(60+rnd.Intn(120)) * time.Millisecond)
	}
	_, _ = s.call("Input.dispatchMouseWheel", map[string]any{
		"type": "mouseWheel", "x": x, "y": y, "deltaX": 0, "deltaY": 180,
	})
	time.Sleep(300 * time.Millisecond)
	_, _ = s.call("Input.dispatchMouseWheel", map[string]any{
		"type": "mouseWheel", "x": x, "y": y, "deltaX": 0, "deltaY": -120,
	})
}

// clickTurnstileIfPresent 如果页面上出现了 Cloudflare 的 Turnstile 组件，
// 就在它中间点一下（真实鼠标事件）。挑战卡在"验证中"时，这一步常常能救回来。
func (s *browserSession) clickTurnstileIfPresent() bool {
	doc, err := s.call("DOM.getDocument", map[string]any{"depth": 0})
	if err != nil {
		return false
	}
	root, _ := doc["root"].(map[string]any)
	nodeID, _ := root["nodeId"].(float64)
	if nodeID == 0 {
		return false
	}
	q, err := s.call("DOM.querySelector", map[string]any{
		"nodeId": int(nodeID), "selector": `iframe[src*="challenges.cloudflare.com"]`,
	})
	if err != nil {
		return false
	}
	nid, _ := q["nodeId"].(float64)
	if nid == 0 {
		return false
	}
	box, err := s.call("DOM.getBoxModel", map[string]any{"nodeId": int(nid)})
	if err != nil {
		return false
	}
	model, _ := box["model"].(map[string]any)
	content, _ := model["content"].([]any)
	if len(content) != 8 {
		return false
	}
	var xs, ys []float64
	for i, v := range content {
		f, _ := v.(float64)
		if i%2 == 0 {
			xs = append(xs, f)
		} else {
			ys = append(ys, f)
		}
	}
	if len(xs) < 4 || len(ys) < 4 {
		return false
	}
	cx := (xs[0] + xs[2]) / 2
	cy := (ys[0] + ys[2]) / 2
	_, _ = s.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": cx, "y": cy})
	time.Sleep(120 * time.Millisecond)
	_, _ = s.call("Input.dispatchMouseEvent", map[string]any{
		"type": "mousePressed", "x": cx, "y": cy, "button": "left", "clickCount": 1,
	})
	time.Sleep(60 * time.Millisecond)
	_, _ = s.call("Input.dispatchMouseEvent", map[string]any{
		"type": "mouseReleased", "x": cx, "y": cy, "button": "left", "clickCount": 1,
	})
	logrus.Infof("[shindan] 检测到 Turnstile 组件，已在 (%.0f,%.0f) 点击", cx, cy)
	return true
}

// probe 用一次同源 fetch 判断页面是否仍可直接访问（不触发导航）。
func (s *browserSession) probe() error {
	out, err := s.evalString(`(async function(){
		const ctl = new AbortController();
		const timer = setTimeout(function(){ ctl.abort(); }, 8000);
		try {
			const r = await fetch('https://shindanmaker.com/162207', {credentials:'include', redirect:'follow', signal: ctl.signal});
			const t = await r.text();
			const challenge = t.indexOf('_cf_chl_opt') >= 0 || t.indexOf('Just a moment') >= 0;
			return JSON.stringify({status:r.status, form:t.indexOf('shindanForm')>=0, challenge:challenge});
		} catch (e) { return JSON.stringify({err:String(e)}); }
		finally { clearTimeout(timer); }
	})()`)
	if err != nil {
		return err
	}
	var p struct {
		Status    int    `json:"status"`
		Form      bool   `json:"form"`
		Challenge bool   `json:"challenge"`
		Err       string `json:"err"`
	}
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		return fmt.Errorf("探活结果无法解析: %s", out)
	}
	if p.Err != "" {
		return errors.New(p.Err)
	}
	if p.Challenge || !p.Form {
		return errors.New("页面需要重新验证")
	}
	// GET 过之后页面里的表单 token 可能已轮换，下一次提交前必须重新导航
	s.probed = true
	return nil
}

// persistClearance 把当前会话的 cookie 存起来（供下次启动直接复用）。
func (s *browserSession) persistClearance() {
	ck, err := s.call("Network.getAllCookies", nil)
	if err != nil {
		return
	}
	list, _ := ck["cookies"].([]any)
	var parts []string
	hasClearance := false
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		val, _ := m["value"].(string)
		if name == "" {
			continue
		}
		if name == "cf_clearance" {
			hasClearance = true
		}
		parts = append(parts, name+"="+val)
	}
	if !hasClearance {
		return
	}
	saveClearance(strings.Join(parts, "; "), ensureUA())
}

// HasSession 报告是否已有可复用的浏览器会话（给"首次较慢"的提示用）。
func HasSession() bool {
	// 用原子快照：Warmup 会长时间持 sessMu（启动浏览器 + 等挑战），
	// 这里若也去抢锁，所有用户命令都会被阻塞几十秒。
	last := lastUsedUnix.Load()
	if last == 0 {
		return false
	}
	return sessionAlive.Load() && time.Since(time.Unix(last, 0)) <= sessionIdle
}

func probeDevTools(base string) bool {
	client := &http.Client{Timeout: 3 * time.Second}
	for i := 0; i < 10; i++ {
		resp, err := client.Get(base + "/json/version")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				return true
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}

// applyClearance 把缓存里的 cookie 注入浏览器（省一次过挑战）。
func (s *browserSession) applyClearance(c *clearance) {
	if c == nil || c.Cookie == "" {
		return
	}
	// 过期的 cf_clearance 不要注入：CF 看到"无效凭证"比没凭证更容易直接给交互式挑战
	if time.Since(c.At) > 25*time.Minute {
		logrus.Debugf("[shindan] 凭证已 %v，跳过注入", time.Since(c.At).Round(time.Minute))
		return
	}
	var cookies []map[string]any
	for _, kv := range strings.Split(c.Cookie, ";") {
		kv = strings.TrimSpace(kv)
		if kv == "" {
			continue
		}
		name, val, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			continue
		}
		cookies = append(cookies, map[string]any{
			"name": name, "value": val, "domain": ".shindanmaker.com", "path": "/",
		})
	}
	if len(cookies) == 0 {
		return
	}
	if _, err := s.call("Network.setCookies", map[string]any{"cookies": cookies}); err != nil {
		logrus.Debugf("[shindan] 注入 cookie 失败: %v", err)
	}
}

// hasClearanceCookie 检查 cf_clearance 是否已经下发（不执行页面 JS）。
func (s *browserSession) hasClearanceCookie() bool {
	ck, err := s.call("Network.getAllCookies", nil)
	if err != nil {
		return false
	}
	list, _ := ck["cookies"].([]any)
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if name, _ := m["name"].(string); name == "cf_clearance" {
			return true
		}
	}
	return false
}
