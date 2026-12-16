package guard

import "testing"

// TestRequireFullMemberList 声明式注册：插件自己登记命令，guard 不预设任何列表。
func TestRequireFullMemberList(t *testing.T) {
	if RequiresFullMemberList("娶群友") {
		t.Fatal("没有声明前不应该匹配任何命令")
	}

	RequireFullMemberList(`^娶群友\s*$`)
	if !RequiresFullMemberList("娶群友") {
		t.Fatal("声明后应当匹配")
	}
	if !RequiresFullMemberList("  娶群友 ") {
		t.Fatal("首尾空白应当被忽略")
	}
	if RequiresFullMemberList("娶群友 2") {
		t.Fatal("不该匹配带参数的形式")
	}

	// 多个插件各自追加
	RequireFullMemberList(`^随机群友$`)
	if !RequiresFullMemberList("随机群友") || !RequiresFullMemberList("娶群友") {
		t.Fatal("多次声明应当累加")
	}
	if got := len(GuardedPatterns()); got != 2 {
		t.Fatalf("GuardedPatterns = %d, want 2", got)
	}
}
