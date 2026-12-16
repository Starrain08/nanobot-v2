//go:build live

package shindan

// 验证保活走"轻探测"路径：不导航也能确认页面可用，且会话保持存活。

import (
	"testing"
	"time"
)

func TestLiveKeepAliveProbe(t *testing.T) {
	if err := Warmup(); err != nil {
		t.Skipf("预热失败: %v", err)
	}
	if !HasSession() {
		t.Fatal("预热后应有会话")
	}
	t.Logf("凭证年龄: %v", clearanceAge().Round(time.Second))

	t0 := time.Now()
	KeepAlive()
	t.Logf("保活耗时: %v，仍有会话=%v", time.Since(t0).Round(time.Millisecond), HasSession())
	if !HasSession() {
		t.Fatal("保活不应把会话关掉")
	}
	// 保活后立刻取一次结果，确保页面仍然可用
	res, err := FetchViaBrowser(t.Context(), 162207, "保活后")
	if err != nil {
		t.Fatalf("保活后取数失败: %v", err)
	}
	t.Logf("结果: %.40s", res.Text)
	CloseBrowser()
}
