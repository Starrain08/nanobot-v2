//go:build live

package shindan

// 稳定性实测：连续冷启动 5 轮（每轮全新 profile，强制过挑战），统计成功率。

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestLiveStability(t *testing.T) {
	rounds := 5
	ok := 0
	var worst time.Duration
	for i := 0; i < rounds; i++ {
		_ = ResetProfile()
		CloseBrowser()
		ResetClientCache()

		start := time.Now()
		err := Warmup()
		if err == nil {
			c, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			_, err = FetchViaBrowser(c, 162207, fmt.Sprintf("稳定%d", i))
			cancel()
		}
		cost := time.Since(start)
		if err == nil {
			ok++
			if cost > worst {
				worst = cost
			}
		}
		t.Logf("第 %d 轮 ok=%v 耗时=%v 模式=%s err=%v", i+1, err == nil, cost.Round(time.Millisecond), modeName(modeLevel.Load()), err)
		CloseBrowser()
	}
	t.Logf("成功 %d/%d，最慢 %v", ok, rounds, worst.Round(time.Millisecond))
	if ok*10 < rounds*9 {
		t.Fatalf("成功率太低：%d/%d", ok, rounds)
	}
}
