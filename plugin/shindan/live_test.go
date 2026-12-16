//go:build live

package shindan

// 真实站点验证：首次过挑战 + 复用会话再测一次（验证"cookie/会话复用"生效）。

import (
	"context"
	"testing"
	"time"
)

func TestLiveShindanReuse(t *testing.T) {
	c := New(Config{})
	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	defer cancel()

	t0 := time.Now()
	r1, err := c.shindan(ctx, 162207, "测试君")
	if err != nil {
		t.Skipf("站点不可用（%v），跳过", err)
	}
	t.Logf("first: %.60s (%v)", r1.Text, time.Since(t0).Round(time.Second))

	// 换一个名字（避免命中缓存）再测一次，验证会话复用
	t1 := time.Now()
	r2, err := c.shindan(ctx, 162207, "第二个名字")
	if err != nil {
		t.Fatalf("复用会话失败: %v", err)
	}
	t.Logf("second: %.60s (%v)", r2.Text, time.Since(t1).Round(time.Second))
	if r2.Text == "" && len(r2.Images) == 0 {
		t.Fatal("第二次结果为空")
	}
}
