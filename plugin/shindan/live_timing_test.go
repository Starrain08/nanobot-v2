//go:build live

package shindan

// 计时验证"无感知"目标：
//   A. 预热（模拟开机后台）耗时
//   B. 预热后的用户命令耗时（应 ~5s）
//   C. 关掉会话再用持久 profile 重建（应能跳过挑战）

import (
	"context"
	"testing"
	"time"
)

func TestLiveTiming(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	c := New(Config{})

	t0 := time.Now()
	if err := Warmup(); err != nil {
		t.Skipf("预热失败: %v", err)
	}
	t.Logf("A 预热: %v", time.Since(t0).Round(time.Second))

	t1 := time.Now()
	r1, err := c.shindan(ctx, 162207, "预热后一号")
	if err != nil {
		t.Fatalf("预热后请求失败: %v", err)
	}
	t.Logf("B 预热后命令: %v → %.50s", time.Since(t1).Round(time.Second), r1.Text)

	CloseBrowser()
	time.Sleep(2 * time.Second)

	t2 := time.Now()
	r2, err := c.shindan(ctx, 162207, "重建后二号")
	if err != nil {
		t.Fatalf("重建后请求失败: %v", err)
	}
	t.Logf("C 关掉后重建: %v → %.50s", time.Since(t2).Round(time.Second), r2.Text)
}
