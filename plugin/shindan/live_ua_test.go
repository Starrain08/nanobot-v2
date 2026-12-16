//go:build live

package shindan

import (
	"context"
	"testing"
)

// 确认 UA 是按本机浏览器版本生成的，并且能过挑战。
func TestLiveUAMatchesBrowser(t *testing.T) {
	t.Logf("UA = %s", ensureUA())
	res, err := FetchViaBrowser(context.Background(), 162207, "UA测试")
	if err != nil {
		t.Fatalf("取结果失败: %v", err)
	}
	t.Logf("结果: %.60s", res.Text)
}
