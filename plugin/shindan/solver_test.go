package shindan

// 用 httptest 模拟 FlareSolverr/Byparr，验证适配层的命令与解析。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func solverStub(t *testing.T, ok bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req map[string]any
		_ = json.Unmarshal(raw, &req)
		cmd, _ := req["cmd"].(string)

		page := `<!doctype html><html><body><form id="shindanForm"><input name="_token" value=""></form>` +
			`<div id="shindanResult"><div>结果：喜欢 的世界</div></div></body></html>`

		var out map[string]any
		switch cmd {
		case "sessions.create":
			out = map[string]any{"status": "ok", "message": "session created"}
		case "request.get", "request.post":
			if !ok {
				out = map[string]any{"status": "error", "message": "challenge failed"}
			} else {
				out = map[string]any{
					"status": "ok", "message": "Challenge solved successfully",
					"solution": map[string]any{"url": "https://shindanmaker.com/162207", "status": 200, "response": page},
				}
			}
		default:
			out = map[string]any{"status": "error", "message": "unknown cmd " + cmd}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
}

func TestSolverShindan(t *testing.T) {
	srv := solverStub(t, true)
	defer srv.Close()

	s := NewSolver(srv.URL)
	res, err := s.Shindan(context.Background(), 162207, "测试")
	if err != nil {
		t.Fatalf("过盾服务调用失败: %v", err)
	}
	if !strings.Contains(res.Text, "结果") {
		t.Fatalf("结果解析不对: %q", res.Text)
	}
	// 会话只应创建一次
	if !s.created {
		t.Fatal("应记录会话已创建")
	}
}

func TestSolverFailureResetsSession(t *testing.T) {
	srv := solverStub(t, false)
	defer srv.Close()

	s := NewSolver(srv.URL)
	_, err := s.Shindan(context.Background(), 162207, "测试")
	if err == nil {
		t.Fatal("应返回错误")
	}
	if s.created {
		t.Fatal("失败后应重置会话，便于下次重建")
	}
}

func TestSolverURLConfig(t *testing.T) {
	t.Setenv("NB_SHINDAN_SOLVER", " http://127.0.0.1:8191/ ")
	if got := solverURL(); got != "http://127.0.0.1:8191" {
		t.Fatalf("solverURL=%q", got)
	}
	t.Setenv("NB_SHINDAN_SOLVER", "")
	if got := solverURL(); got != "" {
		t.Fatalf("未配置时应为空，得到 %q", got)
	}
}

func TestURLQueryEscape(t *testing.T) {
	if got := urlQueryEscape("测试君 2026"); !strings.HasPrefix(got, "%E6%B5%8B") || !strings.HasSuffix(got, "+2026") {
		t.Fatalf("转义结果异常: %s", got)
	}
}
