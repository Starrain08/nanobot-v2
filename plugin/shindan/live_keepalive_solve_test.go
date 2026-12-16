//go:build live

package shindan

// 保活"续期"成功率：已有会话上反复 warmPage（每次都是一次新导航 = 一次挑战判定），
// 统计通过率。这正是之前保活不稳定时走的路径。
//
//	go test -tags live ./plugin/shindan -run TestLiveKeepAliveReSolve -v -timeout 20m

import (
	"testing"
	"time"
)

func TestLiveKeepAliveReSolve(t *testing.T) {
	if err := Warmup(); err != nil {
		t.Fatalf("首次预热失败: %v", err)
	}
	sessMu.Lock()
	s := session
	sessMu.Unlock()
	if s == nil {
		t.Fatal("预热后没有会话")
	}

	rounds := 3
	ok := 0
	var total time.Duration
	for i := 0; i < rounds; i++ {
		if i > 0 {
			// 模拟生产节奏：两次续期之间隔一会儿，别把 Cloudflare 打烦
			time.Sleep(25 * time.Second)
		}
		start := time.Now()
		err := s.warmPage()
		cost := time.Since(start)
		if err == nil {
			ok++
			total += cost
			if perr := s.probe(); perr != nil {
				t.Logf("第 %d 轮 续期后探活失败: %v", i+1, perr)
				ok--
			}
		}
		t.Logf("第 %d 轮 续期 ok=%v 耗时=%v err=%v", i+1, err == nil, cost.Round(time.Millisecond), err)
	}
	avg := time.Duration(0)
	if ok > 0 {
		avg = (total / time.Duration(ok)).Round(time.Millisecond)
	}
	t.Logf("续期成功率 %d/%d，平均 %v", ok, rounds, avg)
	CloseBrowser()
	if ok*10 < rounds*9 {
		t.Fatalf("续期成功率太低：%d/%d", ok, rounds)
	}
}
