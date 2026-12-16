package prefetch

// 手动诊断：go test ./internal/prefetch -run TestDiagMirrors -v -timeout 300s
// 会依次测每个镜像下载一个小文件，打印可用性与耗时，便于在不同网络环境下
// 挑选镜像顺序。默认跳过（加 DIAG_MIRRORS=1 才跑）。

import (
	"os"
	"testing"
	"time"
)

const diagFile = "McFish/articlesInfo.json"

func TestDiagMirrors(t *testing.T) {
	if os.Getenv("DIAG_MIRRORS") == "" {
		t.Skip("set DIAG_MIRRORS=1 to probe mirrors")
	}
	for _, m := range mirrors {
		t0 := time.Now()
		data, err := download(t.Context(), m+diagFile+"?inline=true")
		if err != nil {
			t.Logf("%-14s FAIL %v", short(m), err)
			continue
		}
		t.Logf("%-14s OK %d bytes in %s", short(m), len(data), time.Since(t0).Round(time.Millisecond))
	}
}

func short(u string) string {
	for _, p := range []string{"https://", "http://"} {
		if len(u) > len(p) && u[:len(p)] == p {
			u = u[len(p):]
		}
	}
	for i := 0; i < len(u); i++ {
		if u[i] == '/' {
			return u[:i]
		}
	}
	return u
}
