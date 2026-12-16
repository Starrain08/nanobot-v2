package nb

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

// TestSaveSerialized 守住 IDMap.Save 的串行化。
//
// 旧实现只在复制快照时持读锁，写 tmp + rename 在锁外；两个并发 Save 会同时写
// 同一个 ids.json.tmp，Windows 上 rename 直接报 file in use（本地实测命中），
// POSIX 上则可能互相覆盖。后台保存协程与显式 Save（demo/tooling）都可能并发。
func TestSaveSerialized(t *testing.T) {
	m, err := OpenIDMap(filepath.Join(t.TempDir(), "ids.json"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		m.IID("member", fmt.Sprintf("U%d", i))
	}

	const workers = 8
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			if err := m.Save(); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(errs) > 0 {
		t.Fatalf("并发 Save 出现 %d 个错误，首个: %v", len(errs), errs[0])
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestMsgIDsNotPersisted 守住"临时消息映射不落盘、也不触发保存"。
//
// 消息 id 只在被动窗口（最长 60 分钟）内有用，重启后必然失效。旧实现把它们
// 一并写进 idmap.json，且每条入站消息都置 dirty → 高流量下每条消息都触发整份
// 文件重写（本地 20k 条实测 178ms/次）。现在只持久化 person/group 等长期映射。
func TestMsgIDsNotPersisted(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ids.json")
	m, err := OpenIDMap(p)
	if err != nil {
		t.Fatal(err)
	}
	keep := m.IID("member", "U_KEEP")
	drop := m.PutMsg("MSG_EPHEMERAL")
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
	m.mu.RLock()
	dirty := m.dirty
	m.mu.RUnlock()
	if dirty {
		t.Fatal("PutMsg/Save 之后仍标记为 dirty：消息映射不应触发落盘")
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}

	m2, err := OpenIDMap(p)
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	if _, ok := m2.OID(drop); ok {
		t.Fatalf("临时消息 id %d 不应出现在持久化文件里", drop)
	}
	if got, ok := m2.OID(keep); !ok || got != "U_KEEP" {
		t.Fatalf("长期映射 U_KEEP 丢失: %q, ok=%v", got, ok)
	}
}
