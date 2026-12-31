package chat_test

// 入群验证的按钮回调链路：按钮点下去要能改动会话状态。
//
// 回归点：群里 INTERACTION_CREATE 只带 group_member_openid，
// 基座早先只读 user_openid，导致回调的 user_id 恒为 0，
// 于是 "按 (群, 人) 找会话" 永远找不到 —— 换一题/重置/提交全都没反应。

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
	jv "github.com/FloatTech/NanoBot/v2/plugin/joinverify"
)

// interaction 构造一条群聊按钮回调。
func interaction(t *testing.T, h *harness, group, member, data string) {
	t.Helper()
	action := data
	if !strings.HasPrefix(data, "jv:") {
		// 新题面按钮 data 带会话令牌 jv:<token>:<action>；从该群最近发出的键盘里
		// 找对应动作的真实 data，模拟用户点击当前题面按钮。题面异步发送，
		// 这里稍等它出现在假平台请求记录里。
		re := regexp.MustCompile(`jv:[0-9a-f]+:` + regexp.QuoteMeta(data))
		deadline := time.Now().Add(3 * time.Second)
		for action == data {
			reqs := h.fp.Requests()
			for i := len(reqs) - 1; i >= 0; i-- {
				r := reqs[i]
				if r.Method != "POST" || !strings.Contains(r.Path, "/groups/"+group+"/messages") {
					continue
				}
				if m := re.FindString(string(r.Body)); m != "" {
					action = m
					break
				}
			}
			if action != data {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("找不到群 %s 题面里动作 %q 的令牌按钮（题面可能还没发出）", group, data)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	h.n++
	raw, err := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_IV%d", h.n), "op": 0, "s": h.n, "t": "INTERACTION_CREATE",
		"d": map[string]interface{}{
			"id":                  fmt.Sprintf("INT_%d", h.n),
			"type":                11,
			"scene":               "group",
			"chat_type":           1,
			"group_openid":        group,
			"group_member_openid": member,
			"timestamp":           "2026-11-30T10:05:21+08:00",
			"data": map[string]interface{}{
				"type": 11,
				"resolved": map[string]interface{}{
					"button_data": action, "button_id": action,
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

func TestJoinVerifyInteractionDrivesState(t *testing.T) {
	h := newHarness(t)

	// 管理员自己开一道测试题
	if got := h.sayAs(t, "G_JV", "U_JV", "admin", "/测试入群验证", 20*time.Second); got == "" {
		t.Fatal("测试入群验证没有回复")
	}
	// 等异步发送的题面先到达并清掉，后续断言只读取本次点击触发的回复。
	for {
		select {
		case <-h.fp.Sent:
			continue
		case <-time.After(500 * time.Millisecond):
		}
		break
	}

	// 点「重置」：会话存在才会有回复
	interaction(t, h, "G_JV", "U_JV", "reset")
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if !strings.Contains(body.Content, "清空") {
			t.Fatalf("重置的回复不对: %q", body.Content)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("点「重置」没有任何反应（回调没落到会话上）")
	}

	// 点「换一题」：应当发新题面（图片消息或 markdown）
	interaction(t, h, "G_JV", "U_JV", "next")
	select {
	case <-h.fp.Sent:
	case <-time.After(10 * time.Second):
		t.Fatal("点「换一题」没有发新题")
	}
}

// 只有被验证的那个人能操作：别人点按钮必须被忽略（不会出现"已清空"之类的回复）。
func TestJoinVerifyIgnoresOtherUsers(t *testing.T) {
	h := newHarness(t)

	if got := h.sayAs(t, "G_JV2", "U_JV2", "admin", "/测试入群验证", 20*time.Second); got == "" {
		t.Fatal("测试入群验证没有回复")
	}

	// 题面是"图片 + 文字按钮"两条消息，先清掉残留
	for {
		select {
		case <-h.fp.Sent:
			continue
		case <-time.After(300 * time.Millisecond):
		}
		break
	}

	// 路人点「重置」：不该有任何反应
	interaction(t, h, "G_JV2", "U_STRANGER", "reset")
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal(r.Body, &body)
		t.Fatalf("别人点按钮不该有回复，却收到: %q", body.Content)
	case <-time.After(2 * time.Second):
	}

	// 本人点「重置」：正常有回复
	interaction(t, h, "G_JV2", "U_JV2", "reset")
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal(r.Body, &body)
		if !strings.Contains(body.Content, "清空") {
			t.Fatalf("本人点击的回复不对: %q", body.Content)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("本人点「重置」没有反应")
	}
}

// 题面发送失败 → 本次验证作废，等一会儿自动重发，而不是让用户面对"没有题"的验证。
func TestJoinVerifyRetriesAfterSendFailure(t *testing.T) {
	h := newHarness(t)
	jv.SetRetryDelayForTest(400 * time.Millisecond)
	defer jv.SetRetryDelayForTest(60 * time.Second)

	// 第 1 次是"（测试模式）"提示，第 2 次是题面图片：让图片那一次失败
	// （图片失败 → 本次验证作废 → 重试提示），后续消息都能正常发出
	var mu sync.Mutex
	fails := 0
	h.fp.SendInterceptor = func(attempts int, r fakeplatform.Request) *fakeplatform.SendResult {
		mu.Lock()
		defer mu.Unlock()
		if attempts == 2 && fails < 1 {
			fails++
			return &fakeplatform.SendResult{Status: 500, Body: map[string]interface{}{
				"code": 500, "message": "server error",
			}}
		}
		return nil
	}

	h.sayAs(t, "G_JV3", "U_JV3", "admin", "/测试入群验证", 3*time.Second)

	// 之后应该能看到"重新发送题面"的提示 + 新的题面
	deadline := time.After(15 * time.Second)
	sawRetry := false
	for !sawRetry {
		select {
		case r := <-h.fp.Sent:
			var body struct {
				Content string `json:"content"`
			}
			_ = json.Unmarshal(r.Body, &body)
			if strings.Contains(body.Content, "重新发送题面") {
				sawRetry = true
			}
		case <-deadline:
			t.Fatal("发送失败后没有安排重试")
		}
	}
}

// 题面只发一条消息（markdown 图文混排 + 按钮），不再"图片一条 + 文字一条"刷屏。
func TestJoinVerifySendsSingleMessage(t *testing.T) {
	h := newHarness(t)
	h.sayAs(t, "G_ONE", "U_ONE", "admin", "/测试入群验证", 20*time.Second)

	var first map[string]interface{}
	select {
	case r := <-h.fp.Sent:
		_ = json.Unmarshal(r.Body, &first)
	case <-time.After(15 * time.Second):
		t.Fatal("测试入群验证没有发消息")
	}

	md, _ := first["markdown"].(map[string]interface{})
	content, _ := md["content"].(string)
	if !strings.Contains(content, "![") {
		t.Fatalf("markdown 里没有题面图片: %q", content)
	}
	if _, ok := first["keyboard"]; !ok {
		t.Fatalf("同一条消息里没有按钮: %v", first)
	}

	// 紧接着不该再有第二条（题目只发一条）
	select {
	case r := <-h.fp.Sent:
		var body map[string]interface{}
		_ = json.Unmarshal(r.Body, &body)
		t.Fatalf("题面发了不止一条，第二条: %v", body)
	case <-time.After(1500 * time.Millisecond):
	}
}

// 验证过程中当事人自己退群：群里要收到一条"验证已取消"，而不是只有日志。
func TestJoinVerifyLeaveCancelsWithNotice(t *testing.T) {
	h := newHarness(t)

	// 给 G_LEAVE 开启验证（会先做主动消息前置检查；fake 平台默认允许）
	if got := h.sayAs(t, "G_LEAVE", "U_ADM", "admin", "/开启入群验证", 20*time.Second); got == "" {
		t.Skip("本群无法开启（可能未授权主动消息），跳过")
	}

	// 新人入群 → 出题
	h.n++
	join, _ := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_JOIN%d", h.n), "op": 0, "s": h.n, "t": "GROUP_MEMBER_ADD",
		"d": map[string]interface{}{
			"timestamp": 1794896000, "group_openid": "G_LEAVE", "member_openid": "U_LEAVE",
		},
	})
	if err := h.bot.Feed(join); err != nil {
		t.Fatalf("feed join: %v", err)
	}
	time.Sleep(1500 * time.Millisecond)

	// 当事人退群
	h.n++
	leave, _ := json.Marshal(map[string]interface{}{
		"id": fmt.Sprintf("EVT_LEFT%d", h.n), "op": 0, "s": h.n, "t": "GROUP_MEMBER_REMOVE",
		"d": map[string]interface{}{
			"timestamp": 1794896100, "group_openid": "G_LEAVE", "member_openid": "U_LEAVE",
		},
	})
	if err := h.bot.Feed(leave); err != nil {
		t.Fatalf("feed leave: %v", err)
	}

	// 群里应出现"退出了群聊…验证已自动取消"
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case r := <-h.fp.Sent:
			var body map[string]interface{}
			_ = json.Unmarshal(r.Body, &body)
			txt, _ := body["content"].(string)
			if md, ok := body["markdown"].(map[string]interface{}); ok {
				if c, ok := md["content"].(string); ok {
					txt += c
				}
			}
			if strings.Contains(txt, "退出了群聊") {
				return // ok
			}
		case <-time.After(500 * time.Millisecond):
		}
	}
	t.Fatal("退群后群里没有收到取消提示")
}

// 同一群内快速连点相邻按钮（例如横排三个正确格需要连续点选）：每个回调必须
// 按自己事件携带的 button_data 处理，不能被后一次点击的 LastInteraction 覆盖。
func TestJoinVerifyRapidClicksUseOwnInteractionData(t *testing.T) {
	h := newHarness(t)
	if got := h.sayAs(t, "G_JV_RACE", "U_JV_RACE", "admin", "/测试入群验证", 20*time.Second); got == "" {
		t.Fatal("测试入群验证没有回复")
	}
	// 清掉测试模式提示和题面消息。
	for {
		select {
		case <-h.fp.Sent:
			continue
		case <-time.After(400 * time.Millisecond):
		}
		break
	}
	// 背靠背模拟快速点击：先重置（应回复“已清空选择”），紧接着换一题（应发新题）。
	// 若处理第一个回调时读了被第二个覆盖的 LastInteraction，就会两项都变成换题，
	// 收不到“已清空选择”。
	interaction(t, h, "G_JV_RACE", "U_JV_RACE", "reset")
	interaction(t, h, "G_JV_RACE", "U_JV_RACE", "next")
	sawClear, sawChallenge := false, false
	deadline := time.After(20 * time.Second)
	for !sawClear || !sawChallenge {
		select {
		case r := <-h.fp.Sent:
			var body map[string]interface{}
			_ = json.Unmarshal(r.Body, &body)
			txt, _ := body["content"].(string)
			if md, ok := body["markdown"].(map[string]interface{}); ok {
				if c, ok := md["content"].(string); ok {
					txt += c
				}
			}
			if strings.Contains(txt, "已清空选择") {
				sawClear = true
			}
			if _, ok := body["keyboard"]; ok {
				sawChallenge = true
			}
		case <-deadline:
			t.Fatalf("快速连点 reset→next 未按各自事件处理：清空回复=%v 新题=%v", sawClear, sawChallenge)
		}
	}
}

// 上一轮错选后不重置直接改选时，用户看不到已选集合，容易把残留格子一起提交。
// 现在第一次「提交」只回显当前已选格子并要求再次确认；重置/改选会更新或取消待确认。
func TestJoinVerifySubmitEchoesSelectionBeforeJudging(t *testing.T) {
	h := newHarness(t)
	if got := h.sayAs(t, "G_JV_CONFIRM", "U_JV_CONFIRM", "admin", "/测试入群验证", 20*time.Second); got == "" {
		t.Fatal("测试入群验证没有回复")
	}
	for {
		select {
		case <-h.fp.Sent:
			continue
		case <-time.After(400 * time.Millisecond):
		}
		break
	}
	expectPrompt := func(contains string) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case r := <-h.fp.Sent:
				var body map[string]interface{}
				_ = json.Unmarshal(r.Body, &body)
				txt, _ := body["content"].(string)
				if strings.Contains(txt, contains) {
					return
				}
			case <-deadline:
				t.Fatalf("未收到包含 %q 的回执", contains)
			}
		}
	}
	// 先选 E2、再误选 E3 后直接提交：第一次提交只回显，不判卷、不换题。
	// 每次之间留一点间隔模拟真人依次点击；ZeroBot 各事件在独立 goroutine 处理，
	// 纯毫秒级连续灌入可能被调度成不同顺序（与本测试要验证的确认逻辑无关）。
	click := func(data string) {
		t.Helper()
		interaction(t, h, "G_JV_CONFIRM", "U_JV_CONFIRM", data)
		time.Sleep(120 * time.Millisecond)
	}
	click("cell:E2")
	click("cell:E3")
	click("submit")
	expectPrompt("当前已选：E2、E3")
	// 点 E2 取消它后再点提交：回显应只剩余 E3，证明改选会取消待确认并重新回显。
	click("cell:E2")
	click("submit")
	expectPrompt("当前已选：E3")
	// 重置后直接提交：提示尚未选择。
	click("reset")
	expectPrompt("已清空选择")
	click("submit")
	expectPrompt("还没有选择任何格子")
}

// 第二次点「提交」必须真正判卷并给出回复（用户反馈：确认后点提交无任何反应）。
// 单选一个格子必然是错的（题目答案 2~6 个），所以第二次提交应回复“答案不对”并换题，
// 且会话仍然存活，可以继续操作。
func TestJoinVerifySecondSubmitJudgesAndReplies(t *testing.T) {
	h := newHarness(t)
	group := fmt.Sprintf("G_JV_SECOND_%d", time.Now().UnixNano())
	user := "U_JV_SECOND"
	if got := h.sayAs(t, group, user, "admin", "/测试入群验证", 20*time.Second); got == "" {
		t.Fatal("测试入群验证没有回复")
	}
	for {
		select {
		case <-h.fp.Sent:
			continue
		case <-time.After(500 * time.Millisecond):
		}
		break
	}
	waitFor := func(substr string, timeout time.Duration) string {
		t.Helper()
		deadline := time.After(timeout)
		for {
			select {
			case r := <-h.fp.Sent:
				raw := string(r.Body)
				if strings.Contains(raw, substr) {
					return raw
				}
			case <-deadline:
				t.Fatalf("未收到包含 %q 的回复", substr)
			}
		}
	}
	interaction(t, h, group, user, "cell:A1")
	time.Sleep(150 * time.Millisecond)
	interaction(t, h, group, user, "submit")
	waitFor("当前已选：A1", 5*time.Second)
	interaction(t, h, group, user, "submit")
	raw := waitFor("答案不对", 8*time.Second)
	if !strings.Contains(raw, "还剩 2 次机会") {
		t.Fatalf("第二次提交判卷回复不对: %s", raw)
	}
	if !strings.Contains(raw, `"keyboard"`) {
		t.Fatalf("判错后应换题并带新按钮: %s", raw)
	}
	interaction(t, h, group, user, "reset")
	waitFor("已清空选择", 5*time.Second)
}

// 旧题面/伪造令牌的按钮不能操作当前会话，并且用户要收到明确提示。
func TestJoinVerifyStaleTokenIgnored(t *testing.T) {
	h := newHarness(t)
	group := fmt.Sprintf("G_JV_TOKEN_%d", time.Now().UnixNano())
	user := "U_JV_TOKEN"
	if got := h.sayAs(t, group, user, "admin", "/测试入群验证", 20*time.Second); got == "" {
		t.Fatal("测试入群验证没有回复")
	}
	for {
		select {
		case <-h.fp.Sent:
			continue
		case <-time.After(500 * time.Millisecond):
		}
		break
	}
	interaction(t, h, group, user, "jv:0000000000000000:submit")
	select {
	case r := <-h.fp.Sent:
		if !strings.Contains(string(r.Body), "旧题面") {
			t.Fatalf("旧令牌按钮提示不对: %s", r.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("旧令牌按钮没有提示")
	}
	// 当前令牌的按钮仍然可用，证明旧令牌没有破坏会话。
	interaction(t, h, group, user, "reset")
	select {
	case r := <-h.fp.Sent:
		if !strings.Contains(string(r.Body), "已清空选择") {
			t.Fatalf("重置回复不对: %s", r.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("重置没有回复")
	}
}

// 超时结束会话后，再点旧按钮不能静默无响应：应提示验证已结束。
func TestJoinVerifyTimeoutEndsSessionWithNotice(t *testing.T) {
	h := newHarness(t)
	group := fmt.Sprintf("G_JV_TIMEOUT_%d", time.Now().UnixNano())
	user := "U_JV_TIMEOUT"
	if got := h.sayAs(t, group, user, "admin", "/入群验证超时 1", 5*time.Second); !strings.Contains(got, "1 秒") {
		t.Fatalf("设置超时失败: %q", got)
	}
	if got := h.sayAs(t, group, user, "admin", "/测试入群验证", 20*time.Second); got == "" {
		t.Fatal("测试入群验证没有回复")
	}
	waitFor := func(substr string, timeout time.Duration) string {
		t.Helper()
		deadline := time.After(timeout)
		for {
			select {
			case r := <-h.fp.Sent:
				raw := string(r.Body)
				if strings.Contains(raw, substr) {
					return raw
				}
			case <-deadline:
				t.Fatalf("未收到包含 %q 的回复", substr)
			}
		}
	}
	waitFor("验证超时", 6*time.Second)
	interaction(t, h, group, user, "submit")
	raw := waitFor("本次入群验证已结束", 5*time.Second)
	if !strings.Contains(raw, "已结束或按钮已失效") {
		t.Fatalf("超时后按钮提示异常: %s", raw)
	}
}

// 关闭入群验证时要取消该群所有待验证会话、停止重试，再点旧按钮提示已结束。
func TestJoinVerifyDisableCancelsPendingSessions(t *testing.T) {
	h := newHarness(t)
	group := fmt.Sprintf("G_JV_DISABLE_%d", time.Now().UnixNano())
	user := "U_JV_DISABLE"
	if got := h.sayAs(t, group, user, "admin", "/开启入群验证", 5*time.Second); got == "" {
		t.Fatal("开启入群验证没有回复")
	}
	if got := h.sayAs(t, group, user, "admin", "/测试入群验证", 20*time.Second); got == "" {
		t.Fatal("测试入群验证没有回复")
	}
	for {
		select {
		case <-h.fp.Sent:
			continue
		case <-time.After(500 * time.Millisecond):
		}
		break
	}
	got := h.sayAs(t, group, user, "admin", "/关闭入群验证", 5*time.Second)
	if !strings.Contains(got, "已取消 1 个待验证会话") {
		t.Fatalf("关闭时未清理会话: %q", got)
	}
	status := h.sayAs(t, group, user, "admin", "/入群验证状态", 5*time.Second)
	if !strings.Contains(status, "入群验证：关闭") || !strings.Contains(status, "当前待验证：0 人") {
		t.Fatalf("关闭后状态异常: %q", status)
	}
	interaction(t, h, group, user, "submit")
	select {
	case r := <-h.fp.Sent:
		if !strings.Contains(string(r.Body), "本次入群验证已结束") {
			t.Fatalf("关闭后旧按钮提示异常: %s", r.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("关闭后旧按钮静默无响应")
	}
}
