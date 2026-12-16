//go:build live

package shindan

// 各启动模式的实测对比：每次都用全新 profile，强制触发 Cloudflare 挑战。
//
//	go test -tags live ./plugin/shindan -run TestLiveModeBench -v -timeout 20m

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestLiveModeBench(t *testing.T) {
	modes := []string{"headless-sw", "headless-gpu", "headed-sw", "headed"}
	rounds := 2

	for _, mode := range modes {
		ok := 0
		var total time.Duration
		for i := 0; i < rounds; i++ {
			t.Setenv("NB_SHINDAN_MODE", mode)
			_ = ResetProfile()
			CloseBrowser()
			ResetClientCache()

			start := time.Now()
			err := Warmup()
			if err == nil {
				c, cancel := context.WithTimeout(context.Background(), 90*time.Second)
				_, err = FetchViaBrowser(c, 162207, fmt.Sprintf("基准%d", i))
				cancel()
			}
			cost := time.Since(start)
			if err == nil {
				ok++
				total += cost
			}
			t.Logf("mode=%s round=%d ok=%v cost=%v err=%v", mode, i, err == nil, cost.Round(time.Millisecond), err)
			CloseBrowser()
		}
		t.Logf("== %s: %d/%d 成功，成功平均耗时 %v", mode, ok, rounds, avg(total, ok))
	}
}

func avg(total time.Duration, n int) time.Duration {
	if n == 0 {
		return 0
	}
	return (total / time.Duration(n)).Round(time.Millisecond)
}
