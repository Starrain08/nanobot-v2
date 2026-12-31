package manage_test

// End-to-end tests for the plugin-management surface.
//
// Scope after the trim: 插件列表 / 服务列表 / 插件状态 / 管理菜单.
// 启用/禁用/还原/响应/沉默/全局开关/封禁 all come from zbputils/control and are
// deliberately NOT re-implemented here (they would collide by command name).

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/png"
	"os"
	"strings"
	"testing"
	"time"

	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	zero "github.com/wdvxdr1123/ZeroBot"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"

	_ "github.com/FloatTech/NanoBot/v2/plugin/base16384"
	_ "github.com/FloatTech/NanoBot/v2/plugin/breakrepeat"
	_ "github.com/FloatTech/NanoBot/v2/plugin/choose"
	_ "github.com/FloatTech/NanoBot/v2/plugin/chrev"
	_ "github.com/FloatTech/NanoBot/v2/plugin/manage"
	_ "github.com/FloatTech/NanoBot/v2/plugin/manager"
	_ "github.com/FloatTech/NanoBot/v2/plugin/testmode"

	// 运行期护栏（新群自动开启响应）
	_ "github.com/FloatTech/NanoBot/v2/plugin"
)

type harness struct {
	t   *testing.T
	fp  *fakeplatform.Platform
	bot *nb.Bot
	n   int
	// uniq namespaces the group ids: zbpctrl persists state in data/control.db,
	// which survives across runs, so tests must not share a group id.
	uniq string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	return newHarnessCfg(t, nb.Config{})
}

func newHarnessCfg(t *testing.T, cfg nb.Config) *harness {
	t.Helper()
	fp := fakeplatform.New()
	cfg.AppID = "9100"
	cfg.Secret = "s3cret"
	cfg.BaseURL = fp.URL()
	cfg.DataDir = t.TempDir()
	cfg.Transport = "none"
	// Per-run nonce: zbpctrl persists bans/enables in data/control.db, so a
	// previous run's state must not leak into this one.
	uniq := fmt.Sprintf("%s-%d", t.Name(), time.Now().UnixNano())
	for i := range cfg.SuperOpenIDs {
		cfg.SuperOpenIDs[i] += "@" + uniq
	}
	bot, err := nb.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// A previous run may have persisted global rows. A gid=0 row makes
	// IsEnabledIn ignore per-group configuration entirely, so drop it and let the
	// per-group/默认 state apply — same as a fresh deployment.
	_ = control.Silence(0) // respCache[0] = "-" ⇒ no global response override
	control.ForEachByPrio(func(_ int, c *ctrl.Control[*zero.Ctx]) bool {
		_ = c.Manager.D.Del(c.Service, "WHERE gid = ?", int64(0))
		c.Manager.Lock()
		delete(c.Cache, 0)
		c.Manager.Unlock()
		return true
	})

	zero.Run(&zero.Config{
		CommandPrefix:  "",                  // 与 cmd 保持一致
		NickName:       []string{"nanobot"}, // 响应/沉默 命令会读 NickName[0]
		SuperUsers:     bot.SuperUserIDs(),
		Driver:         []zero.Driver{nb.NewDriver(bot)},
		MaxProcessTime: 5 * time.Second,
	})
	time.Sleep(200 * time.Millisecond)
	return &harness{t: t, fp: fp, bot: bot, uniq: uniq}
}

func (h *harness) close() {
	_ = h.bot.Close()
	h.fp.Close()
}

// gid namespaces a group id so leftover rows from earlier runs cannot leak in.
func (h *harness) gid(group string) string { return group + "@" + h.uniq }

// uid namespaces a user openid: zbpctrl persists bans in data/control.db, so a
// shared openid between tests would leak a block into the next one.
func (h *harness) uid(user string) string { return user + "@" + h.uniq }

// at renders the "<@openid>" mention form the platform uses.
func (h *harness) at(user string) string { return "<@" + h.uid(user) + ">" }

// sayBody feeds a message and returns the raw request body the platform got.
func (h *harness) sayBody(group, user, role, text string) map[string]interface{} {
	h.t.Helper()
	h.n++
	ev := fakeplatform.EventAs(h.gid(group), h.uid(user), role, text, "MSG_"+itoa(h.n))
	if err := h.bot.Feed(ev); err != nil {
		h.t.Fatalf("feed %q: %v", text, err)
	}
	select {
	case r := <-h.fp.Sent:
		var body map[string]interface{}
		_ = json.Unmarshal(r.Body, &body)
		return body
	case <-time.After(1500 * time.Millisecond):
		return nil
	}
}

// sayC2C feeds a private message and returns the reply text.
func (h *harness) sayC2C(user, text string) string {
	h.t.Helper()
	h.n++
	ev := fakeplatform.C2CEvent(h.uid(user), text, "MSG_"+itoa(h.n))
	if err := h.bot.Feed(ev); err != nil {
		h.t.Fatalf("feed c2c %q: %v", text, err)
	}
	select {
	case r := <-h.fp.Sent:
		var body struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal(r.Body, &body)
		return body.Content
	case <-time.After(1500 * time.Millisecond):
		return ""
	}
}

// say returns the reply text ("" when nothing was sent).
func (h *harness) say(group, user, role, text string) string {
	h.t.Helper()
	body := h.sayBody(group, user, role, text)
	if body == nil {
		return ""
	}
	c, _ := body["content"].(string)
	if c == "" {
		// markdown 消息的正文在 markdown.content 里（manage 的回复多用 markdown）
		if m, ok := body["markdown"].(map[string]interface{}); ok {
			c, _ = m["content"].(string)
		}
	}
	return c
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

// TestPluginListShowsRegisteredServices covers 插件列表.
func TestPluginListShowsRegisteredServices(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	body := h.sayBody("G1", "U_ADMIN", "admin", "/插件列表")
	if body == nil {
		t.Fatal("no reply")
	}
	if mt, _ := body["msg_type"].(float64); int(mt) != 2 {
		t.Fatalf("插件列表应以 markdown 消息(msg_type=2)返回: %#v", body)
	}
	if c, _ := body["content"].(string); c != "" {
		t.Fatalf("markdown 消息 content 必须为空: %q", c)
	}
	md, _ := body["markdown"].(map[string]interface{})
	got, _ := md["content"].(string)
	if got == "" {
		t.Fatal("no markdown reply")
	}
	for _, want := range []string{"## 插件列表", "个插件", "> 1. ", "**", " — ", "base16384", "choose", "chrev", "breakrepeat", "✅", "图例：✅ 已启用  ⛔ 本群已禁用"} {
		if !strings.Contains(got, want) {
			t.Fatalf("插件列表 missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "```") {
		t.Fatalf("插件列表不应使用 text 代码块，应为块引用列表:\n%s", got)
	}
	if !strings.Contains(got, "> 1. ✅ **") && !strings.Contains(got, "> 1. ⛔ **") {
		t.Fatalf("插件列表条目应为块引用有序列表:\n%s", got)
	}
}

// TestServiceListRendersOrFallsBack: 服务列表 is an image when a font is
// available and a text list otherwise — never an error.
func TestServiceListRendersOrFallsBack(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	body := h.sayBody("G1", "U_USER", "member", "/服务列表")
	if body == nil {
		t.Fatal("no reply")
	}
	switch mt := int(body["msg_type"].(float64)); mt {
	case 7:
		media, ok := body["media"].(map[string]interface{})
		if !ok || media["file_info"] == "" {
			t.Fatalf("image reply without media.file_info: %v", body)
		}
	case 0:
		content, _ := body["content"].(string)
		if !strings.Contains(content, "服务列表（") {
			t.Fatalf("text fallback malformed: %q", content)
		}
		for _, want := range []string{"choose", "chrev"} {
			if !strings.Contains(content, want) {
				t.Fatalf("service list missing %q:\n%s", want, content)
			}
		}
	default:
		t.Fatalf("unexpected msg_type %d: %v", mt, body)
	}
}

// TestServiceListCardMatchesUpstream proves the card comes from rendercard:
// upstream lays the grid out at (290+24)*3+24 = 966 px wide, while the built-in
// fallback renderer uses 720.
func TestServiceListCardMatchesUpstream(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	body := h.sayBody("G1", "U_USER", "member", "/服务列表")
	if body == nil || int(body["msg_type"].(float64)) != 7 {
		t.Skip("rendercard assets/fonts unavailable")
	}
	var raw []byte
	for _, r := range h.fp.Requests() {
		var m map[string]interface{}
		if json.Unmarshal(r.Body, &m) != nil {
			continue
		}
		if s, ok := m["file_data"].(string); ok {
			raw, _ = base64.StdEncoding.DecodeString(s)
		}
	}
	if len(raw) == 0 {
		t.Fatal("no base64 upload found")
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("upload is not a PNG: %v", err)
	}
	if got := img.Bounds().Dx(); got != 966 {
		t.Fatalf("card width = %d, want 966 (rendercard layout)", got)
	}
	if os.Getenv("NB_WRITE_CARD") != "" {
		_ = os.WriteFile(os.Getenv("NB_WRITE_CARD"), raw, 0o644)
	}
}

// TestDisableAndEnableViaZbputils proves the inherited 禁用/启用 commands work.
func TestDisableAndEnableViaZbputils(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	if got := h.say("G1", "U_ADMIN", "admin", "/禁用 chrev"); !strings.Contains(got, "已禁用") {
		t.Fatalf("disable reply = %q", got)
	}
	// disabled in this group -> 翻转 should not answer
	if got := h.say("G1", "U_USER", "member", "翻转 abc"); got != "" {
		t.Fatalf("chrev still answered after disable: %q", got)
	}
	// a different group is unaffected
	if got := h.say("G2", "U_USER", "member", "翻转 abc"); got == "" {
		t.Fatal("chrev should still work in another group")
	}
	if got := h.say("G1", "U_ADMIN", "admin", "/启用 chrev"); !strings.Contains(got, "已启用") {
		t.Fatalf("enable reply = %q", got)
	}
	if got := h.say("G1", "U_USER", "member", "翻转 abc"); got == "" {
		t.Fatal("chrev did not come back after enable")
	}
}

// TestNonAdminCannotManage ensures permission gating still applies.
func TestNonAdminCannotManage(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	if got := h.say("G1", "U_USER", "member", "/禁用 chrev"); got != "" {
		t.Fatalf("normal member managed plugins: %q", got)
	}
	if got := h.say("G1", "U_USER", "member", "翻转 abc"); got == "" {
		t.Fatal("chrev should be untouched")
	}
}

// TestGroupAdminCanManage covers the admin (not super user) path.
func TestGroupAdminCanManage(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	if got := h.say("G1", "U_GROUPADMIN", "admin", "/禁用 chrev"); !strings.Contains(got, "已禁用") {
		t.Fatalf("group admin disable reply = %q", got)
	}
	if got := h.say("G1", "U_GROUPADMIN", "admin", "/插件状态 chrev"); !strings.Contains(got, "本群启用: false") {
		t.Fatalf("state reply = %q", got)
	}
}

// TestManageHelp：/管理菜单 现在是"markdown 摘要 + 内联按钮"，
// 常用操作交给按钮，带参数的命令仍写在正文里。
func TestManageHelp(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	got := h.say("G1", "U_ADMIN", "admin", "/管理菜单")
	for _, want := range []string{"插件管理", "启用 插件名", "用法 插件名"} {
		if !strings.Contains(got, want) {
			t.Fatalf("菜单缺少 %q:\n%s", want, got)
		}
	}
}

// TestMyIDRevealsOpenID is how a user learns the value for super_openids.
func TestMyIDRevealsOpenID(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	got := h.say("G1", "U_ADMIN", "admin", "/我的ID")
	if !strings.Contains(got, "U_ADMIN") {
		t.Fatalf("我的ID did not return the openid: %q", got)
	}
	if !strings.Contains(got, "数字 ID") {
		t.Fatalf("我的ID should include the numeric id: %q", got)
	}
}

// TestUsageCommand covers /用法 插件名 — the ZeroBot way to read one plugin's help.
func TestUsageCommand(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	body := h.sayBody("G1", "U_USER", "member", "/用法 chrev")
	if body == nil {
		t.Fatal("no reply for /用法")
	}
	// Upstream renders a title card; a text fallback is fine too, but it must not
	// be an error message.
	if c, _ := body["content"].(string); strings.HasPrefix(c, "没有找到") || strings.HasPrefix(c, "该服务无帮助") {
		t.Fatalf("/用法 chrev failed: %q", c)
	}
	if int(body["msg_type"].(float64)) == 0 {
		if c, _ := body["content"].(string); !strings.Contains(c, "chrev") {
			t.Fatalf("/用法 reply does not name the plugin: %q", c)
		}
	}
}

// TestResponseAndSilence covers the inherited 沉默/响应 switches.
func TestResponseAndSilence(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	if got := h.say("G1", "U_ADMIN", "admin", "/沉默"); !strings.Contains(got, "休息") {
		t.Fatalf("silence reply = %q", got)
	}
	// 沉默 only gates control-managed plugins.
	if got := h.say("G1", "U_USER", "member", "翻转 abc"); got != "" {
		t.Fatalf("bot still answered while silent: %q", got)
	}
	if got := h.say("G1", "U_ADMIN", "admin", "/响应"); !strings.Contains(got, "工作") {
		t.Fatalf("response reply = %q", got)
	}
	if got := h.say("G1", "U_USER", "member", "翻转 abc"); got == "" {
		t.Fatal("bot did not resume after 响应")
	}
}

// TestManageCommandsRequireSlash: manage 的指令必须带 / 前缀，不带时给一次提示。
func TestManageCommandsRequireSlash(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	if got := h.say("G1", "U_ADMIN", "admin", "插件列表"); !strings.Contains(got, "请在指令前加 /") {
		t.Fatalf("缺少前缀时应提示，实际: %q", got)
	}
	if got := h.say("G1", "U_ADMIN", "admin", "/插件列表"); strings.Contains(got, "请在指令前加 /") || !strings.Contains(got, "插件") {
		t.Fatalf("带前缀时应正常执行，实际: %q", got)
	}
}

// TestGlobalSilenceCoversGrantedGroups: 全局沉默要能压住"已经自动开启过"的群，
// 并且新群不再自动开启；全局响应后恢复。
func TestGlobalSilenceCoversGrantedGroups(t *testing.T) {
	h := newHarnessCfg(t, nb.Config{SuperOpenIDs: []string{"U_OWNER"}})
	defer h.close()
	t.Cleanup(func() { _ = h.say("G1", "U_OWNER", "member", "/全局响应") })

	// G1 先说一句 → 基座自动开启；再确认插件能回
	if got := h.say("G1", "U_USER", "member", "翻转 abc"); got == "" {
		t.Fatal("baseline: G1 应当响应")
	}
	// 普通群管可以沉默本群
	if got := h.say("G1", "U_ADMIN", "admin", "/沉默"); !strings.Contains(got, "休息") {
		t.Fatalf("silence reply = %q", got)
	}
	if got := h.say("G1", "U_ADMIN", "admin", "/响应"); !strings.Contains(got, "工作") {
		t.Fatalf("response reply = %q", got)
	}

	// 超管全局沉默
	if got := h.say("G1", "U_OWNER", "member", "/全局沉默"); !strings.Contains(got, "全部位置设为休息") {
		t.Fatalf("全局沉默 reply = %q", got)
	}
	if got := h.say("G1", "U_USER", "member", "翻转 abc"); got != "" {
		t.Fatalf("全局沉默后 G1 仍在响应: %q", got)
	}
	// 新群第一条消息也不该自动开启
	if got := h.say("G_NEW", "U_USER", "member", "翻转 abc"); got != "" {
		t.Fatalf("全局沉默后新群被自动开启: %q", got)
	}
	// 私聊同样静默（可能附带一条"私聊受全局开关控制"的说明，那不是插件回复）
	if got := h.sayC2C("U_USER", "翻转 abc"); got != "" && !strings.Contains(got, "私聊里托管插件默认静默") {
		t.Fatalf("全局沉默后私聊仍在响应: %q", got)
	}

	// 超管全局响应 → 全部恢复
	if got := h.say("G1", "U_OWNER", "member", "/全局响应"); !strings.Contains(got, "全部位置") {
		t.Fatalf("全局响应 reply = %q", got)
	}
	if got := h.say("G1", "U_USER", "member", "翻转 abc"); got == "" {
		t.Fatal("全局响应后 G1 未恢复")
	}
}

// TestGlobalSwitchIsSuperUserOnly: 普通群管不能用全局开关。
func TestGlobalSwitchIsSuperUserOnly(t *testing.T) {
	h := newHarness(t) // 没有配置超管
	defer h.close()

	if got := h.say("G1", "U_ADMIN", "admin", "/全局沉默"); got != "" {
		t.Fatalf("非超管不应能全局沉默: %q", got)
	}
	if got := h.say("G1", "U_USER", "member", "翻转 abc"); got == "" {
		t.Fatal("非超管尝试后不应影响正常响应")
	}
}

// TestMediaUsageCommand: P3 观测命令能报出配额状态。
func TestMediaUsageCommand(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	got := h.say("G1", "U_ADMIN", "admin", "/素材用量")
	if !strings.Contains(got, "素材库用量") {
		t.Fatalf("缺少标题: %q", got)
	}
	if !strings.Contains(got, "尚未校准") && !strings.Contains(got, "/") {
		t.Fatalf("用量信息不完整: %q", got)
	}
	for _, want := range []string{"主动清理", "强制清理", "累计淘汰"} {
		if !strings.Contains(got, want) {
			t.Fatalf("缺少 %q: %q", want, got)
		}
	}
	// 普通成员不能看
	if got := h.say("G1", "U_USER", "member", "/素材用量"); got != "" {
		t.Fatalf("普通成员不应看到用量: %q", got)
	}
}

// TestSelfTest: 「指令没反应」时的自检入口，必须总能回话。
func TestSelfTest(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	// 先把本群静默，确认自检不受响应开关影响
	_ = h.say("G1", "U_ADMIN", "admin", "/沉默")

	got := h.say("G1", "U_ADMIN", "admin", "/框架自检")
	for _, want := range []string{"运行自检", "收到事件", "发送消息", "已注册服务", "结论"} {
		if !strings.Contains(got, want) {
			t.Fatalf("自检缺少 %q:\n%s", want, got)
		}
	}
	if !strings.Contains(got, "本群响应：**已关闭**") {
		t.Fatalf("应当报告本群已静默:\n%s", got)
	}
}

// sayFullAs 以 GROUP_MESSAGE_CREATE（全量消息，没有 at）投递一条发言。
func (h *harness) sayFullAs(group, user, role, text string) string {
	h.t.Helper()
	h.n++
	ev := fakeplatform.EventFullAs(group, user, role, text, "MSG_FULL_"+itoa(h.n))
	if err := h.bot.Feed(ev); err != nil {
		h.t.Fatalf("feed full %q: %v", text, err)
	}
	select {
	case r := <-h.fp.Sent:
		var body map[string]interface{}
		_ = json.Unmarshal(r.Body, &body)
		if c, _ := body["content"].(string); c != "" {
			return c
		}
		if m, ok := body["markdown"].(map[string]interface{}); ok {
			if c, _ := m["content"].(string); c != "" {
				return c
			}
		}
		return ""
	case <-time.After(5 * time.Second):
		return ""
	}
}

// TestManageFullMessageWithoutAt: 开了「接收全量消息」后，管理员不 @ 机器人
// 也应该能触发管理指令（其他插件此时已经能响应，manage 不能掉队）。
func TestManageFullMessageWithoutAt(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	h.n++
	raw := fmt.Sprintf(`{"id":"EVT_RA%d","op":0,"s":%d,"t":"GROUP_MSG_RECEIVE","d":{"group_openid":"G1","op_member_openid":"U_ADMIN","timestamp":1794896000}}`, h.n, h.n)
	if err := h.bot.Feed([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)

	got := h.sayFullAs("G1", "U_ADMIN", "admin", "/插件列表")
	if !strings.Contains(got, "插件") {
		t.Fatalf("全量消息无 @ 时 manage 应当响应: %q", got)
	}
	// 普通成员也能看列表（只读信息），但**不能**改插件状态
	if got := h.sayFullAs("G1", "U_USER", "member", "/插件列表"); !strings.Contains(got, "插件") {
		t.Fatalf("普通成员应当能看到插件列表: %q", got)
	}
	if got := h.sayFullAs("G1", "U_USER", "member", "/禁用 chrev"); got != "" {
		t.Fatalf("普通成员不应能禁用插件: %q", got)
	}
}

// TestManageLeadingSpace: @ 机器人时平台会留下一个空格（" /插件列表"），
// 剥前缀时必须先 trim，否则 manage 会静默不响应。
func TestManageLeadingSpace(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	for _, content := range []string{" /插件列表", "  /插件列表"} {
		if got := h.say("G1", "U_ADMIN", "admin", content); !strings.Contains(got, "插件") {
			t.Fatalf("content=%q 应当响应: %q", content, got)
		}
	}
}

// TestUsageWithoutMention: /用法 不应该要求 @（上游 zbputils 的实现是 OnlyToMe，
// 开了全量消息后管理员不 @ 就完全没反应）。这里接管后返回 markdown 帮助。
func TestUsageWithoutMention(t *testing.T) {
	h := newHarness(t)
	defer h.close()

	// 开全量消息，模拟"不 @ 机器人也能触发"
	h.n++
	raw := fmt.Sprintf(`{"id":"EVT_RA%d","op":0,"s":%d,"t":"GROUP_MSG_RECEIVE","d":{"group_openid":"G1","op_member_openid":"U_ADMIN","timestamp":1794896000}}`, h.n, h.n)
	if err := h.bot.Feed([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)

	body := h.sayBody("G1", "U_ADMIN", "admin", "/用法 manager")
	if body == nil {
		t.Fatal("/用法 manager 没有回复")
	}
	// 与 ZBP 一致：返回标题卡（图片）；渲染不可用时才退回文本
	if mt, _ := body["msg_type"].(float64); mt == 7 {
		if body["media"] == nil {
			t.Fatal("图片消息里没有 media")
		}
	} else if c, _ := body["content"].(string); !strings.Contains(c, "群管") {
		if m, ok := body["markdown"].(map[string]interface{}); ok {
			c, _ = m["content"].(string)
		}
		if !strings.Contains(c, "群管") {
			t.Fatalf("/用法 manager 回复既不是图片也没有帮助文本: %v", body)
		}
	}

	if got := h.say("G1", "U_ADMIN", "admin", "/用法 不存在的服务"); !strings.Contains(got, "没有找到指定服务") {
		t.Fatalf("未知服务的提示不对: %q", got)
	}
}

// /启用 /禁用 /还原：必须真的改变 control 状态（之前只有帮助文本、没有处理器）。
func TestEnableDisableRestore(t *testing.T) {
	h := newHarness(t)
	defer h.close()
	gid := h.gid("G_EN")

	// 先确认 chrev 默认是启用的
	if got := h.say("G_EN", "U_ADMIN", "admin", "/插件状态 chrev"); !strings.Contains(got, "本群启用: true") {
		t.Fatalf("初始状态不对:\n%s", got)
	}

	got := h.say("G_EN", "U_ADMIN", "admin", "/禁用 chrev")
	if !strings.Contains(got, "已禁用") {
		t.Fatalf("/禁用 没有生效:\n%s", got)
	}
	if got := h.say("G_EN", "U_ADMIN", "admin", "/插件状态 chrev"); !strings.Contains(got, "本群启用: false") {
		t.Fatalf("禁用后状态没变:\n%s", got)
	}

	got = h.say("G_EN", "U_ADMIN", "admin", "/启用 chrev")
	if !strings.Contains(got, "已启用") {
		t.Fatalf("/启用 没有生效:\n%s", got)
	}
	if got := h.say("G_EN", "U_ADMIN", "admin", "/插件状态 chrev"); !strings.Contains(got, "本群启用: true") {
		t.Fatalf("启用后状态没变:\n%s", got)
	}

	// 还原：禁用后 /还原 应回到默认（chrev 默认启用）
	_ = h.say("G_EN", "U_ADMIN", "admin", "/禁用 chrev")
	got = h.say("G_EN", "U_ADMIN", "admin", "/还原 chrev")
	if !strings.Contains(got, "已恢复") {
		t.Fatalf("/还原 没有生效:\n%s", got)
	}
	if got := h.say("G_EN", "U_ADMIN", "admin", "/插件状态 chrev"); !strings.Contains(got, "本群启用: true") {
		t.Fatalf("还原后没回到默认:\n%s", got)
	}

	// 不存在的插件要有明确提示
	got = h.say("G_EN", "U_ADMIN", "admin", "/启用 不存在的插件")
	if !strings.Contains(got, "没有名为") {
		t.Fatalf("未知插件没有提示:\n%s", got)
	}
	_ = gid
}
