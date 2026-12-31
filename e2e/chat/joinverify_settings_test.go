package chat_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
	jv "github.com/FloatTech/NanoBot/v2/plugin/joinverify"
)

func TestJoinVerifySettingsCommands(t *testing.T) {
	h := newHarness(t)
	// 每个测试进程使用独立群，避免上一次运行留在 data/JoinVerify 的配置污染默认值断言。
	group := fmt.Sprintf("G_JV_SETTINGS_%d", time.Now().UnixNano())

	got := h.sayAs(t, group, "U_JV_ADM", "admin", "/入群验证禁言 开启", 5*time.Second)
	if got == "" || !strings.Contains(got, "入群禁言已开启") {
		t.Fatalf("开启入群禁言回复异常: %q", got)
	}
	got = h.sayAs(t, group, "U_JV_ADM", "admin", "/入群验证状态", 5*time.Second)
	if !strings.Contains(got, "入群禁言：开启") || !strings.Contains(got, "时限：600 秒") {
		t.Fatalf("状态未反映禁言/默认时限: %q", got)
	}
	got = h.sayAs(t, group, "U_JV_ADM", "admin", "/入群验证超时 120", 5*time.Second)
	if got == "" || !strings.Contains(got, "120 秒") {
		t.Fatalf("设置超时回复异常: %q", got)
	}
	got = h.sayAs(t, group, "U_JV_ADM", "admin", "/入群验证状态", 5*time.Second)
	if !strings.Contains(got, "时限：120 秒") || !strings.Contains(got, "入群禁言：开启") {
		t.Fatalf("状态未反映新时限: %q", got)
	}
	// 非法设置值应被拒绝，旧值保持。
	got = h.sayAs(t, group, "U_JV_ADM", "admin", "/入群验证超时 0", 5*time.Second)
	if !strings.Contains(got, "1~2592000") {
		t.Fatalf("非法超时时间未被拒绝: %q", got)
	}
	got = h.sayAs(t, group, "U_JV_ADM", "admin", "/入群验证禁言 关闭", 5*time.Second)
	if !strings.Contains(got, "入群禁言已关闭") {
		t.Fatalf("关闭入群禁言回复异常: %q", got)
	}
	// 普通成员不能修改设置。
	if got := h.sayAs(t, group, "U_JV_MEMBER", "member", "/入群验证禁言 开启", 2*time.Second); got != "" {
		t.Fatalf("普通成员不应能修改入群禁言: %q", got)
	}
}

func TestJoinVerifyJoinMuteAndUnmuteOnGiveUp(t *testing.T) {
	h := newHarness(t)
	jv.SetRetryDelayForTest(150 * time.Millisecond)
	defer jv.SetRetryDelayForTest(60 * time.Second)
	group := "G_JV_MUTE"

	for _, cmd := range []string{"/入群验证禁言 开启", "/开启入群验证"} {
		if got := h.sayAs(t, group, "U_JV_ADM2", "admin", cmd, 5*time.Second); got == "" {
			t.Skipf("无法执行 %s，跳过: %q", cmd, got)
		}
	}

	// 让题面 markdown 发送始终失败，走 abortAndRetry 放弃分支，验证最终会解除禁言。
	var mu sync.Mutex
	failChallenge := true
	h.fp.SendInterceptor = func(attempts int, r fakeplatform.Request) *fakeplatform.SendResult {
		mu.Lock()
		defer mu.Unlock()
		if failChallenge && strings.Contains(string(r.Body), "手性碳") && strings.Contains(string(r.Body), "markdown") {
			return &fakeplatform.SendResult{Status: 200, Body: map[string]interface{}{
				"err_code": 40034006, "message": "测试失败",
			}}
		}
		return nil
	}

	h.n++
	join, _ := json.Marshal(map[string]interface{}{
		"id": utilEvt("EVT_JMUTE"), "op": 0, "s": 1, "t": "GROUP_MEMBER_ADD",
		"d": map[string]interface{}{
			"timestamp": 1794896000, "group_openid": group, "member_openid": "U_JV_NEW",
		},
	})
	if err := h.bot.Feed(join); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(8 * time.Second)
	seenAdd, seenDel := false, false
	for time.Now().Before(deadline) && !(seenAdd && seenDel) {
		for _, r := range h.fp.Requests() {
			if r.Method != "POST" || !strings.HasSuffix(r.Path, "/restrict_chat_setting") {
				continue
			}
			var body struct {
				Members []struct {
					Op           string `json:"op"`
					MemberOpenID string `json:"member_openid"`
					MuteExpireAt string `json:"mute_expire_at"`
				} `json:"members"`
			}
			_ = json.Unmarshal(r.Body, &body)
			for _, m := range body.Members {
				if m.MemberOpenID == "U_JV_NEW" {
					if m.Op == "add" && m.MuteExpireAt != "" {
						seenAdd = true
					}
					if m.Op == "del" {
						seenDel = true
					}
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !seenAdd {
		t.Fatal("新成员入群没有发出禁言请求（op=add）")
	}
	if !seenDel {
		t.Fatal("题面连续发送失败放弃验证后没有解除禁言（op=del）")
	}
}

func utilEvt(prefix string) string {
	return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
}

// 未开启主动消息时，guard 在进入 joinverify handler 之前就拦截开启/测试命令；
// 关闭和状态查询不依赖主动消息，不应被门控。
func TestJoinVerifyEnableBlockedByGuardProactive(t *testing.T) {
	h := newHarness(t)
	h.fp.DenyProactive = true
	const group = "G_JV_PROACTIVE_GATE"

	got := h.sayAs(t, group, "U_JV_GATE_ADM", "admin", "/开启入群验证", 5*time.Second)
	if !strings.Contains(got, "该功能依赖主动消息") || !strings.Contains(got, "允许主动发送") {
		t.Fatalf("应由 guard 主动消息门控拦截并给出开启提示，实际: %q", got)
	}
	if strings.Contains(got, "入群验证已开启") {
		t.Fatalf("被拦截后不应开启验证: %q", got)
	}

	status := h.sayAs(t, group, "U_JV_GATE_ADM", "admin", "/入群验证状态", 5*time.Second)
	if !strings.Contains(status, "入群验证：关闭") {
		t.Fatalf("开启被拦截后状态仍应为关闭，实际: %q", status)
	}
}
