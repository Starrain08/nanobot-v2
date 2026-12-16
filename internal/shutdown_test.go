package nb

import (
	"sync"
	"testing"
)

// TestShutdownHooksRunOnceAndIsolatePanics 守住 RunShutdown 的三条契约：
//
//  1. 后注册的先执行（LIFO，和 defer 的直觉一致）；
//  2. 重复调用只生效一次（main 里可能既 defer 又显式调用）；
//  3. 单个钩子 panic 不能挡住其余钩子——清理一个资源失败，别的资源仍要释放。
func TestShutdownHooksRunOnceAndIsolatePanics(t *testing.T) {
	resetShutdownForTest()

	var (
		mu    sync.Mutex
		order []string
	)
	add := func(name string) func() {
		return func() {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
		}
	}
	RegisterShutdown(add("first"))
	RegisterShutdown(func() { panic("boom") })
	RegisterShutdown(add("third"))
	RegisterShutdown(nil) // 必须被忽略

	RunShutdown()
	RunShutdown() // 幂等：不应重复执行

	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 {
		t.Fatalf("hooks ran %d times, want 2 (once each): %v", len(order), order)
	}
	if order[0] != "third" || order[1] != "first" {
		t.Fatalf("hook order = %v, want [third first] (LIFO)", order)
	}
}

func resetShutdownForTest() {
	shutdownMu.Lock()
	shutdownFns = nil
	shutdownMu.Unlock()
	shutdownOnce = sync.Once{}
}
