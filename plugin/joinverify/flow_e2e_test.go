package joinverify

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	zero "github.com/wdvxdr1123/ZeroBot"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
	_ "github.com/FloatTech/NanoBot/v2/plugin"
)

type jvHarness struct {
	bot *nb.Bot
	fp  *fakeplatform.Platform
	n   int
}

func newJVHarness(t *testing.T) *jvHarness {
	t.Helper()
	fp := fakeplatform.New()
	t.Cleanup(fp.Close)
	bot, err := nb.New(nb.Config{
		AppID: "9801", Secret: "s3cret", BaseURL: fp.URL(),
		DataDir: t.TempDir(), Transport: "none",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = bot.Close() })
	zero.Run(&zero.Config{
		CommandPrefix:  "",
		NickName:       []string{"nanobot"},
		Driver:         []zero.Driver{nb.NewDriver(bot)},
		MaxProcessTime: 2 * time.Minute,
	})
	time.Sleep(200 * time.Millisecond)
	return &jvHarness{bot: bot, fp: fp}
}

func (h *jvHarness) sayAs(t *testing.T, group, user, role, text string, wait time.Duration) string {
	t.Helper()
	h.n++
	msgID := fmt.Sprintf("MSG_JV_E2E_%d", h.n)
	if err := h.bot.Feed(fakeplatform.EventFullAs(group, user, role, text, msgID)); err != nil {
		t.Fatalf("feed %q: %v", text, err)
	}
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content  string `json:"content"`
			Markdown *struct {
				Content string `json:"content"`
			} `json:"markdown"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if body.Content != "" {
			return body.Content
		}
		if body.Markdown != nil {
			return body.Markdown.Content
		}
		return ""
	case <-time.After(wait):
		return ""
	}
}

func (h *jvHarness) interaction(t *testing.T, group, member, data string) {
	t.Helper()
	h.n++
	raw, err := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_JV_E2E_%d", h.n), "op": 0, "s": h.n, "t": "INTERACTION_CREATE",
		"d": map[string]interface{}{
			"id":                  fmt.Sprintf("INT_JV_E2E_%d", h.n),
			"type":                11,
			"scene":               "group",
			"chat_type":           1,
			"group_openid":        group,
			"group_member_openid": member,
			"timestamp":           "2026-12-31T10:05:21+08:00",
			"data": map[string]interface{}{
				"type": 11,
				"resolved": map[string]interface{}{
					"button_data": data, "button_id": data,
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.bot.Feed(raw); err != nil {
		t.Fatalf("feed interaction: %v", err)
	}
}

func (h *jvHarness) waitFor(substr string, timeout time.Duration) (string, bool) {
	deadline := time.After(timeout)
	for {
		select {
		case r := <-h.fp.Sent:
			raw := string(r.Body)
			if strings.Contains(raw, substr) {
				return raw, true
			}
		case <-deadline:
			return "", false
		}
	}
}

// 完整通过流程：按当前会话的真实答案选择 → 第一次提交回显 → 第二次提交判卷通过 →
// 会话被结束并回复“验证通过”。回归“确认后再次提交无响应”和判卷通过分支。
func TestJoinVerifyCorrectAnswerPasses(t *testing.T) {
	h := newJVHarness(t)
	group := fmt.Sprintf("G_JV_PASS_%d", time.Now().UnixNano())
	user := "U_JV_PASS"
	if got := h.sayAs(t, group, user, "admin", "/测试入群验证", 20*time.Second); got == "" {
		t.Fatal("测试入群验证没有回复")
	}
	gid := h.bot.IDs().IID("group", group)
	uid := h.bot.IDs().IID("member", user)
	key := sessionKey{gid: gid, uid: uid}
	var s *session
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		p.mu.Lock()
		s = p.sessions[key]
		p.mu.Unlock()
		if s != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if s == nil {
		t.Fatal("没有创建验证会话")
	}
	ch, _, _, _ := s.snapshot()
	if ch == nil || len(ch.Answer) < 2 {
		t.Fatalf("题目答案异常: %+v", ch)
	}
	// 清掉测试提示和题面消息，后面只读取判卷回复。
	for {
		select {
		case <-h.fp.Sent:
			continue
		case <-time.After(300 * time.Millisecond):
		}
		break
	}
	answers := make([]string, 0, len(ch.Answer))
	for _, c := range allCells() {
		if ch.Answer[c] {
			answers = append(answers, c)
		}
	}
	for _, c := range answers {
		h.interaction(t, group, user, "jv:"+s.token+":cell:"+c)
		time.Sleep(40 * time.Millisecond)
	}
	h.interaction(t, group, user, "jv:"+s.token+":submit")
	raw, ok := h.waitFor("当前已选", 5*time.Second)
	if !ok {
		t.Fatal("第一次提交没有回显当前选择")
	}
	wantSel := strings.Join(answers, "、")
	if !strings.Contains(raw, wantSel) {
		t.Fatalf("确认回显缺少已选格子 %q: %s", wantSel, raw)
	}
	h.interaction(t, group, user, "jv:"+s.token+":submit")
	raw, ok = h.waitFor("验证通过", 5*time.Second)
	if !ok {
		t.Fatal("第二次提交正确后没有“验证通过”回复")
	}
	if !strings.Contains(raw, "用时") {
		t.Fatalf("通过回复缺少用时: %s", raw)
	}
	time.Sleep(100 * time.Millisecond)
	p.mu.Lock()
	_, still := p.sessions[key]
	p.mu.Unlock()
	if still {
		t.Fatal("验证通过后会话应已结束")
	}
	// 通过后再点旧按钮，应收到“验证已结束”提示，而不是静默。
	h.interaction(t, group, user, "jv:"+s.token+":submit")
	if _, ok := h.waitFor("本次入群验证已结束", 5*time.Second); !ok {
		t.Fatal("验证结束后旧按钮没有提示")
	}
}
