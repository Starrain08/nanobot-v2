package feedback_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	zero "github.com/wdvxdr1123/ZeroBot"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"

	_ "github.com/FloatTech/NanoBot/v2/plugin"
	_ "github.com/FloatTech/NanoBot/v2/plugin/feedback"
)

type fbHarness struct {
	t    *testing.T
	fp   *fakeplatform.Platform
	bot  *nb.Bot
	n    int
	uniq string

	mu    sync.Mutex
	queue []sentMsg
	all   []sentMsg
}

type sentMsg struct {
	Path     string
	Content  string
	Markdown string
	Raw      map[string]interface{}
}

func (m sentMsg) Text() string {
	if m.Markdown != "" {
		return m.Markdown
	}
	return m.Content
}

func newFBHarness(t *testing.T) *fbHarness {
	t.Helper()
	uniq := fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano())
	admin := "U_ADMIN_@" + uniq
	admin2 := "U_ADMIN2_@" + uniq
	fp := fakeplatform.New()
	bot, err := nb.New(nb.Config{
		AppID: "9201", Secret: "s3cret", BaseURL: fp.URL(),
		DataDir: t.TempDir(), Transport: "none",
		SuperOpenIDs: []string{admin, admin2},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// 清掉 control 全局状态，和 manage e2e 保持一致。
	_ = control.Silence(0)
	control.ForEachByPrio(func(_ int, c *ctrl.Control[*zero.Ctx]) bool {
		_ = c.Manager.D.Del(c.Service, "WHERE gid = ?", int64(0))
		c.Manager.Lock()
		delete(c.Cache, 0)
		c.Manager.Unlock()
		return true
	})
	zero.Run(&zero.Config{
		CommandPrefix:  "",
		NickName:       []string{"nanobot"},
		SuperUsers:     bot.SuperUserIDs(),
		Driver:         []zero.Driver{nb.NewDriver(bot)},
		MaxProcessTime: 10 * time.Second,
	})
	time.Sleep(200 * time.Millisecond)
	h := &fbHarness{t: t, fp: fp, bot: bot, uniq: uniq}
	t.Cleanup(func() {
		_ = bot.Close()
		fp.Close()
	})
	return h
}

func (h *fbHarness) gid(s string) string { return s + "@" + h.uniq }
func (h *fbHarness) uid(s string) string { return s + "@" + h.uniq }

func (h *fbHarness) feed(group, user, role, content string) {
	h.t.Helper()
	h.n++
	ev := fakeplatform.EventAs(h.gid(group), h.uid(user), role, content, fmt.Sprintf("MSG_FB_%s_%d", h.t.Name(), h.n))
	if err := h.bot.Feed(ev); err != nil {
		h.t.Fatalf("feed %q: %v", content, err)
	}
}

func (h *fbHarness) readNew(timeout time.Duration) (sentMsg, bool) {
	deadline := time.After(timeout)
	select {
	case r := <-h.fp.Sent:
		m := parseSent(r)
		h.mu.Lock()
		h.all = append(h.all, m)
		h.mu.Unlock()
		return m, true
	case <-deadline:
		return sentMsg{}, false
	}
}

func parseSent(r fakeplatform.Request) sentMsg {
	var raw map[string]interface{}
	_ = json.Unmarshal(r.Body, &raw)
	m := sentMsg{Path: r.Path, Raw: raw}
	if c, ok := raw["content"].(string); ok {
		m.Content = c
	}
	if md, ok := raw["markdown"].(map[string]interface{}); ok {
		if c, ok := md["content"].(string); ok {
			m.Markdown = c
		}
	}
	return m
}

// waitFor 等待内容包含 substr 的消息；不匹配的消息留在队列，供后续断言继续使用。
func (h *fbHarness) waitFor(substr string, timeout time.Duration) (sentMsg, bool) {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		for i, m := range h.queue {
			if strings.Contains(m.Text(), substr) {
				h.queue = append(h.queue[:i], h.queue[i+1:]...)
				h.mu.Unlock()
				return m, true
			}
		}
		h.mu.Unlock()
		left := time.Until(deadline)
		if left <= 0 {
			break
		}
		m, ok := h.readNew(left)
		if !ok {
			break
		}
		if strings.Contains(m.Text(), substr) {
			return m, true
		}
		h.mu.Lock()
		h.queue = append(h.queue, m)
		h.mu.Unlock()
	}
	return sentMsg{}, false
}

// waitCount 收集一段时间内的所有消息，返回内容包含 substr 的数量。
func (h *fbHarness) countAll(substr string, wait time.Duration) int {
	h.t.Helper()
	end := time.Now().Add(wait)
	for time.Now().Before(end) {
		if _, ok := h.readNew(time.Until(end)); !ok {
			break
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, m := range h.all {
		if strings.Contains(m.Text(), substr) {
			n++
		}
	}
	return n
}

func (h *fbHarness) click(group, clicker, data, kind string) {
	h.t.Helper()
	h.n++
	evtID := fmt.Sprintf("EVT_FB_%s_%d", h.t.Name(), h.n)
	intID := fmt.Sprintf("INT_FB_%s_%d", h.t.Name(), h.n)
	raw, _ := json.Marshal(map[string]interface{}{
		"id": evtID, "op": 0, "s": h.n, "t": "INTERACTION_CREATE",
		"d": map[string]interface{}{
			"id": intID, "type": 11, "scene": "group", "chat_type": 1,
			"group_openid":        h.gid(group),
			"group_member_openid": h.uid(clicker),
			"timestamp":           "2026-12-23T20:00:00+08:00",
			"data": map[string]interface{}{
				"type": 11,
				"resolved": map[string]interface{}{
					"button_data": data, "button_id": data,
				},
			},
		},
	})
	if err := h.bot.Feed(raw); err != nil {
		h.t.Fatalf("feed interaction: %v", err)
	}
}

// extractID 从回执文本中解析 #编号。
func extractID(t *testing.T, s string) int64 {
	t.Helper()
	var id int64
	if _, err := fmt.Sscanf(s, "反馈已提交，编号 #%d", &id); err == nil && id > 0 {
		return id
	}
	i := strings.Index(s, "#")
	if i >= 0 {
		if _, err := fmt.Sscanf(s[i:], "#%d", &id); err == nil && id > 0 {
			return id
		}
	}
	t.Fatalf("无法从回执解析编号: %q", s)
	return 0
}

func TestFeedbackSubmitNotifyAndAdminDetail(t *testing.T) {
	h := newFBHarness(t)
	content := "签到图片加载不出来"
	h.feed("G_A", "U_A", "member", "反馈 "+content)
	receipt, ok := h.waitFor("反馈已提交，编号 #", 3*time.Second)
	if !ok {
		t.Fatal("提交后没有收到编号回执")
	}
	id := extractID(t, receipt.Content)
	if id <= 0 {
		t.Fatalf("invalid id %d", id)
	}
	// 回执应回到原群。
	if !strings.Contains(receipt.Path, h.gid("G_A")) {
		t.Fatalf("回执没发到原群: path=%s", receipt.Path)
	}
	// 管理员私聊通知。
	adminMsg, ok := h.waitFor(fmt.Sprintf("收到新反馈 #%d", id), 3*time.Second)
	if !ok {
		t.Fatal("管理员没有收到新反馈私聊通知")
	}
	if !strings.HasPrefix(adminMsg.Path, "/v2/users/") {
		t.Fatalf("管理员通知没走私聊: path=%s", adminMsg.Path)
	}

	// 管理员在群里查看详情：群内消息对所有成员可见，openid 必须脱敏；
	// 完整原始 openid 只在私聊超管详情里显示（见 TestFeedbackAdminPrivateCommands）。
	h.feed("G_A", "U_ADMIN_", "admin", fmt.Sprintf("反馈详情 %d", id))
	detail, ok := h.waitFor(fmt.Sprintf("反馈 #%d · 待处理", id), 3*time.Second)
	if !ok {
		t.Fatal("管理员查看详情失败")
	}
	md := detail.Text()
	if strings.Contains(md, h.gid("G_A")) || strings.Contains(md, h.uid("U_A")) {
		t.Fatalf("群内详情不应暴露原始 openid: %s", md)
	}
	if !strings.Contains(md, "**用户**：`") || !strings.Contains(md, "**群**：`") || !strings.Contains(md, "…") {
		t.Fatalf("群内详情缺少脱敏 openid 展示或私聊提示: %s", md)
	}
	if !strings.Contains(md, "完整详情与附图请超管私聊机器人发送") {
		t.Fatalf("群内详情缺少私聊查看完整信息提示: %s", md)
	}
}

func (h *fbHarness) submit(group, user, content string) int64 {
	h.t.Helper()
	h.feed(group, user, "member", "反馈 "+content)
	m, ok := h.waitFor("反馈已提交，编号 #", 3*time.Second)
	if !ok {
		h.t.Fatalf("提交 %q 后没有收到编号回执", content)
	}
	return extractID(h.t, m.Content)
}

func TestFeedbackFixNotifiesEachGroupAndAtRightUser(t *testing.T) {
	h := newFBHarness(t)
	idA := h.submit("G_NA", "U_NA", "A群的问题签到图加载失败")
	idB := h.submit("G_NB", "U_NB", "B群的问题签到图加载失败")

	h.feed("G_NA", "U_ADMIN_", "admin", fmt.Sprintf("反馈修复 %d 已更换图源", idA))
	msgA, ok := h.waitFor(fmt.Sprintf("**反馈 #%d 已修复**", idA), 3*time.Second)
	if !ok {
		t.Fatal("A群修复通知没发出来")
	}
	if !strings.Contains(msgA.Path, h.gid("G_NA")) {
		t.Fatalf("A通知发错群: %s", msgA.Path)
	}
	if !strings.Contains(msgA.Markdown, `<qqbot-at-user id="`+h.uid("U_NA")+`" />`) ||
		!strings.Contains(msgA.Markdown, "已更换图源") {
		t.Fatalf("A通知@错人或缺说明: %s", msgA.Markdown)
	}

	// B 群用默认文案。
	h.feed("G_NB", "U_ADMIN_", "admin", fmt.Sprintf("反馈修复 %d", idB))
	msgB, ok := h.waitFor(fmt.Sprintf("**反馈 #%d 已修复**", idB), 3*time.Second)
	if !ok {
		t.Fatal("B群修复通知没发出来")
	}
	if !strings.Contains(msgB.Path, h.gid("G_NB")) {
		t.Fatalf("B通知发错群: %s", msgB.Path)
	}
	if !strings.Contains(msgB.Markdown, `<qqbot-at-user id="`+h.uid("U_NB")+`" />`) ||
		!strings.Contains(msgB.Markdown, "问题已修复") {
		t.Fatalf("B通知@错人或缺默认说明: %s", msgB.Markdown)
	}
}

func TestFeedbackRetryOn40034105AndFlushOnNextGroupMessage(t *testing.T) {
	h := newFBHarness(t)
	id := h.submit("G_Q", "U_Q", "队列补发测试问题内容")
	// 只拦截发给该用户的修复通知（markdown 且带 at 标签），其它管理指令回复不受影响。
	h.fp.SendInterceptor = func(attempts int, r fakeplatform.Request) *fakeplatform.SendResult {
		if strings.Contains(string(r.Body), "qqbot-at-user") && strings.Contains(string(r.Body), fmt.Sprintf("反馈 #%d 已修复", id)) {
			return &fakeplatform.SendResult{Status: 200, Body: map[string]interface{}{
				"err_code": 40034105, "message": "主动消息未授权",
			}}
		}
		return nil
	}
	h.feed("G_Q", "U_ADMIN_", "admin", fmt.Sprintf("反馈修复 %d", id))
	if _, ok := h.waitFor(fmt.Sprintf("反馈 #%d 已标记为已修复", id), 3*time.Second); !ok {
		t.Fatal("管理员修复指令没有回复")
	}
	// 平台拒绝后通知应留在 pending，不应被标为已发送。
	time.Sleep(300 * time.Millisecond)
	h.fp.SendInterceptor = nil

	// 该群来一条新消息，3 秒后自动补发；通知必须带原用户的 openid。
	h.feed("G_Q", "U_Q", "member", "群里又来了一条新消息")
	flushed, ok := h.waitFor(fmt.Sprintf("**反馈 #%d 已修复**", id), 6*time.Second)
	if !ok {
		t.Fatal("新群消息后没有自动补发通知")
	}
	if !strings.Contains(flushed.Path, h.gid("G_Q")) {
		t.Fatalf("补发发错群: %s", flushed.Path)
	}
	if !strings.Contains(flushed.Markdown, `<qqbot-at-user id="`+h.uid("U_Q")+`" />`) {
		t.Fatalf("补发没有@反馈人: %s", flushed.Markdown)
	}

	// 再次来消息不应重复补发同一通知。
	h.feed("G_Q", "U_Q", "member", "再来一条消息")
	h.countAll("", 4*time.Second)
	if n := h.countAll(fmt.Sprintf("**反馈 #%d 已修复**", id), 100*time.Millisecond); n != 1 {
		t.Fatalf("同一通知补发了 %d 次，want 1", n)
	}
}

func TestFeedbackDuplicateFixClickOnlyNotifiesOnce(t *testing.T) {
	h := newFBHarness(t)
	id := h.submit("G_D", "U_D", "重复点击已修复测试内容")
	h.click("G_D", "U_ADMIN_", fmt.Sprintf("fb:fixed:%d", id), "g")
	if _, ok := h.waitFor(fmt.Sprintf("**反馈 #%d 已修复**", id), 3*time.Second); !ok {
		t.Fatal("首次修复没有通知")
	}
	h.click("G_D", "U_ADMIN_", fmt.Sprintf("fb:fixed:%d", id), "g")
	if _, ok := h.waitFor("已处理过", 3*time.Second); !ok {
		t.Fatal("重复点击应回复已处理过")
	}
	h.countAll("", 500*time.Millisecond)
	if n := h.countAll(fmt.Sprintf("**反馈 #%d 已修复**", id), 100*time.Millisecond); n != 1 {
		t.Fatalf("重复点击产生了 %d 条通知，want 1", n)
	}
}

func TestFeedbackNonAdminDenied(t *testing.T) {
	h := newFBHarness(t)
	id := h.submit("G_P", "U_P", "非管理员权限测试反馈内容")
	// 普通成员发管理员命令：不生效、无回复。
	h.feed("G_P", "U_P", "member", fmt.Sprintf("反馈修复 %d 我来代修", id))
	// 普通成员点管理按钮：只回应 code=4，不改状态。
	h.click("G_P", "U_P", fmt.Sprintf("fb:doing:%d", id), "g")
	select {
	case r := <-h.fp.Acked:
		var body map[string]interface{}
		_ = json.Unmarshal(r.Body, &body)
		if int(body["code"].(float64)) != nb.InteractionNoPerm {
			t.Fatalf("非管理员点击管理按钮应回应 code=4，得到 %v", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("没有看到 interaction 无权限回应")
	}
	// 管理员查看详情确认状态仍是“待处理”，且内容没有管理员操作痕迹。
	h.feed("G_P", "U_ADMIN_", "admin", fmt.Sprintf("反馈详情 %d", id))
	detail, ok := h.waitFor(fmt.Sprintf("反馈 #%d · 待处理", id), 3*time.Second)
	if !ok {
		t.Fatal("非管理员操作后工单状态被改变了")
	}
	if strings.Contains(detail.Text(), "我来代修") || strings.Contains(detail.Text(), "处理中") {
		t.Fatalf("非管理员操作不应生效: %s", detail.Text())
	}
}

func TestFeedbackSanitizesAtEveryone(t *testing.T) {
	h := newFBHarness(t)
	id := h.submit("G_S", "U_S", "<qqbot-at-everyone /> 有人乱输入标记")
	h.feed("G_S", "U_ADMIN_", "admin", fmt.Sprintf("反馈修复 %d", id))
	msg, ok := h.waitFor(fmt.Sprintf("**反馈 #%d 已修复**", id), 3*time.Second)
	if !ok {
		t.Fatal("修复通知没发出来")
	}
	if strings.Contains(msg.Markdown, "<qqbot-at-everyone />") {
		t.Fatalf("用户输入的 @全体 标签没有被清洗: %s", msg.Markdown)
	}
	if !strings.Contains(msg.Markdown, "＜qqbot-at-everyone />") {
		t.Fatalf("清洗后的内容应保留为全角字符: %s", msg.Markdown)
	}
}

func TestFeedbackAdminListPaginationAndButtons(t *testing.T) {
	h := newFBHarness(t)
	// 不做未完结列表精确数量断言（数据库跨测试共享），只检查命令/回调能工作且按钮存在。
	id := h.submit("G_L", "U_L", "列表分页按钮测试反馈内容")
	h.feed("G_L", "U_ADMIN_", "admin", "反馈列表")
	list, ok := h.waitFor("未完结反馈", 3*time.Second)
	if !ok {
		t.Fatal("反馈列表没有回复")
	}
	if !strings.Contains(list.Text(), fmt.Sprintf("#%d", id)) {
		t.Fatalf("反馈列表没有显示刚提交的工单: %s", list.Text())
	}
	h.feed("G_L", "U_ADMIN_", "admin", fmt.Sprintf("反馈详情 %d", id))
	detail, ok := h.waitFor(fmt.Sprintf("反馈 #%d · 待处理", id), 3*time.Second)
	if !ok {
		t.Fatal("详情失败")
	}
	rawD, _ := json.Marshal(detail.Raw)
	for _, want := range []string{"fb:doing:", "fb:fixed:", "反馈修复 ", "反馈关闭 ", "反馈追问 "} {
		if !strings.Contains(string(rawD), want) {
			t.Fatalf("管理员工单卡片缺少按钮/指令 %q: %s", want, rawD)
		}
	}
}

// 两位管理员同时点不同工单的管理员按钮，各自处理正确（按钮数据以当次事件为准）。
func TestFeedbackTwoAdminsConcurrentButtons(t *testing.T) {
	h := newFBHarness(t)
	id1 := h.submit("G_CA", "U_CA", "并发工单一一号内容测试")
	id2 := h.submit("G_CB", "U_CB", "并发工单二二号内容测试")
	var wg sync.WaitGroup
	start := make(chan struct{})
	// 两个回调使用不同的管理员和不同的工单，几乎同时喂入。
	send := func(group, admin, data string, seq int) {
		defer wg.Done()
		<-start
		raw, _ := json.Marshal(map[string]interface{}{
			"id": fmt.Sprintf("EVT_CONC_%d_%d", time.Now().UnixNano(), seq), "op": 0, "s": seq, "t": "INTERACTION_CREATE",
			"d": map[string]interface{}{
				"id": fmt.Sprintf("INT_CONC_%d_%d", time.Now().UnixNano(), seq), "type": 11, "scene": "group", "chat_type": 1,
				"group_openid":        h.gid(group),
				"group_member_openid": h.uid(admin),
				"timestamp":           "2026-12-23T20:10:00+08:00",
				"data": map[string]interface{}{
					"type":     11,
					"resolved": map[string]interface{}{"button_data": data, "button_id": data},
				},
			},
		})
		_ = h.bot.Feed(raw)
	}
	wg.Add(2)
	go send("G_CA", "U_ADMIN_", fmt.Sprintf("fb:doing:%d", id1), 1)
	go send("G_CB", "U_ADMIN2_", fmt.Sprintf("fb:doing:%d", id2), 2)
	close(start)
	wg.Wait()
	if _, ok := h.waitFor(fmt.Sprintf("反馈 #%d 已标记为处理中", id1), 3*time.Second); !ok {
		t.Fatal("工单1未处理")
	}
	if _, ok := h.waitFor(fmt.Sprintf("反馈 #%d 已标记为处理中", id2), 3*time.Second); !ok {
		t.Fatal("工单2未处理")
	}
}

func (h *fbHarness) feedRaw(raw []byte) {
	h.t.Helper()
	if err := h.bot.Feed(raw); err != nil {
		h.t.Fatalf("feed raw: %v", err)
	}
}

func TestFeedbackImageStoredAndShown(t *testing.T) {
	h := newFBHarness(t)
	// 本地图片服务器，模拟带 rkey 的临时附件 URL。
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(buf.Bytes())
	}))
	defer srv.Close()

	before, _ := os.ReadDir("data/feedback/images")
	h.n++
	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_IMG_FB", "op": 0, "s": 1, "t": "GROUP_AT_MESSAGE_CREATE",
		"d": map[string]interface{}{
			"id": "MSG_IMG_FB", "group_openid": h.gid("G_IMG"),
			"content": "反馈 带图片的反馈问题内容", "timestamp": "2026-12-23T20:20:00+08:00",
			"message_type": 0,
			"author": map[string]interface{}{
				"id": h.uid("U_IMG"), "member_openid": h.uid("U_IMG"), "username": "图片用户", "member_role": "member",
			},
			"attachments": []map[string]interface{}{
				{"url": srv.URL + "/temp-image.png?rkey=abc", "content_type": "image/png", "filename": "image.png", "size": len(buf.Bytes())},
			},
		},
	})
	h.feedRaw(raw)
	receipt, ok := h.waitFor("反馈已提交，编号 #", 3*time.Second)
	if !ok {
		t.Fatal("带图提交没有回执")
	}
	id := extractID(t, receipt.Content)
	after, _ := os.ReadDir("data/feedback/images")
	if len(after) <= len(before) {
		t.Fatalf("图片没有保存到本地: before=%d after=%d", len(before), len(after))
	}
	h.feed("G_IMG", "U_ADMIN_", "admin", fmt.Sprintf("反馈详情 %d", id))
	detail, ok := h.waitFor("附图**：1 张", 3*time.Second)
	if !ok {
		t.Fatal("管理员详情没有显示附图")
	}
	if !strings.Contains(detail.Text(), "带图片的反馈问题内容") {
		t.Fatalf("详情缺正文: %s", detail.Text())
	}
}

func TestFeedbackSupplementAndMyList(t *testing.T) {
	h := newFBHarness(t)
	id := h.submit("G_SUP", "U_SUP", "需要补充说明的反馈内容")
	h.feed("G_SUP", "U_SUP", "member", fmt.Sprintf("反馈补充 %d 补充：重启后仍然复现", id))
	if _, ok := h.waitFor(fmt.Sprintf("已补充到反馈 #%d", id), 3*time.Second); !ok {
		t.Fatal("反馈补充没有回复")
	}
	// 其它用户不能补充别人的工单。
	h.feed("G_SUP", "U_OTHER", "member", fmt.Sprintf("反馈补充 %d 越权补充", id))
	if _, ok := h.waitFor("找不到可补充的反馈", 3*time.Second); !ok {
		t.Fatal("越权补充没有被拒绝")
	}
	h.feed("G_SUP", "U_ADMIN_", "admin", fmt.Sprintf("反馈详情 %d", id))
	detail, ok := h.waitFor("重启后仍然复现", 3*time.Second)
	if !ok {
		t.Fatal("管理员详情没有看到补充说明")
	}
	if !strings.Contains(detail.Text(), "补充：") {
		t.Fatalf("补充内容格式不对: %s", detail.Text())
	}
	// 我的反馈：最近 5 条状态 + 按钮权限。
	h.feed("G_SUP", "U_SUP", "member", "我的反馈")
	my, ok := h.waitFor("我的反馈（最近", 3*time.Second)
	if !ok {
		t.Fatal("我的反馈没有回复")
	}
	if !strings.Contains(my.Text(), fmt.Sprintf("#%d", id)) {
		t.Fatalf("我的反馈没有列出工单 #%d: %s", id, my.Text())
	}
	raw, _ := json.Marshal(my.Raw)
	if !strings.Contains(string(raw), `"specify_user_ids"`) {
		t.Fatalf("我的反馈按钮没有指定触发者: %s", raw)
	}
}

func TestFeedbackRateLimit(t *testing.T) {
	h := newFBHarness(t)
	_ = h.submit("G_RL", "U_RL", "限流测试第一条内容")
	h.feed("G_RL", "U_RL", "member", "反馈 限流测试第二条内容")
	if _, ok := h.waitFor("提交太频繁", 3*time.Second); !ok {
		t.Fatal("60 秒内二次提交没有被限流")
	}
}

func TestFeedbackContentRejectedFallback(t *testing.T) {
	h := newFBHarness(t)
	id := h.submit("G_CR", "U_CR", "内容审核拦截回退测试问题")
	// 只拦截带“问题：”的完整通知，放行去掉问题/说明的精简通知。
	h.fp.SendInterceptor = func(attempts int, r fakeplatform.Request) *fakeplatform.SendResult {
		if strings.Contains(string(r.Body), "qqbot-at-user") && strings.Contains(string(r.Body), "问题：") {
			return &fakeplatform.SendResult{Status: 200, Body: map[string]interface{}{
				"err_code": 40034006, "message": "内容审核不通过",
			}}
		}
		return nil
	}
	h.feed("G_CR", "U_ADMIN_", "admin", fmt.Sprintf("反馈修复 %d", id))
	if _, ok := h.waitFor(fmt.Sprintf("反馈 #%d 已标记为已修复", id), 3*time.Second); !ok {
		t.Fatal("管理员修复指令没有回复")
	}
	fallback, ok := h.waitFor(fmt.Sprintf("**反馈 #%d 已修复**", id), 3*time.Second)
	if !ok {
		t.Fatal("审核拦截后没有发送精简通知")
	}
	if strings.Contains(fallback.Markdown, "问题：") {
		t.Fatalf("精简通知里不应带问题/说明: %s", fallback.Markdown)
	}
	if !strings.Contains(fallback.Markdown, `<qqbot-at-user id="`+h.uid("U_CR")+`" />`) {
		t.Fatalf("精简通知没有@反馈人: %s", fallback.Markdown)
	}
}

func TestFeedbackCloseAndAskCommands(t *testing.T) {
	h := newFBHarness(t)
	id1 := h.submit("G_AK", "U_AK", "追问流程测试反馈内容")
	h.feed("G_AK", "U_ADMIN_", "admin", fmt.Sprintf("反馈追问 %d 请提供复现步骤", id1))
	ask, ok := h.waitFor(fmt.Sprintf("**反馈 #%d 需要补充信息**", id1), 3*time.Second)
	if !ok {
		t.Fatal("追问通知没发出来")
	}
	if !strings.Contains(ask.Markdown, "请提供复现步骤") {
		t.Fatalf("追问通知缺问题: %s", ask.Markdown)
	}
	id2 := h.submit("G_AK", "U_AK2", "关闭流程测试反馈内容")
	h.feed("G_AK", "U_ADMIN_", "admin", fmt.Sprintf("反馈关闭 %d 不属于插件问题", id2))
	closed, ok := h.waitFor(fmt.Sprintf("**反馈 #%d 已关闭**", id2), 3*time.Second)
	if !ok {
		t.Fatal("关闭通知没发出来")
	}
	if !strings.Contains(closed.Markdown, "不属于插件问题") {
		t.Fatalf("关闭通知缺原因: %s", closed.Markdown)
	}
}

func (h *fbHarness) feedPrivate(user, content string) {
	h.t.Helper()
	h.n++
	ev := fakeplatform.C2CEvent(h.uid(user), content, fmt.Sprintf("MSG_FBP_%s_%d", h.t.Name(), h.n))
	if err := h.bot.Feed(ev); err != nil {
		h.t.Fatalf("feed private %q: %v", content, err)
	}
}

func TestFeedbackAdminPrivateCommands(t *testing.T) {
	h := newFBHarness(t)
	id := h.submit("G_PRIV", "U_PRIV", "管理员私聊处理测试反馈内容")
	h.feedPrivate("U_ADMIN2_", fmt.Sprintf("反馈修复 %d 私聊修复说明", id))
	if _, ok := h.waitFor(fmt.Sprintf("反馈 #%d 已标记为已修复", id), 3*time.Second); !ok {
		t.Fatal("管理员私聊处理指令没有回复")
	}
	notice, ok := h.waitFor(fmt.Sprintf("**反馈 #%d 已修复**", id), 3*time.Second)
	if !ok {
		t.Fatal("私聊处理后群友通知没发出来")
	}
	if !strings.Contains(notice.Path, h.gid("G_PRIV")) || !strings.Contains(notice.Markdown, "私聊修复说明") {
		t.Fatalf("私聊处理后通知不对: path=%s md=%s", notice.Path, notice.Markdown)
	}
	// 私聊详情走纯文字，且包含工单信息。
	h.feedPrivate("U_ADMIN2_", fmt.Sprintf("反馈详情 %d", id))
	if d, ok := h.waitFor("已修复", 3*time.Second); !ok {
		t.Fatal("私聊反馈详情没有回复")
	} else if !strings.Contains(d.Text(), h.uid("U_PRIV")) || !strings.Contains(d.Path, "/v2/users/") {
		t.Fatalf("私聊详情异常: path=%s text=%s", d.Path, d.Text())
	}
}

// 我的反馈只展示问题摘要，不列出完整反馈正文；文本指令与 fb:mine 按钮一致。
func TestFeedbackMyListShowsSummaryOnly(t *testing.T) {
	h := newFBHarness(t)
	full := "第一行问题描述：签到图片加载失败\n第二行详细日志：重启机器人无效，换网络无效，清理缓存也无效，这里是完整的反馈正文不应该全部展示 TAIL_SECRET_MARKER"
	id := h.submit("G_SUM", "U_SUM", full)
	h.feed("G_SUM", "U_SUM", "member", "我的反馈")
	my, ok := h.waitFor("我的反馈（最近", 3*time.Second)
	if !ok {
		t.Fatal("我的反馈没有回复")
	}
	text := my.Text()
	if !strings.Contains(text, fmt.Sprintf("#%d", id)) {
		t.Fatalf("摘要里缺少反馈编号 #%d: %s", id, text)
	}
	if strings.Contains(text, "TAIL_SECRET_MARKER") || strings.Contains(text, "重启机器人无效") {
		t.Fatalf("我的反馈不应列出完整正文: %s", text)
	}
	if !strings.Contains(text, "…") || !strings.Contains(text, "第一行问题描述") {
		t.Fatalf("我的反馈应展示截断摘要: %s", text)
	}
	// 多行正文应折叠为单行摘要，不在列表里原样展开。
	if strings.Contains(text, "签到图片加载失败\n第二行") {
		t.Fatalf("摘要没有折叠换行: %q", text)
	}

	// fb:mine 按钮回调走同一个 myFeedbackText 摘要逻辑。
	h.click("G_SUM", "U_SUM", "fb:mine:0", "g")
	mine, ok := h.waitFor("我的反馈（最近", 3*time.Second)
	if !ok {
		t.Fatal("我的反馈按钮没有回复")
	}
	btnText := mine.Text()
	if !strings.Contains(btnText, fmt.Sprintf("#%d", id)) || !strings.Contains(btnText, "…") {
		t.Fatalf("我的反馈按钮没有显示摘要: %s", btnText)
	}
	if strings.Contains(btnText, "TAIL_SECRET_MARKER") || strings.Contains(btnText, "重启机器人无效") {
		t.Fatalf("我的反馈按钮不应列出完整正文: %s", btnText)
	}
}

// 管理员工单按钮必须使用客户端 Type=0 白名单（全部 super_openids），
// 不能像之前那样是 Type=2 所有人可点；列表按钮与此共用 adminButtonPermission。
func TestFeedbackAdminButtonsUseSuperOpenIDWhitelist(t *testing.T) {
	h := newFBHarness(t)
	id := h.submit("G_PERM", "U_PERM", "管理员按钮自定义权限白名单测试内容")
	h.feed("G_PERM", "U_ADMIN_", "admin", fmt.Sprintf("反馈详情 %d", id))
	detail, ok := h.waitFor(fmt.Sprintf("反馈 #%d · 待处理", id), 3*time.Second)
	if !ok {
		t.Fatal("管理员查看详情失败")
	}
	rawKB, err := json.Marshal(detail.Raw["keyboard"])
	if err != nil {
		t.Fatal(err)
	}
	var kb struct {
		Content struct {
			Rows []struct {
				Buttons []struct {
					Action struct {
						Type       int `json:"type"`
						Permission struct {
							Type    int      `json:"type"`
							Specify []string `json:"specify_user_ids"`
						} `json:"permission"`
					} `json:"action"`
				} `json:"buttons"`
			} `json:"rows"`
		} `json:"content"`
	}
	if err := json.Unmarshal(rawKB, &kb); err != nil {
		t.Fatalf("decode keyboard: %v raw=%s", err, rawKB)
	}
	if len(kb.Content.Rows) == 0 {
		t.Fatalf("详情卡片没有键盘: %s", rawKB)
	}
	wantAdmins := []string{h.uid("U_ADMIN_"), h.uid("U_ADMIN2_")}
	buttons := 0
	for _, row := range kb.Content.Rows {
		for _, btn := range row.Buttons {
			buttons++
			perm := btn.Action.Permission
			if perm.Type != 0 {
				t.Fatalf("管理按钮权限应为 Type=0，实际 type=%d raw=%s", perm.Type, rawKB)
			}
			if len(perm.Specify) != len(wantAdmins) {
				t.Fatalf("管理按钮 specify_user_ids=%v，want %v", perm.Specify, wantAdmins)
			}
			for i := range wantAdmins {
				if perm.Specify[i] != wantAdmins[i] {
					t.Fatalf("管理按钮 specify_user_ids=%v，want %v", perm.Specify, wantAdmins)
				}
			}
		}
	}
	if buttons != 5 {
		t.Fatalf("工单卡片应有 5 个管理按钮，实际 %d: %s", buttons, rawKB)
	}
}
