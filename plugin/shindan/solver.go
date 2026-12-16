package shindan

// FlareSolverr / Byparr 适配层。
//
// 设置 NB_SHINDAN_SOLVER=http://127.0.0.1:8191 后，测定不再自己开浏览器，
// 而是把"过 Cloudflare"交给一个专门的服务（FlareSolverr 或其兼容实现 Byparr），
// 这是社区公认最稳的做法：它们维护浏览器池、会话与 clearance 缓存。
//
// 只用到三个命令：
//   sessions.create  建一个持久会话（cookie 复用）
//   request.get      打开页面（由它解挑战，返回渲染后的 HTML）
//   request.post     提交表单
//
// 注意：请求体里 postData 是 urlencoded 字符串，和浏览器表单提交等价。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const solverSession = "shindan"

// SolverClient 是 FlareSolverr 兼容网关的客户端。
type SolverClient struct {
	base string
	hc   *http.Client

	mu      sync.Mutex
	created bool
}

// solverURL 读取配置；为空表示不走外部网关。
func solverURL() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("NB_SHINDAN_SOLVER")), "/")
}

// NewSolver 构造客户端。
func NewSolver(base string) *SolverClient {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	return &SolverClient{
		base: base,
		hc:   &http.Client{Timeout: 150 * time.Second},
	}
}

type solverSolution struct {
	URL       string `json:"url"`
	Status    int    `json:"status"`
	Response  string `json:"response"`
	UserAgent string `json:"userAgent"`
}

type solverResponse struct {
	Status   string          `json:"status"`
	Message  string          `json:"message"`
	Solution *solverSolution `json:"solution"`
}

func (s *SolverClient) call(ctx context.Context, payload map[string]any) (*solverResponse, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.base+"/v1", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接过盾服务失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	var out solverResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("过盾服务返回无法解析（HTTP %d）: %.120s", resp.StatusCode, string(raw))
	}
	if out.Status != "ok" {
		return &out, fmt.Errorf("过盾服务返回错误: %s", out.Message)
	}
	return &out, nil
}

// ensureSession 建一个持久会话；已建过就跳过。
func (s *SolverClient) ensureSession(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.created {
		return nil
	}
	_, err := s.call(ctx, map[string]any{
		"cmd": "sessions.create", "session": solverSession, "session_ttl_minutes": 120,
	})
	if err != nil {
		// 会话已存在也算可用
		if strings.Contains(strings.ToLower(err.Error()), "already") {
			s.created = true
			return nil
		}
		return err
	}
	s.created = true
	return nil
}

// ResetSession 丢弃会话（出错后重建用）。
func (s *SolverClient) ResetSession() {
	s.mu.Lock()
	s.created = false
	s.mu.Unlock()
}

func (s *SolverClient) get(ctx context.Context, url string) (string, error) {
	if err := s.ensureSession(ctx); err != nil {
		return "", err
	}
	out, err := s.call(ctx, map[string]any{
		"cmd": "request.get", "url": url, "session": solverSession, "maxTimeout": 120000,
	})
	if err != nil {
		s.ResetSession()
		return "", err
	}
	if out.Solution == nil {
		return "", fmt.Errorf("过盾服务没有返回页面内容")
	}
	return out.Solution.Response, nil
}

func (s *SolverClient) post(ctx context.Context, url, form string) (string, error) {
	if err := s.ensureSession(ctx); err != nil {
		return "", err
	}
	out, err := s.call(ctx, map[string]any{
		"cmd": "request.post", "url": url, "postData": form,
		"session": solverSession, "maxTimeout": 120000,
	})
	if err != nil {
		s.ResetSession()
		return "", err
	}
	if out.Solution == nil {
		return "", fmt.Errorf("过盾服务没有返回提交结果")
	}
	return out.Solution.Response, nil
}

// Shindan 通过外部网关跑一次测定。
func (s *SolverClient) Shindan(ctx context.Context, id int64, name string) (*Result, error) {
	pageURL := fmt.Sprintf("https://shindanmaker.com/%d", id)
	html, err := s.get(ctx, pageURL)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(html, "shindanForm") {
		return nil, fmt.Errorf("过盾服务打开的页面不是测定页（可能仍在挑战）")
	}

	seed := fmt.Sprintf("%d%d%d", time.Now().Year(), time.Now().Month(), time.Now().Day())
	form := "user_input_value_1=" + urlQueryEscape(name+seed) +
		"&randname=" + urlQueryEscape("名無しのR") +
		"&type=name&_token="

	out, err := s.post(ctx, pageURL, form)
	if err != nil {
		return nil, err
	}
	res, err := parseResult([]byte(out), seed)
	if err != nil {
		return nil, err
	}
	return res, nil
}

// urlQueryEscape 用 net/url 的规则转义表单值。
func urlQueryEscape(s string) string {
	var b strings.Builder
	for _, r := range []byte(s) {
		switch {
		case r == ' ':
			b.WriteByte('+')
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.' || r == '~':
			b.WriteByte(r)
		default:
			fmt.Fprintf(&b, "%%%02X", r)
		}
	}
	return b.String()
}
