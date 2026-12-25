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

// 主动消息门控声明：只匹配登记的命令，其他命令不受影响。
func TestRequireProactive(t *testing.T) {
	if RequiresProactive("开启入群验证") {
		t.Fatal("没有声明前不应该匹配任何主动消息命令")
	}
	RequireProactive(`^开启入群验证$`)
	if !RequiresProactive("开启入群验证") {
		t.Fatal("声明后应当匹配")
	}
	if !RequiresProactive("  开启入群验证  ") {
		t.Fatal("首尾空白应当被忽略")
	}
	if RequiresProactive("关闭入群验证") || RequiresProactive("入群验证状态") {
		t.Fatal("未声明的命令不应被主动消息门控拦截")
	}
	RequireProactive(`^在.*提醒大家`)
	if !RequiresProactive("在12月1日的8点0分时提醒大家开会") {
		t.Fatal("多次声明应当累加")
	}
	if got := len(ProactiveGuardedPatterns()); got < 2 {
		t.Fatalf("ProactiveGuardedPatterns = %d, want >= 2", got)
	}
}
