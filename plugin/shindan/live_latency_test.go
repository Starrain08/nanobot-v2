//go:build live

package shindan

// 连续两次命令的延迟（模拟真实群里连发两条）。

import (
	"context"
	"testing"
	"time"
)

func TestLiveConsecutiveLatency(t *testing.T) {
	if err := Warmup(); err != nil {
		t.Skipf("预热失败: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Second)
	defer cancel()
	c := New(Config{})
	for i, name := range []string{"连发一号", "连发二号"} {
		t0 := time.Now()
		r, err := c.shindan(ctx, 162207, name)
		if err != nil {
			t.Fatalf("第 %d 次失败: %v", i+1, err)
		}
		t.Logf("第 %d 次: %v → %.40s", i+1, time.Since(t0).Round(time.Millisecond), r.Text)
	}
}
