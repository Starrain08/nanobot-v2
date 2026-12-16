// Package shindan 基于 https://shindanmaker.com 的测定功能。
//
// 上游（AnimeAPI/shindanmaker）用全局变量存 cookie/token，且只发一个 UA，
// 站点加上 Cloudflare 挑战后必然走到 "刷新 cookie 时发生错误"：
// 挑战页不会下发 _session，代码却把"没有 Set-Cookie"当成错误。
//
// 这里重写为：
//   - 每个客户端自带 cookiejar，无全局状态；
//   - 明确识别 Cloudflare 挑战（Cf-Mitigated / 挑战页特征），给出可操作提示；
//   - 支持从 bots.yaml / 环境变量 / 文件注入浏览器 cookie（cf_clearance），
//     这是目前唯一稳定绕过挑战的办法（社区插件同样是让用户配 cookie）；
//   - 结果按 (id,名字,日期) 缓存，减少请求。
package shindan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	xpath "github.com/antchfx/htmlquery"
	"github.com/sirupsen/logrus"
	"golang.org/x/net/html"
)

// ErrChallenge 表示请求被 Cloudflare 人机验证拦截。
var ErrChallenge = errors.New("shindanmaker 触发 Cloudflare 人机验证（站点要求浏览器 JS 与 cf_clearance）")

const userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// Config 是客户端配置。
type Config struct {
	// Cookie 是浏览器里复制出来的整条 Cookie（关键是 cf_clearance 和 _session）。
	// 为空时退回环境变量 NB_SHINDAN_COOKIE，再退回 data/shindan/cookie.txt。
	Cookie string
	// BaseURL 默认 https://shindanmaker.com，仅测试时替换。
	BaseURL string
	// Timeout 单次请求超时，默认 20s。
	Timeout time.Duration
	// Proxy 是 http/https/socks5 代理地址（环境变量 NB_SHINDAN_PROXY）。
	// 站点对国内直连一律 Cloudflare 挑战，走海外代理是可行解之一。
	Proxy string
}

// Client 是一个并发安全的测定客户端。
type Client struct {
	base   string
	hc     *http.Client
	cookie string

	mu      sync.Mutex
	solver  *SolverClient
	ua      string
	proxyOn bool
	cache   map[string]cacheEntry
	// 站点表单 token（每个页面自带，随页面刷新）
	token string
}

type cacheEntry struct {
	text string
	imgs []string
	at   time.Time
}

// Result 是一次测定的结果。
type Result struct {
	Text   string
	Images []string
}

// New 构造客户端。
func New(cfg Config) *Client {
	base := cfg.BaseURL
	if base == "" {
		base = strings.TrimSpace(os.Getenv("NB_SHINDAN_BASE"))
	}
	if base == "" {
		base = "https://shindanmaker.com"
	}
	if cfg.Proxy == "" && os.Getenv("NB_SHINDAN_PROXY") != "" {
		cfg.Proxy = os.Getenv("NB_SHINDAN_PROXY")
	}
	to := cfg.Timeout
	if to <= 0 {
		to = 20 * time.Second
	}
	jar, _ := cookiejar.New(nil)
	proxy := strings.TrimSpace(cfg.Proxy)
	if proxy == "" {
		proxy = strings.TrimSpace(os.Getenv("NB_SHINDAN_PROXY"))
	}
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment}
	if proxy != "" {
		if pu, err := url.Parse(proxy); err == nil {
			transport.Proxy = http.ProxyURL(pu)
		}
	}
	c := &Client{
		base:    strings.TrimRight(base, "/"),
		hc:      &http.Client{Jar: jar, Timeout: to, Transport: transport},
		cookie:  resolveCookie(cfg.Cookie),
		cache:   make(map[string]cacheEntry),
		proxyOn: proxy != "",
		ua:      ensureUA(),
		solver:  NewSolver(solverURL()),
	}
	return c
}

// resolveCookie 依次尝试：显式配置 → 环境变量 → data 目录文件。
func resolveCookie(explicit string) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return s
	}
	if s := strings.TrimSpace(os.Getenv("NB_SHINDAN_COOKIE")); s != "" {
		return s
	}
	candidates := []string{
		filepath.Join("data", "shindan", "cookie.txt"),
		filepath.Join("data", "Control", "shindan_cookie.txt"),
	}
	for _, p := range candidates {
		if b, err := os.ReadFile(p); err == nil {
			if s := strings.TrimSpace(string(b)); s != "" {
				return s
			}
		}
	}
	return ""
}

// HasCookie 说明当前是否有可用于绕过挑战的 cookie。
func (c *Client) HasCookie() bool { return c.cookie != "" }

func (c *Client) newRequest(method, rawURL string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequest(method, rawURL, body)
	if err != nil {
		return nil, err
	}
	ua := c.ua
	if ua == "" {
		ua = userAgent
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "ja,en-US;q=0.9,en;q=0.8")
	req.Header.Set("Upgrade-Insecure-Requests", "1")
	req.Header.Set("Sec-Fetch-Dest", "document")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Site", "none")
	if c.cookie != "" && req.Header.Get("Cookie") == "" {
		req.Header.Set("Cookie", c.cookie)
	}
	return req, nil
}

// isChallenge 判断响应是否是 Cloudflare 挑战页。
func isChallenge(resp *http.Response, body []byte) bool {
	if strings.EqualFold(resp.Header.Get("Cf-Mitigated"), "challenge") {
		return true
	}
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusServiceUnavailable {
		s := string(body)
		if strings.Contains(s, "Just a moment") || strings.Contains(s, "_cf_chl_opt") ||
			strings.Contains(s, "challenges.cloudflare.com") || strings.Contains(s, "cf-challenge") {
			return true
		}
	}
	return false
}

// Diagnose 发起一次轻量探测，返回可读结论（给 /测定诊断 用）。
func (c *Client) Diagnose() string {
	extra := "直连"
	if c.proxyOn {
		extra = "走代理"
	}
	req, err := c.newRequest(http.MethodGet, c.base+"/162207", nil)
	if err != nil {
		return "构造请求失败: " + err.Error()
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return extra + " 网络错误: " + err.Error()
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case isChallenge(resp, body):
		if c.HasCookie() {
			return extra + "：仍被 Cloudflare 挑战拦截，cookie 可能已过期，请重新复制或换代理"
		}
		return extra + "：被 Cloudflare 挑战拦截（managed challenge）。\n" +
			"常见原因：出口 IP 信誉低（云主机/RDP）、无 GPU 的渲染指纹、或浏览器指纹不一致。\n" +
			"可选办法：配置海外/住宅代理 NB_SHINDAN_PROXY（浏览器与 HTTP 会一起走它）、" +
			"配置浏览器 cookie（data/shindan/cookie.txt），或指向自建镜像（NB_SHINDAN_BASE）"
	case resp.StatusCode == http.StatusOK:
		if strings.Contains(string(body), "shindanForm") {
			return extra + "：正常，可以测定"
		}
		return "返回 200 但没有测定表单，站点结构可能变了"
	default:
		return fmt.Sprintf("%s：返回 %d", extra, resp.StatusCode)
	}
}

// Shindan 执行一次测定。id 是页面 URL 里的数字（如 /162207 → 162207）。
func (c *Client) Shindan(id int64, name string) (*Result, error) {
	// NB_SHINDAN_OFFLINE=1 只用于离线测试：不发网络、不开浏览器，直接回固定结果。
	// 生产环境不要设置。
	if os.Getenv("NB_SHINDAN_OFFLINE") != "" {
		return &Result{Text: "OFFLINE 测定结果：" + name}, nil
	}
	return c.shindan(context.Background(), id, name)
}

func (c *Client) shindan(ctx context.Context, id int64, name string) (*Result, error) {
	// 配了 NB_SHINDAN_SOLVER 就交给外部过盾服务（FlareSolverr/Byparr），
	// 这是最稳的路径：它自己维护浏览器池、会话与 clearance 缓存。
	if base := solverURL(); base != "" {
		res, err := c.solver.Shindan(ctx, id, name)
		if err == nil {
			c.toCache(id, name, res)
			return res, nil
		}
		logrus.Warnf("[shindan] 过盾服务失败，回退本地浏览器: %v", err)
	}

	if r, ok := c.fromCache(id, name); ok {
		return r, nil
	}
	pageURL := fmt.Sprintf("%s/%d", c.base, id)

	// 1) 取页面（顺手拿 cookie 与 _token）
	req, err := c.newRequest(http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	_ = resp.Body.Close()
	if isChallenge(resp, body) {
		// 自动用 headless Edge 过一次挑战，然后重试一次
		if strings.Contains(c.base, "shindanmaker.com") && !c.proxyOn {
			return c.viaBrowser(ctx, id, name)
		}
		return nil, ErrChallenge
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("打开测定页失败：HTTP %d", resp.StatusCode)
	}
	token, err := parseToken(body)
	if err != nil {
		// 页面的 token 由 JS 填充，纯 HTTP 拿不到 → 交给浏览器
		return c.viaBrowser(ctx, id, name)
	}

	// 2) 提交表单
	seed := fmt.Sprintf("%d%d%d", time.Now().Year(), time.Now().Month(), time.Now().Day())
	payload := &bytes.Buffer{}
	w := multipart.NewWriter(payload)
	_ = w.WriteField("_token", token)
	_ = w.WriteField("user_input_value_1", name+seed)
	_ = w.WriteField("randname", "名無しのR")
	_ = w.WriteField("type", "name")
	_ = w.Close()

	req, err = c.newRequest(http.MethodPost, pageURL, payload)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Referer", pageURL)
	req.Header.Set("Origin", c.base)
	resp, err = c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if isChallenge(resp, out) {
		return nil, ErrChallenge
	}

	res, err := parseResult(out, seed)
	if err != nil {
		return nil, err
	}
	c.toCache(id, name, res)
	return res, nil
}

// viaBrowser 用无头浏览器跑一次（会自动过 Cloudflare），结果进缓存。
func (c *Client) viaBrowser(ctx context.Context, id int64, name string) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	bctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	res, err := FetchViaBrowser(bctx, id, name)
	if err != nil {
		logrus.Warnf("[shindan] 浏览器取结果失败: %v", err)
		// 保留原始原因，方便 /测定诊断 和日志区分"没装浏览器/端口起不来/挑战超时"
		return nil, fmt.Errorf("%w: %v", ErrChallenge, err)
	}
	c.toCache(id, name, res)
	return res, nil
}

func parseToken(body []byte) (string, error) {
	doc, err := xpath.Parse(bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("解析页面失败: %w", err)
	}
	if n := xpath.FindOne(doc, `//input[@name="_token"]`); n != nil {
		if v := xpath.SelectAttr(n, "value"); v != "" {
			return v, nil
		}
	}
	// 退回旧结构：#shindanForm 下第一个 input
	if n := xpath.FindOne(doc, `//*[@id="shindanForm"]/input`); n != nil {
		if v := xpath.SelectAttr(n, "value"); v != "" {
			return v, nil
		}
	}
	return "", errors.New("页面里找不到 _token（站点结构可能变了）")
}

func parseResult(body []byte, seed string) (*Result, error) {
	doc, err := xpath.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("解析结果失败: %w", err)
	}
	node := xpath.FindOne(doc, `//*[@id="shindanResult"]`)
	if node == nil {
		return nil, errors.New("没有找到测定结果（可能被限流或页面结构变化）")
	}
	res := &Result{}
	var text strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			text.WriteString(n.Data)
		case html.ElementNode:
			if n.Data == "img" {
				for _, a := range n.Attr {
					if a.Key == "src" && a.Val != "" {
						res.Images = append(res.Images, a.Val)
					}
				}
			}
			if n.Data == "br" {
				text.WriteString("\n")
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(node)
	res.Text = strings.TrimSpace(strings.ReplaceAll(text.String(), seed, ""))
	if res.Text == "" && len(res.Images) == 0 {
		return nil, errors.New("结果为空")
	}
	return res, nil
}

func (c *Client) cacheKey(id int64, name string) string {
	return fmt.Sprintf("%d|%s|%s", id, name, time.Now().Format("20060102"))
}

func (c *Client) fromCache(id int64, name string) (*Result, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.cache[c.cacheKey(id, name)]
	if !ok || time.Since(e.at) > 6*time.Hour {
		return nil, false
	}
	return &Result{Text: e.text, Images: e.imgs}, true
}

func (c *Client) toCache(id int64, name string, r *Result) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.cache) > 500 {
		c.cache = make(map[string]cacheEntry)
	}
	c.cache[c.cacheKey(id, name)] = cacheEntry{text: r.Text, imgs: r.Images, at: time.Now()}
}

// HasSession 转发到常驻浏览器会话状态。
func (c *Client) HasSession() bool { return HasSession() }

// SelfCheck 用**插件真实的取数流程**（浏览器过挑战 + 解析结果）做一次自检。
//
// 之前 Diagnosis 只发一个 HTTP GET，必然吃 403 挑战页，结论没用；
// 这里直接跑一次真实测定，能真正回答"按插件流程能不能绕过 CF"。
func (c *Client) SelfCheck(ctx context.Context) (ok bool, elapsed time.Duration, reason string) {
	if findEdge() == "" {
		return false, 0, "未找到 Edge/Chrome"
	}
	if ctx == nil {
		ctx = context.Background()
	}
	start := time.Now()
	var res *Result
	var err error
	if base := solverURL(); base != "" {
		res, err = NewSolver(base).Shindan(ctx, 162207, "自检")
	} else {
		res, err = FetchViaBrowser(ctx, 162207, "自检")
	}
	elapsed = time.Since(start)
	if err != nil {
		return false, elapsed, shortReason(err)
	}
	if res.Text == "" && len(res.Images) == 0 {
		return false, elapsed, "结果为空"
	}
	return true, elapsed, ""
}

// shortReason 把错误压成一句人话（诊断回复要简练）。
func shortReason(err error) string {
	s := err.Error()
	switch {
	case strings.Contains(s, "挑战超时"):
		return "挑战超时"
	case strings.Contains(s, "找不到 Edge"):
		return "未找到浏览器"
	case strings.Contains(s, "调试端口"):
		return "浏览器启动失败"
	case strings.Contains(s, "context"):
		return "超时"
	}
	if len([]rune(s)) > 40 {
		return string([]rune(s)[:40]) + "…"
	}
	return s
}

// ModeLabel 返回当前浏览器模式，供诊断展示。
func (c *Client) ModeLabel() string {
	if headfulRequested() {
		return "有头"
	}
	return "headless"
}

// ResetClientCache 清掉内存结果缓存（测试/诊断用）。
func ResetClientCache() {
	client.mu.Lock()
	client.cache = map[string]cacheEntry{}
	client.mu.Unlock()
}
