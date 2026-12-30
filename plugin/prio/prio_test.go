package prio

// The priority table is derived from the import order in cmd/nanobot/main.go.
// These tests keep the embedded copy honest and the bands in the right order.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestRefInSync(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "cmd", "nanobot", "main.go"))
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	if string(src) != mainSource {
		t.Fatal("ref/main.go.txt 与 cmd/nanobot/main.go 不一致，请运行 go generate ./plugin/prio")
	}
}

func TestPrioritiesFollowImportOrder(t *testing.T) {
	p := Priorities()
	// 编号来自 main.go 的导入顺序（(index+1)*10），但只保留 control 注册过的服务：
	// 裸插件（echo/manage/manager/guard/prio）不参与，否则 control 的「服务列表」
	// 卡片会渲染出空白且禁用的一格。
	if got := p["manager"]; got != 30 {
		t.Fatalf("manager priority = %d, want 30（高优先级区第一个 control 插件）", got)
	}
	if got := p["breakrepeat"]; got != 50 {
		t.Fatalf("breakrepeat priority = %d, want 50", got)
	}
	if p["choose"] <= p["breakrepeat"] {
		t.Fatalf("choose(%d) should come after breakrepeat(%d)", p["choose"], p["breakrepeat"])
	}
	// 中优先级区按 main.go 顺序递增
	order := []string{"aifalse", "buckshot", "chat", "cpstory", "dish", "esign", "feedback", "fortune", "funny", "gif", "httpcat", "joinverify", "mcfish", "qqwife", "robbery", "roulette", "runcode", "score", "shindan", "tarot", "vuln", "wallet", "wife", "xiaotu", "base16384", "cybercat"}
	for i := 1; i < len(order); i++ {
		if p[order[i]] <= p[order[i-1]] {
			t.Fatalf("%s(%d) should come after %s(%d)", order[i], p[order[i]], order[i-1], p[order[i-1]])
		}
	}
	// 裸插件不该出现在优先级表里
	for _, bare := range []string{"echo", "manage", "guard", "prio"} {
		if v, ok := p[bare]; ok {
			t.Fatalf("%s 是裸插件，不应出现在 control 优先级表（got %d）", bare, v)
		}
	}
	if len(p) != 30 {
		t.Fatalf("优先级表 %d 项，want 30: %v", len(p), p)
	}
}

// TestControlServiceList: 名单必须和实际用 control.AutoRegister 的插件一致，
// 多了会让「服务列表」卡片出现空白项，少了会让插件优先级失效。
func TestControlServiceList(t *testing.T) {
	want := ControlServices()
	entries, err := os.ReadDir("..")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if name == "prio" {
			continue
		}
		files, _ := filepath.Glob(filepath.Join("..", name, "*.go"))
		registered := false
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				continue
			}
			if controlCall.MatchString(string(src)) {
				registered = true
				break
			}
		}
		if registered && !want[name] {
			t.Errorf("插件 %s 用了 control 注册，但不在 controlServices 名单里", name)
		}
		if !registered && want[name] {
			t.Errorf("插件 %s 在 controlServices 名单里，但并没有用 control 注册", name)
		}
	}
}

// controlCall 匹配"真的调用了 control.AutoRegister"，注释里提到不算。
var controlCall = regexp.MustCompile(`(?m)^[^/\n]*control\.(Auto)?Register\(`)

// TestControlPluginsImportPrio: 任何用 control 注册的插件都必须导入本包，
// 否则它的 init 早于 prio，control 会把优先级设成 10 并打
// "[control] 插件 X 不在ab记录中" —— 这个警告一出现，说明优先级表失效了。
func TestControlPluginsImportPrio(t *testing.T) {
	entries, err := os.ReadDir("..")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "prio" {
			continue
		}
		name := e.Name()
		files, _ := filepath.Glob(filepath.Join("..", name, "*.go"))
		var registers, imports bool
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				continue
			}
			if controlCall.MatchString(string(src)) {
				registers = true
			}
			if strings.Contains(string(src), "NanoBot/v2/plugin/prio") {
				imports = true
			}
		}
		if registers && !imports {
			t.Errorf("插件 %s 用 control 注册却没有导入 plugin/prio，优先级表不会生效", name)
		}
	}
}
