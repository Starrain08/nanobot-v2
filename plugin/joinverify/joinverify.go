// Package joinverify 是「入群后验证」：新人进群先做一道手性碳验证题，
// 通过才留下，超时或连错 N 次就移出群聊。
//
// 为什么是「入群后」而不是「申请阶段」：官方只有在机器人是群管理员时才推
// GROUP_JOIN_REQUEST，而很多群并不走审批；GROUP_MEMBER_ADD 的覆盖面更广。
// 代价是失败只能踢人（需要机器人是管理员 + 群主开了「移除群成员」）。
package joinverify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/textutil"
	"github.com/FloatTech/NanoBot/v2/plugin/guard"
	"github.com/sirupsen/logrus"

	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
)

// config 是每群的验证配置。
type config struct {
	Enabled     bool `json:"enabled"`
	TimeoutSec  int  `json:"timeout_sec"`
	MaxAttempts int  `json:"max_attempts"`
	// JoinMute 开启后新成员入群先禁言，验证通过自动解除；失败/超时按原逻辑处理。
	JoinMute bool `json:"join_mute,omitempty"`
}

func defaultConfig() config {
	return config{Enabled: false, TimeoutSec: 600, MaxAttempts: 3}
}

type plugin struct {
	mu       sync.Mutex
	cfg      map[int64]config
	sessions map[sessionKey]*session
	sendFail map[sessionKey]int // 题面发送连续失败次数
	path     string
	rng      *rand.Rand
}

type sessionKey struct{ gid, uid int64 }

type session struct {
	// mu 保护下面所有可变字段。ZeroBot 对每个事件起 goroutine，
	// 按钮回调与"换一题/超时"会并发访问同一个 session。
	mu       sync.Mutex
	key      sessionKey
	ch       *challenge
	selected map[string]bool
	started  time.Time
	deadline time.Time
	attempts int
	cfg      config
	test     bool // 测试模式：失败/超时不踢人
	muted    bool // 本次会话是否已成功施加加入禁言
	timer    *time.Timer
	// confirming 为 true 表示用户已点过一次「提交」、当前处于“展示已选格子等待确认”阶段。
	// 避免误选/上一题残留格子未重置就继续选，导致直接消耗一次机会；也把当前选择明确列给用户。
	confirming bool
}

// snapshot 返回当前题目与已选格子的拷贝（调用方无需持锁）。
func (s *session) snapshot() (*challenge, map[string]bool, int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sel := make(map[string]bool, len(s.selected))
	for k, v := range s.selected {
		sel[k] = v
	}
	return s.ch, sel, s.attempts, s.cfg.MaxAttempts
}

// expired 判断是否已超时。
func (s *session) expired() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Now().After(s.deadline)
}

// toggle 切换一个格子的选中状态。
func (s *session) toggle(cell string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.confirming = false
	if s.selected[cell] {
		delete(s.selected, cell)
		return
	}
	s.selected[cell] = true
}

// clear 清空选择。
func (s *session) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.selected = map[string]bool{}
	s.confirming = false
}

// submitStage 推进「提交」的两段式确认：
// 第一次调用返回 false（进入待确认，不消耗机会），第二次调用返回 true（真正判卷）。
func (s *session) submitStage() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.confirming {
		s.confirming = false
		return true
	}
	s.confirming = true
	return false
}

func (s *session) cancelConfirm() {
	s.mu.Lock()
	s.confirming = false
	s.mu.Unlock()
}

// bumpAttempt 增加一次机会消耗，返回剩余次数。
func (s *session) bumpAttempt() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attempts++
	return s.cfg.MaxAttempts - s.attempts
}

// reseed 换一道新题并重置选择/截止时间。
func (s *session) reseed(ch *challenge) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ch = ch
	s.selected = map[string]bool{}
	s.confirming = false
	s.deadline = time.Now().Add(time.Duration(s.cfg.TimeoutSec) * time.Second)
}

// setTimer 记录定时器（供 finish 停止）。
func (s *session) setTimer(t *time.Timer) {
	s.mu.Lock()
	s.timer = t
	s.mu.Unlock()
}

// stopTimer 停掉定时器。
func (s *session) stopTimer() {
	s.mu.Lock()
	t := s.timer
	s.timer = nil
	s.mu.Unlock()
	if t != nil {
		t.Stop()
	}
}

func (s *session) setMuted(v bool) {
	s.mu.Lock()
	s.muted = v
	s.mu.Unlock()
}

func (s *session) isMuted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.muted
}

// 题面发送失败后的重试策略。
var (
	retryDelay     = 60 * time.Second // 失败后等多久重新发题
	maxSendRetries = 3                // 连续失败几次就放弃（不再无限重试）
)

// SetRetryDelayForTest 只给测试用：缩短"发送失败后重试"的等待时间。
func SetRetryDelayForTest(d time.Duration) { retryDelay = d }

var p = &plugin{
	cfg:      map[int64]config{},
	sessions: map[sessionKey]*session{},
	sendFail: map[sessionKey]int{},
	rng:      rand.New(rand.NewSource(time.Now().UnixNano())),
}

func init() {
	p.load()
	// 入群验证依赖主动消息：入群/退群/超时不支持被动回复，题面和提示只能主动发送。
	// 需要主动消息的命令先由 guard 统一前置检查；按钮刷新/超时等事件路径仍在
	// sendChallenge / sendText 内用 guard.ProactiveAllowed 兜底。
	guard.RequireProactive(`^开启入群验证$`, `^测试入群验证$`, `^入群验证测试$`)

	engine := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		// 插件本身默认开着（否则连 /开启入群验证 都发不出来），
		// 是否真的验人由每群的 config.Enabled 决定，默认关闭。
		DisableOnDefault: false,
		Brief:            "入群验证",
		Help: "- /开启入群验证 / 关闭入群验证\n" +
			"- /入群验证状态\n" +
			"- /入群验证禁言 开启|关闭（入群期间禁言，验证通过自动解除）\n" +
			"- /入群验证超时 秒数（设置验证时限，默认 600 秒）\n",
	})

	// 新成员入群
	engine.OnNotice().SetBlock(false).Handle(func(ctx *zero.Ctx) {
		if ctx.Event.NoticeType != "group_increase" || ctx.Event.UserID == ctx.Event.SelfID {
			return
		}
		p.onJoin(ctx)
	})

	// 退群：正在验证的人自己退了，直接取消会话（不踢人、不提示）
	engine.OnNotice().SetBlock(false).Handle(func(ctx *zero.Ctx) {
		if ctx.Event.NoticeType != "group_decrease" {
			return
		}
		p.cancel(ctx, ctx.Event.GroupID, ctx.Event.UserID)
	})

	// 按钮回调
	engine.OnNotice().SetBlock(false).Handle(func(ctx *zero.Ctx) {
		if ctx.Event.NoticeType != "interaction" {
			return
		}
		p.onInteraction(ctx)
	})

	engine.OnFullMatch("开启入群验证", zero.OnlyGroup, zero.AdminPermission).SetBlock(true).
		Handle(func(ctx *zero.Ctx) { p.setEnabled(ctx, true) })

	engine.OnFullMatch("关闭入群验证", zero.OnlyGroup, zero.AdminPermission).SetBlock(true).
		Handle(func(ctx *zero.Ctx) { p.setEnabled(ctx, false) })

	engine.OnFullMatch("入群验证状态", zero.OnlyGroup, zero.AdminPermission).SetBlock(true).
		Handle(func(ctx *zero.Ctx) { p.status(ctx) })

	muteRE := regexp.MustCompile(`^入群验证禁言\s*(开启|关闭)$`)
	muteOn := func(ctx *zero.Ctx) bool {
		return muteRE.MatchString(strings.TrimSpace(textutilPlain(ctx)))
	}
	engine.On("message", zero.OnlyGroup, zero.AdminPermission, muteOn).SetBlock(true).
		Handle(func(ctx *zero.Ctx) {
			m := muteRE.FindStringSubmatch(strings.TrimSpace(textutilPlain(ctx)))
			if len(m) >= 2 {
				p.setJoinMute(ctx, m[1] == "开启")
			}
		})
	timeoutRE := regexp.MustCompile(`^入群验证超时\s*(\d+)$`)
	timeoutRule := func(ctx *zero.Ctx) bool {
		return timeoutRE.MatchString(strings.TrimSpace(textutilPlain(ctx)))
	}
	engine.On("message", zero.OnlyGroup, zero.AdminPermission, timeoutRule).SetBlock(true).
		Handle(func(ctx *zero.Ctx) { p.setTimeoutCommand(ctx, timeoutRE) })
	engine.OnFullMatchGroup([]string{"测试入群验证", "入群验证测试"}, zero.OnlyGroup, zero.AdminPermission).
		SetBlock(true).Handle(func(ctx *zero.Ctx) { p.startTest(ctx) })
}

// ---- 配置与落盘 ----

func (p *plugin) load() {
	dir := filepath.Join("data", "JoinVerify")
	p.path = filepath.Join(dir, "config.json")
	_ = os.MkdirAll(dir, 0o755)
	raw, err := os.ReadFile(p.path)
	if err != nil {
		return
	}
	var m map[string]config
	if err := json.Unmarshal(raw, &m); err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, v := range m {
		gid, err := strconv.ParseInt(k, 10, 64)
		if err == nil {
			p.cfg[gid] = v
		}
	}
}

func (p *plugin) save() {
	p.mu.Lock()
	m := make(map[string]config, len(p.cfg))
	for gid, c := range p.cfg {
		m[strconv.FormatInt(gid, 10)] = c
	}
	path := p.path
	p.mu.Unlock()
	raw, _ := json.MarshalIndent(m, "", "  ")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, raw, 0o644)
}

func (p *plugin) configOf(gid int64) config {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.cfg[gid]
	if !ok {
		c = defaultConfig()
	}
	if c.TimeoutSec <= 0 {
		c.TimeoutSec = 600
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = 3
	}
	return c
}

func (p *plugin) setConfig(gid int64, c config) {
	p.mu.Lock()
	p.cfg[gid] = c
	p.mu.Unlock()
	p.save()
}

// ---- 指令 ----

// textutilPlain 取消息纯文本（忽略 @ 段），与插件其它命令保持一致。
func textutilPlain(ctx *zero.Ctx) string {
	return textutil.Plain(ctx)
}

// setJoinMute 开启/关闭入群禁言。
func (p *plugin) setJoinMute(ctx *zero.Ctx, on bool) {
	gid := ctx.Event.GroupID
	c := p.configOf(gid)
	c.JoinMute = on
	p.setConfig(gid, c)
	if on {
		if bot, ok := nb.BotOf(ctx.Event.SelfID); ok && !bot.InGroupAdmin(context.Background(), gid) {
			reply(ctx, "入群禁言已记录开启，但机器人不是本群管理员，实际禁言/解禁可能失败。\n"+
				"入群禁言：新成员入群后会被禁言，验证通过后自动解除（仅能禁言普通成员）。")
			return
		}
		reply(ctx, "入群禁言已开启：新成员入群后会被禁言，验证通过后自动解除。\n"+
			"（需要机器人是群管理员且有禁言权限，平台仅允许禁言普通成员）")
		return
	}
	reply(ctx, "入群禁言已关闭。")
}

// setTimeoutCommand 设置本群入群验证超时时间（秒）。
func (p *plugin) setTimeoutCommand(ctx *zero.Ctx, re *regexp.Regexp) {
	m := re.FindStringSubmatch(strings.TrimSpace(textutilPlain(ctx)))
	if len(m) < 2 {
		return
	}
	sec, err := strconv.Atoi(m[1])
	if err != nil || sec < 1 || sec > 30*24*3600 {
		reply(ctx, "超时时间必须是 1~2592000 秒（最多 30 天）。")
		return
	}
	gid := ctx.Event.GroupID
	c := p.configOf(gid)
	c.TimeoutSec = sec
	p.setConfig(gid, c)
	reply(ctx, "入群验证超时时间已设置为 %d 秒（%s）。\n对新加入的成员生效。", sec, formatTimeout(sec))
}

func formatTimeout(sec int) string {
	if sec%3600 == 0 {
		return fmt.Sprintf("%d 小时", sec/3600)
	}
	if sec%60 == 0 {
		return fmt.Sprintf("%d 分钟", sec/60)
	}
	return fmt.Sprintf("%d 秒", sec)
}

func (p *plugin) setEnabled(ctx *zero.Ctx, on bool) {
	gid := ctx.Event.GroupID
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		reply(ctx, "拿不到机器人实例，稍后再试。")
		return
	}

	if on {
		// 前置检查 1：入群事件不能被动回复，必须允许主动消息。
		if !guard.ProactiveAllowed(ctx) {
			reply(ctx, "无法开启：本群未允许机器人主动发送消息。\n"+
				"入群/退群事件不支持被动回复（官方 40034027），验证题只能走主动消息。\n"+
				"请群主在机器人资料页 → 设置 中打开「允许主动发送」，再执行 /开启入群验证。")
			return
		}
		// 前置检查 2：失败时要踢人，需要机器人是管理员且群主开了移除权限。
		if !bot.InGroupAdmin(context.Background(), gid) {
			reply(ctx, "提示：机器人不是本群管理员，验证失败时将无法自动移出成员。\n"+
				"（仍会开启验证，但请群主把机器人设为管理员并允许「移除群成员」）")
		}
	}

	c := p.configOf(gid)
	c.Enabled = on
	p.setConfig(gid, c)
	if on {
		reply(ctx, "入群验证已开启。\n新成员入群后会收到一道手性碳验证题：\n· 时限 %d 秒\n· 最多 %d 次机会\n· 超时或连错将移出群聊（需机器人是管理员且群主开了「移除群成员」）", c.TimeoutSec, c.MaxAttempts)
		return
	}
	reply(ctx, "入群验证已关闭。")
}

func (p *plugin) status(ctx *zero.Ctx) {
	gid := ctx.Event.GroupID
	c := p.configOf(gid)
	state := "关闭"
	if c.Enabled {
		state = "开启"
	}
	p.mu.Lock()
	pending := 0
	for k := range p.sessions {
		if k.gid == gid {
			pending++
		}
	}
	p.mu.Unlock()
	muteState := "关闭"
	if c.JoinMute {
		muteState = "开启"
	}
	reply(ctx, "入群验证：%s\n· 入群禁言：%s\n· 时限：%d 秒\n· 次数：%d 次\n· 当前待验证：%d 人", state, muteState, c.TimeoutSec, c.MaxAttempts, pending)
}

// ---- 主流程 ----

func (p *plugin) onJoin(ctx *zero.Ctx) {
	gid := ctx.Event.GroupID
	c := p.configOf(gid)
	if !c.Enabled {
		return
	}
	p.start(ctx, ctx.Event.UserID, c, false)
}

func (p *plugin) startTest(ctx *zero.Ctx) {
	c := p.configOf(ctx.Event.GroupID)
	c.Enabled = true
	p.start(ctx, ctx.Event.UserID, c, true)
}

// muteMember 在入群时禁言新成员，mute_expire_at 设为验证时限 + 重试宽限。
// 平台要求 op=add/update/del；解除禁言用 op=del。
func (p *plugin) muteMember(ctx *zero.Ctx, s *session) error {
	if !s.cfg.JoinMute || s.test {
		return nil
	}
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		return fmt.Errorf("拿不到机器人实例")
	}
	gOID, ok1 := bot.IDs().OID(s.key.gid)
	mOID, ok2 := bot.IDs().OID(s.key.uid)
	if !ok1 || !ok2 {
		return fmt.Errorf("拿不到群/成员 OpenID")
	}
	// 平台单次禁言上限是 30 天；验证时限本身最多也设为 30 天，所以加宽限后要夹紧。
	muteDur := time.Duration(s.cfg.TimeoutSec)*time.Second + 5*time.Minute
	if maxMute := 30 * 24 * time.Hour; muteDur > maxMute {
		muteDur = maxMute
	}
	expire := time.Now().Add(muteDur).Format(time.RFC3339)
	if err := bot.SetMute(context.Background(), gOID, []nb.MuteOp{{
		Op: "add", MemberOpenID: mOID, MuteExpireAt: expire,
	}}); err != nil {
		return err
	}
	s.setMuted(true)
	return nil
}

func (p *plugin) unmuteMember(ctx *zero.Ctx, gid, uid int64) error {
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		return fmt.Errorf("拿不到机器人实例")
	}
	gOID, ok1 := bot.IDs().OID(gid)
	mOID, ok2 := bot.IDs().OID(uid)
	if !ok1 || !ok2 {
		return fmt.Errorf("拿不到群/成员 OpenID")
	}
	return bot.SetMute(context.Background(), gOID, []nb.MuteOp{{
		Op: "del", MemberOpenID: mOID,
	}})
}

func (p *plugin) start(ctx *zero.Ctx, uid int64, c config, test bool) {
	p.startSession(ctx, uid, c, test, false)
}

func (p *plugin) startSession(ctx *zero.Ctx, uid int64, c config, test bool, alreadyMuted bool) {
	key := sessionKey{gid: ctx.Event.GroupID, uid: uid}
	p.mu.Lock()
	if old, ok := p.sessions[key]; ok {
		old.stopTimer() // 走 s.mu，别直接碰 old.timer（与 stopTimer/finish 的加锁约定一致）
		delete(p.sessions, key)
	}
	ch := newChallenge(p.rng)
	s := &session{
		key: key, ch: ch, selected: map[string]bool{},
		started: time.Now(), cfg: c, test: test,
		muted: alreadyMuted && c.JoinMute && !test,
	}
	s.deadline = s.started.Add(time.Duration(c.TimeoutSec) * time.Second)
	p.sessions[key] = s
	timeout := time.Duration(c.TimeoutSec) * time.Second
	p.mu.Unlock()

	if test {
		sendText(ctx, "（测试模式，不会踢人）")
	} else if c.JoinMute && !alreadyMuted {
		if err := p.muteMember(ctx, s); err != nil {
			logrus.Warnf("[joinverify] 入群禁言失败（gid=%d uid=%d）: %v", key.gid, key.uid, err)
			sendText(ctx, "入群禁言设置失败："+err.Error()+"\n（请确认机器人是群管理员且有禁言权限；验证仍会继续）")
		}
	}
	if !p.sendChallenge(ctx, s, "") {
		p.abortAndRetry(ctx, s, "题面发送失败")
		return
	}

	s.setTimer(time.AfterFunc(timeout, func() {
		p.onTimeout(ctx, key, s)
	}))
}

// sendChallenge 把题面渲染成**一条** markdown 消息（文字 + 图片 + 按钮）。
//
// 以前是"图片消息 + 文字按钮消息"两条，群里刷屏；官方 markdown 支持
// 图文混排（![alt](url)），图片走素材管理上传拿 qqbot-media:// 引用，
// 于是文字、题面图、按钮可以合并成一条。
//
// 返回 false 表示没发出去（调用方会作废本次并安排重试）。
func (p *plugin) sendChallenge(ctx *zero.Ctx, s *session, intro string) bool {
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		return false
	}
	gid := s.key.gid

	// 入群事件不支持 event_id 被动回复（会 40034027），只能发主动消息。
	if !guard.ProactiveAllowed(ctx) {
		logrus.Warnf("[joinverify] 本群不允许主动消息，无法发送验证题（gid=%d）", gid)
		return false
	}

	ch, _, attempts, maxAttempts := s.snapshot()
	if ch == nil {
		return false
	}

	// 题面图：本地 PNG → 素材上传 → markdown 图片引用（单条消息图文混排）
	var buf bytes.Buffer
	if err := png.Encode(&buf, ch.img); err != nil {
		logrus.Warnf("[joinverify] 题面图片编码失败: %v", err)
		return false
	}
	upctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	imgMD, err := bot.MarkdownImageFromBytes(upctx, buf.Bytes(), "joinverify.png", "题面", 660, 457)
	cancel()
	if err != nil {
		logrus.Warnf("[joinverify] 题面上传素材失败（gid=%d）: %v", gid, err)
		return false
	}

	left := maxAttempts - attempts
	at := nb.MarkdownAt(ctx, s.key.uid)
	// 剩余时间按**入群那一刻**算：换题只换图、不重置超时定时器，
	// 所以文案必须说清"换题不延长"，否则用户会以为还有整整一个周期。
	hardDeadline := s.started.Add(time.Duration(s.cfg.TimeoutSec) * time.Second)
	remain := int(time.Until(hardDeadline).Seconds())
	if remain < 0 {
		remain = 0
	}
	text := fmt.Sprintf("%s欢迎 %s 加入本群，本群已开启验证。\n"+
		"请选择图中**所有含手性碳的区域**，然后点「提交」。\n"+
		"剩余约 **%d 秒**（自入群起算，换题不延长时间）；超时或验证失败将自动移出。"+
		"您还可以更换 %d 次题目。\n"+
		"选择不会自动覆盖：误点/改答案请先点「重置」；点「提交」会先列出当前已选格子供确认。\n\n%s\n\n"+
		"提示：共有 **%d** 个正确区域。",
		func() string {
			if intro == "" {
				return ""
			}
			return intro + "\n"
		}(),
		at, remain, left, imgMD, len(ch.Answer))

	kb := p.keyboard(s, ctx.Event.SelfID)
	if id := ctx.SendGroupMessage(gid, []message.Segment{
		nb.MarkdownSegment(text),
		nb.KeyboardSegment(kb),
	}); id == 0 {
		logrus.Warnf("[joinverify] 题面发送失败（gid=%d uid=%d），本次验证作废并安排重试", gid, s.key.uid)
		return false
	}
	return true
}

// keyboard 生成 4 行按钮：3 行格子 + 1 行操作。
func (p *plugin) keyboard(s *session, selfID int64) nb.Keyboard {
	_, selected, _, _ := s.snapshot()
	memberOID := ""
	if b, ok := nb.BotOf(selfID); ok {
		if oid, ok := b.IDs().OID(s.key.uid); ok {
			memberOID = oid
		}
	}
	perm := &nb.Permission{Type: 2}
	if memberOID != "" {
		perm = &nb.Permission{Type: 0, SpecifyUserIDs: []string{memberOID}}
	}
	mk := func(label, data string) nb.Button {
		return nb.Button{
			ID:         data,
			RenderData: &nb.RenderData{Label: label, VisitedLabel: label, Style: 1},
			Action: &nb.Action{
				Type: 1, Data: data, Permission: perm,
				UnsupportTips: "当前客户端不支持该按钮",
			},
		}
	}

	rows := make([]nb.Row, 0, 4)
	for r := 0; r < rowsGrid; r++ {
		row := nb.Row{}
		for c := 0; c < cols; c++ {
			name := cellName(r, c)
			label := name
			if selected[name] {
				label = name + " ✓"
			}
			row.Buttons = append(row.Buttons, mk(label, "cell:"+name))
		}
		rows = append(rows, row)
	}
	rows = append(rows, nb.Row{Buttons: []nb.Button{
		mk("换一题", "next"), mk("重置", "reset"), mk("提交", "submit"),
	}})
	return nb.Keyboard{Content: &nb.KeyboardContent{Rows: rows}}
}

// onInteraction 处理按钮点击。
func (p *plugin) onInteraction(ctx *zero.Ctx) {
	gid := ctx.Event.GroupID
	// 必须用当前 notice 事件自带的回调数据：LastInteraction(gid) 只保留本群
	// 最新一次点击，用户快速连点多枚格子时会被后一次覆盖（例如点 E2 的
	// 处理协程读到 E3，导致选错格/丢格），多人同时验证时也会串人。
	hit, ok := nb.InteractionOf(ctx)
	if !ok {
		// 兼容非标准事件构造（例如单测手工拼 ctx 没有 RawEvent 字段）。
		bot, okBot := nb.BotOf(ctx.Event.SelfID)
		if !okBot {
			return
		}
		hit, ok = bot.LastInteraction(gid)
		if !ok {
			return
		}
	}
	key := sessionKey{gid: gid, uid: hit.UID}
	p.mu.Lock()
	s, ok := p.sessions[key]
	p.mu.Unlock()
	if !ok {
		// 点击者不是被验证的人（或会话已结束）：静默忽略，避免干扰。
		return
	}
	// 记录原始回调字段，便于区分平台回传的 button_data/button_id 与点击意图
	// （仅对存在验证会话的点击记录，避免刷其他菜单日志）。
	logrus.Infof("[joinverify] 按钮回调 gid=%d uid=%d interaction=%s data=%q button_id=%q", gid, hit.UID, hit.ID, hit.Data, hit.ButtonID)
	if s.expired() {
		p.fail(ctx, s, "验证超时")
		return
	}

	data := hit.Data
	switch {
	case strings.HasPrefix(data, "cell:"):
		cell := strings.TrimPrefix(data, "cell:")
		// 只接受当前题目的合法格子，避免旧题按钮/异常 data 污染选择集合。
		if ch, _, _, _ := s.snapshot(); ch != nil {
			valid := false
			for _, c := range ch.Cells {
				if c == cell {
					valid = true
					break
				}
			}
			if !valid {
				return
			}
		}
		s.toggle(cell)

	case data == "reset":
		s.clear()
		sendText(ctx, "已清空选择。")

	case data == "next":
		s.cancelConfirm()
		if left := s.bumpAttempt(); left < 0 {
			p.fail(ctx, s, "更换次数已用完")
			return
		}
		p.refresh(ctx, s, "已更换题目。")

	case data == "submit":
		_, selected, _, _ := s.snapshot()
		if len(selected) == 0 {
			s.cancelConfirm()
			sendText(ctx, "还没有选择任何格子，请先点击图中的答案区域。")
			return
		}
		if !s.submitStage() {
			// 先回显当前选择：误点/旧选择未清时用户能在这里发现，点「重置」后重选，
			// 不会因为直接判卷白白消耗一次机会。
			sendText(ctx, fmt.Sprintf("当前已选：%s\n确认无误请再点一次「提交」；如需修改请点「重置」后重新选择。", formatSelectedCells(selected)))
			return
		}
		p.judge(ctx, s)
	}
}

// judge 判卷。
func (p *plugin) judge(ctx *zero.Ctx, s *session) {
	ch, selected, _, _ := s.snapshot()
	ok := ch != nil && len(selected) == len(ch.Answer)
	if ok {
		for c := range ch.Answer {
			if !selected[c] {
				ok = false
				break
			}
		}
	}

	if ok {
		spent := int(time.Since(s.started).Seconds())
		wasMuted := s.isMuted()
		p.finish(s)
		text := fmt.Sprintf("验证通过，用时 %d 秒。", spent)
		if wasMuted {
			if err := p.unmuteMember(ctx, s.key.gid, s.key.uid); err != nil {
				logrus.Warnf("[joinverify] 验证通过但解除禁言失败（gid=%d uid=%d）: %v", s.key.gid, s.key.uid, err)
				text += "\n（解除禁言失败：" + err.Error() + "）"
			} else {
				s.setMuted(false)
			}
		}
		sendText(ctx, text)
		return
	}
	if left := s.bumpAttempt(); left <= 0 {
		p.fail(ctx, s, "验证失败")
		return
	} else {
		p.refresh(ctx, s, fmt.Sprintf("答案不对。你选择了：%s。还剩 %d 次机会。", formatSelectedCells(selected), left))
	}
}

// abortAndRetry 作废本次验证并安排稍后重发题面。
//
// 题面没发出去时不该让用户面对一个"没有题"的验证，也不该计一次错误；
// 直接结束会话，等一会儿重新开始（最多 maxSendRetries 次）。
func (p *plugin) abortAndRetry(ctx *zero.Ctx, s *session, reason string) {
	wasMuted := s.isMuted()
	key := s.key
	p.finish(s)

	p.mu.Lock()
	p.sendFail[key]++
	n := p.sendFail[key]
	p.mu.Unlock()

	if n > maxSendRetries {
		p.mu.Lock()
		delete(p.sendFail, key)
		p.mu.Unlock()
		if wasMuted {
			if err := p.unmuteMember(ctx, key.gid, key.uid); err != nil {
				logrus.Warnf("[joinverify] 放弃验证后解除禁言失败（gid=%d uid=%d）: %v", key.gid, key.uid, err)
			}
		}
		sendText(ctx, fmt.Sprintf("%s，已重试 %d 次仍未成功，请管理员检查机器人权限后手动重新验证。", reason, n-1))
		return
	}
	wait := retryDelay
	sendText(ctx, fmt.Sprintf("%s，%s 后重新发送题面（第 %d/%d 次重试）。", reason, wait, n, maxSendRetries))
	time.AfterFunc(wait, func() {
		p.mu.Lock()
		cur, ok := p.sessions[key]
		if ok && cur != nil {
			p.mu.Unlock()
			return // 已经重新开始了
		}
		p.mu.Unlock()
		p.startSession(ctx, key.uid, s.cfg, s.test, wasMuted)
	})
}

// refresh 换一道新题。
func (p *plugin) refresh(ctx *zero.Ctx, s *session, intro string) {
	// p.rng 不是并发安全的：start 是持 p.mu 用的，这里必须一致，
	// 否则并发点"换一题"会和入群同时抽题产生数据竞争。
	p.mu.Lock()
	ch := newChallenge(p.rng)
	p.mu.Unlock()
	s.reseed(ch)
	if !p.sendChallenge(ctx, s, intro) {
		p.abortAndRetry(ctx, s, "题面发送失败")
	}
}

func (p *plugin) onTimeout(ctx *zero.Ctx, key sessionKey, want *session) {
	p.mu.Lock()
	cur, ok := p.sessions[key]
	p.mu.Unlock()
	// 同一个 (群, 用户) 可能已经重新入群开了新会话，或已被取消：
	// 只有"还是当初那个会话"时才按超时处理，否则一律忽略。
	if !ok || cur != want {
		return
	}
	p.fail(ctx, want, "验证超时")
}

// cancel 取消某人的验证会话（对方在验证过程中退群时用）。
//
// 群里要能看到"这次验证为什么没了"，所以发一条提示；日志只留 Debug 级别的痕迹。
func (p *plugin) cancel(ctx *zero.Ctx, gid, uid int64) {
	key := sessionKey{gid: gid, uid: uid}
	p.mu.Lock()
	s, ok := p.sessions[key]
	delete(p.sessions, key)
	p.mu.Unlock()
	if !ok {
		return
	}
	s.stopTimer()
	logrus.Debugf("[joinverify] 验证对象退群，取消会话（gid=%d uid=%d）", gid, uid)

	if ctx == nil {
		return // 单测等无上下文场景
	}
	who := "验证对象"
	if name := ctx.CardOrNickName(uid); name != "" {
		who = name
	}
	sendText(ctx, who+"在验证期间退出了群聊，本次验证已自动取消。")
}

// fail 结束会话：非测试模式下把人踢出群。
func (p *plugin) fail(ctx *zero.Ctx, s *session, reason string) {
	p.finish(s)
	gid, uid := s.key.gid, s.key.uid
	if s.test {
		sendText(ctx, reason+"。（测试模式，不踢人）")
		return
	}
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		return
	}
	gOID, ok1 := bot.IDs().OID(gid)
	mOID, ok2 := bot.IDs().OID(uid)
	if !ok1 || !ok2 {
		sendText(ctx, reason+"，但拿不到成员的 OpenID，请管理员手动处理。")
		return
	}
	if err := bot.KickMember(context.Background(), gOID, mOID); err != nil {
		sendText(ctx, fmt.Sprintf("%s，自动移出失败：%v\n（若对方已自行退群，可忽略此提示）", reason, err))
		return
	}
	sendText(ctx, reason+"，已移出群聊。")
}

func (p *plugin) finish(s *session) {
	s.stopTimer()
	p.mu.Lock()
	delete(p.sessions, s.key)
	p.mu.Unlock()
}

// ---- 小工具 ----

// rowsGrid 是网格行数（3 行）。
const rowsGrid = rows

// formatSelectedCells 按格子顺序（A1..E3）输出当前已选集合，用于提交确认/错误回显。
func formatSelectedCells(selected map[string]bool) string {
	out := make([]string, 0, len(selected))
	for _, c := range allCells() {
		if selected[c] {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return "（无）"
	}
	return strings.Join(out, "、")
}

func reply(ctx *zero.Ctx, format string, args ...interface{}) {
	ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(fmt.Sprintf(format, args...)))
}

// sendText 在群里发一段文字（主动消息：入群事件不能被动回复）。
// 发送前统一走 guard.ProactiveAllowed 前置检查，没开启主动消息时只记日志、
// 不向平台发起必然失败的主动请求。
func sendText(ctx *zero.Ctx, text string) {
	gid := ctx.Event.GroupID
	if !guard.ProactiveAllowed(ctx) {
		logrus.Warnf("[joinverify] 本群不允许主动消息，跳过文字消息（gid=%d）", gid)
		return
	}
	if id := ctx.SendGroupMessage(gid, []message.Segment{message.Text(text)}); id == 0 {
		logrus.Warnf("[joinverify] 文字消息发送失败（gid=%d，可能是本群不允许主动消息）", gid)
	}
}

// 主动消息能力检查统一走 guard.ProactiveAllowed（缓存优先，再问 bot_state）；
// 题面与文字提示在发送前分别检查，查询失败按未授权处理（fail-closed）。
