//go:build windows

package aifalse

import (
	"testing"
	"time"
)

// 温度/利用率采集：真实环境验证 + 缓存生效。
func TestSysInfoTiming(t *testing.T) {
	t0 := time.Now()
	si := readSysInfo()
	first := time.Since(t0)
	t0 = time.Now()
	si2 := readSysInfo()
	second := time.Since(t0)
	t.Logf("首次 %v，二次 %v", first.Round(time.Millisecond), second.Round(time.Millisecond))
	t.Logf("GPU=%q util=%.1f temp=%.1f cpuTemp=%.1f", si.GPU.Name, si.GPU.Util, si.GPU.Temp, si.CPUTemp)
	if si.GPU.Name == "" {
		t.Skip("本机没有可用显卡信息")
	}
	if !si.GPU.HasUtil || si.GPU.Temp <= 0 {
		t.Fatal("应能拿到 GPU 利用率与温度")
	}
	if si2.GPU.Name != si.GPU.Name {
		t.Fatal("缓存后结果应一致")
	}
	// 缓存命中时第二次不应该比第一次慢（网络/PowerShell 抖动留 100ms 余量）
	if second > first+100*time.Millisecond {
		t.Fatalf("第二次应命中缓存，首次 %v 二次 %v", first, second)
	}
}
