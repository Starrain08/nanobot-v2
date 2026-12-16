//go:build live

package shindan

import (
	"context"
	"testing"
	"time"
)

// 真实自检：应当"通过"，并且耗时合理。
func TestLiveSelfCheck(t *testing.T) {
	c := New(Config{})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	ok, cost, reason := c.SelfCheck(ctx)
	t.Logf("ok=%v cost=%v reason=%q mode=%s", ok, cost.Round(time.Millisecond), reason, c.ModeLabel())
	if !ok {
		t.Fatalf("自检失败: %s", reason)
	}
}
