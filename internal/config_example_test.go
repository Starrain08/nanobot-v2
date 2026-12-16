package nb_test

import (
	"os"
	"testing"

	"gopkg.in/yaml.v3"

	nb "github.com/FloatTech/NanoBot/v2/internal"
)

// TestExampleConfigParses 守住「开箱即用」这条路径。
//
// start.sh / start.bat 在缺少 bots.yaml 时会直接复制 bots.yaml.example，然后
// 提示用户填 app_id。模板一旦不是合法 YAML，用户填完也起不来——2026-12-06
// 就出现过 media_quota 被缩进到 data_dir 下面、整份模板解析失败（yaml: line 22:
// did not find expected key）。
//
// 这个用例放在 internal 而不是 cmd/nanobot：后者会连带初始化所有插件（control
// 会在 init 里下载素材），为了校验一份模板去下载 40MB 不值得。
func TestExampleConfigParses(t *testing.T) {
	raw, err := os.ReadFile("../bots.yaml.example")
	if err != nil {
		t.Fatalf("read bots.yaml.example: %v", err)
	}

	var cfgs []nb.Config
	if err := yaml.Unmarshal(raw, &cfgs); err != nil {
		t.Fatalf("bots.yaml.example 不是合法 YAML（复制成 bots.yaml 后启动会失败）: %v", err)
	}
	if len(cfgs) != 2 {
		t.Fatalf("bots.yaml.example: got %d bots, want 2", len(cfgs))
	}
	for i, c := range cfgs {
		if c.AppID == "" || c.Secret == "" {
			t.Fatalf("bot %d: app_id/secret 必须留在模板里（模板本身就是文档）", i)
		}
	}

	// 第二个 bot 覆盖 webhook 分支：缩进类回归通常先在这里暴露。
	got := cfgs[1]
	if got.Transport != "webhook" {
		t.Fatalf("bot 1: transport = %q, want webhook", got.Transport)
	}
	if got.Webhook == nil {
		t.Fatal("bot 1: webhook 段没有解析出来（检查缩进）")
	}
	if got.Webhook.Addr != ":8080" || got.Webhook.Path != "/qqbot" {
		t.Fatalf("bot 1: webhook = %+v", *got.Webhook)
	}
	if got.MediaQuota != 100 {
		t.Fatalf("bot 1: media_quota = %d, want 100（缩进回归会让它静默丢失）", got.MediaQuota)
	}
}
