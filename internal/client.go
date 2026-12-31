package nb

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// DefaultBaseURL is the unified QQ bot OpenAPI host (changed on 2026-08-10).
const DefaultBaseURL = "https://api.bot.qq.com"

// TokenManager caches the app access token.
//
// The token lives 7200s; per the docs a refresh inside the last 60s yields a
// new token while the old one stays valid, so we refresh at expires_in-60.
type TokenManager struct {
	AppID  string
	Secret string
	http   *http.Client
	base   string

	mu     sync.RWMutex
	token  string
	expire time.Time
	// clock is injectable for tests.
	clock func() time.Time
}

// NewTokenManager builds a token manager.
func NewTokenManager(appID, secret, base string, hc *http.Client) *TokenManager {
	if base == "" {
		base = DefaultBaseURL
	}
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	return &TokenManager{AppID: appID, Secret: secret, http: hc, base: base, clock: time.Now}
}

// Get returns a valid token, refreshing it when needed.
func (m *TokenManager) Get(ctx context.Context) (string, error) {
	m.mu.RLock()
	tok, exp := m.token, m.expire
	m.mu.RUnlock()
	if tok != "" && m.clock().Before(exp.Add(-60*time.Second)) {
		return tok, nil
	}
	return m.refresh(ctx)
}

// Refresh forces a new token fetch.
func (m *TokenManager) Refresh(ctx context.Context) (string, error) { return m.refresh(ctx) }

func (m *TokenManager) refresh(ctx context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// double check after taking the write lock
	if m.token != "" && m.clock().Before(m.expire.Add(-60*time.Second)) {
		return m.token, nil
	}
	body, _ := json.Marshal(map[string]string{"appId": m.AppID, "clientSecret": m.Secret})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.base+"/app/getAppAccessToken", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("getAppAccessToken: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var ok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   string `json:"expires_in"`
	}
	var bad struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &ok); err != nil || ok.AccessToken == "" {
		_ = json.Unmarshal(raw, &bad)
		return "", fmt.Errorf("getAppAccessToken failed: code=%d message=%s", bad.Code, bad.Message)
	}
	ttl, _ := strconv.Atoi(ok.ExpiresIn)
	if ttl == 0 {
		ttl = 7200
	}
	m.token = ok.AccessToken
	m.expire = m.clock().Add(time.Duration(ttl) * time.Second)
	return m.token, nil
}

// Client is a minimal typed client for api.bot.qq.com.
type Client struct {
	Base  string
	HTTP  *http.Client
	Token *TokenManager
}

// NewClient builds a client.
func NewClient(base string, tm *TokenManager) *Client {
	if base == "" {
		base = DefaultBaseURL
	}
	return &Client{Base: base, HTTP: &http.Client{Timeout: 30 * time.Second}, Token: tm}
}

// Do performs one authenticated request and decodes the JSON body into out.
//
// The platform returns err_code inside a 200 response, so the body is always
// inspected before out is trusted.
func (c *Client) Do(ctx context.Context, method, path string, body interface{}, out interface{}) error {
	return c.do(ctx, method, path, body, out, nil)
}

// DoWithHeaders 与 Do 相同，但额外附加请求头（例如互动事件响应必需的
// X-Callback-AppID）。
func (c *Client) DoWithHeaders(ctx context.Context, method, path string, body interface{}, out interface{}, headers map[string]string) error {
	return c.do(ctx, method, path, body, out, headers)
}

func (c *Client) do(ctx context.Context, method, path string, body interface{}, out interface{}, headers map[string]string) error {
	tok, err := c.Token.Get(ctx)
	if err != nil {
		return err
	}
	var rdr io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "QQBot "+tok)
	for k, v := range headers {
		if k != "" && v != "" {
			req.Header.Set(k, v)
		}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		var e EmbeddedError
		if json.Unmarshal(raw, &e) == nil && e.ErrCode != 0 {
			return &e
		}
		return fmt.Errorf("%s %s: http %d: %s", method, path, resp.StatusCode, truncate(raw, 300))
	}
	if len(raw) == 0 {
		return nil
	}
	// err_code 可能出现在任何 200 响应里，即使调用方不关心响应体（out==nil，
	// 如 DELETE /media-images 这种管理接口）也必须先检查，否则错误会被吞掉。
	var probe struct {
		ErrCode int    `json:"err_code"`
		Message string `json:"message"`
		TraceID string `json:"trace_id"`
	}
	if json.Unmarshal(raw, &probe) == nil && probe.ErrCode != 0 {
		return &EmbeddedError{ErrCode: probe.ErrCode, Message: probe.Message, TraceID: probe.TraceID}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s %s: decode: %w (body=%s)", method, path, err, truncate(raw, 300))
	}
	return nil
}

func truncate(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "..."
}
