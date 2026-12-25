// Package feedback 问题反馈插件。
//
// 群友在群里提交问题（反馈 内容，可附图），插件保存工单并回执编号；管理员
// （bots.yaml 的 super_openids）通过私聊/群里的管理指令与按钮处理工单。
// 通知群友按“能发就发，发不出去就排队，等群里下一次有人说话时补发”设计，
// 不依赖已过期的 msg_id 被动回复窗口。
package feedback

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/textutil"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
	"github.com/sirupsen/logrus"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

var (
	engine = control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "问题反馈",
		Help: "- 反馈 [内容]（可附图，内容 5~500 字，最多 3 张图）\n" +
			"- 反馈补充 编号 内容（给自己的工单追加说明）\n" +
			"- 我的反馈（查看自己最近 5 条状态）\n" +
			"管理员（super_openids）：\n" +
			"- 反馈列表 [页码] / 反馈详情 编号\n" +
			"- 反馈处理 编号\n" +
			"- 反馈修复 编号 [说明]\n" +
			"- 反馈关闭 编号 原因\n" +
			"- 反馈追问 编号 问题\n" +
			"- 设置反馈收集群 [查看|关闭]（在目标群内发送不带参数即设为当前群）\n",
		PrivateDataFolder: "feedback",
	}).ApplySingle(ctxext.DefaultSingle)

	// 管理员命令、按钮回调和补发监听走裸引擎：
	// control 托管的插件在私聊默认静默，管理员私聊处理工单会没有反应。
	adminEngine = zero.New()
)

var (
	feedbackCmdRE = regexp.MustCompile(`^反馈(?:\s+([\s\S]*))?$`)
	supplementRE  = regexp.MustCompile(`^反馈补充\s+(\d+)\s+([\s\S]+)$`)
	adminDetailRE = regexp.MustCompile(`^反馈详情\s+(\d+)$`)
	adminDoingRE  = regexp.MustCompile(`^反馈处理\s+(\d+)$`)
	adminFixedRE  = regexp.MustCompile(`^反馈修复\s+(\d+)(?:\s+([\s\S]+))?$`)
	adminCloseRE  = regexp.MustCompile(`^反馈关闭\s+(\d+)\s+([\s\S]+)$`)
	adminAskRE    = regexp.MustCompile(`^反馈追问\s+(\d+)\s+([\s\S]+)$`)
	adminListRE   = regexp.MustCompile(`^反馈列表(?:\s+(\d+))?$`)
	// 设置反馈工单收集群：不填参数=把当前群设为收集群；关闭=恢复私聊通知；查看=显示当前配置。
	collectorCmdRE = regexp.MustCompile(`^设置反馈收集群(?:\s+(关闭|查看))?$`)
)

func init() {
	// ---------- 群友命令（受 control 分群启停管理） ----------
	engine.On("message", zero.OnlyGroup, func(ctx *zero.Ctx) bool {
		return feedbackCmdRE.MatchString(textutil.Plain(ctx))
	}).SetBlock(true).Handle(handleFeedback)

	engine.On("message", zero.OnlyGroup, func(ctx *zero.Ctx) bool {
		return strings.TrimSpace(textutil.Plain(ctx)) == "我的反馈"
	}).SetBlock(true).Handle(handleMyFeedback)

	engine.On("message", zero.OnlyGroup, func(ctx *zero.Ctx) bool {
		return supplementRE.MatchString(strings.TrimSpace(textutil.Plain(ctx)))
	}).SetBlock(true).Handle(handleSupplement)

	// ---------- 管理员命令（裸引擎、仅 super_openids） ----------
	adminEngine.On("message", zero.SuperUserPermission, adminCommandRule).
		SetBlock(true).FirstPriority().Handle(handleAdminCommand)

	// ---------- 按钮回调 ----------
	// 先向基座同步登记 ACK 决策：fb: 管理按钮的非超管点击在 emit 前直接
	// 决定回 InteractionNoPerm，避免基座自动 code=0 抢先导致客户端假成功。
	nb.RegisterInteractionAckHook(feedbackAckHook)
	adminEngine.OnNotice().SetBlock(false).Handle(handleInteraction)

	// ---------- 群消息监听：有待发通知的群，等 3 秒后补发 ----------
	adminEngine.On("message", zero.OnlyGroup).SetBlock(false).FirstPriority().Handle(handleGroupMessage)
}

func adminCommandRule(ctx *zero.Ctx) bool {
	p := strings.TrimSpace(textutil.Plain(ctx))
	if collectorCmdRE.MatchString(p) {
		return true
	}
	if !strings.HasPrefix(p, "反馈") {
		return false
	}
	for _, pat := range []*regexp.Regexp{
		adminListRE, adminDetailRE, adminDoingRE, adminFixedRE, adminCloseRE, adminAskRE,
	} {
		if pat.MatchString(p) {
			return true
		}
	}
	return false
}

func openIDOf(ctx *zero.Ctx, iid int64) string {
	if ctx == nil || ctx.Event == nil {
		return ""
	}
	if bot, ok := nb.BotOf(ctx.Event.SelfID); ok {
		if oid, ok := bot.IDs().OID(iid); ok {
			return oid
		}
	}
	return ""
}

func replyText(ctx *zero.Ctx, text string) {
	ctx.SendChain(message.Reply(ctx.Event.MessageID), message.Text(text))
}

// ---------- 群友命令 ----------

func handleFeedback(ctx *zero.Ctx) {
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		return
	}
	plain := textutil.Plain(ctx)
	m := feedbackCmdRE.FindStringSubmatch(plain)
	if m == nil {
		return
	}
	content := ""
	if len(m) > 1 {
		content = strings.TrimSpace(m[1])
	}
	appID := bot.AppID()
	groupOID := openIDOf(ctx, ctx.Event.GroupID)
	userOID := openIDOf(ctx, ctx.Event.UserID)
	if groupOID == "" || userOID == "" {
		replyText(ctx, "拿不到群或用户 openid，暂时无法提交反馈。")
		return
	}
	if content == "" {
		if err := ensureStore(); err != nil {
			replyText(ctx, "反馈系统暂时不可用："+err.Error())
			return
		}
		ctx.SendChain(
			nb.MarkdownSegment("## 问题反馈\n\n发送 `反馈 内容` 提交问题（内容 5~500 字，最多 3 张图片）。\n"+
				"点击「写反馈」会把 `反馈` 填进输入框，继续输入内容即可。\n"+
				"发送 `我的反馈` 查看最近 5 条状态。"),
			nb.KeyboardSegment(userKeyboard(userOID)),
		)
		return
	}
	if n := len([]rune(content)); n < 5 || n > 500 {
		replyText(ctx, fmt.Sprintf("反馈内容需要 5~500 字（当前 %d 字）。", n))
		return
	}
	imgURLs := collectImageURLs(ctx)
	if len(imgURLs) > 3 {
		replyText(ctx, "反馈最多附带 3 张图片。")
		return
	}
	if ok, reason := allowSubmit(appID, userOID); !ok {
		replyText(ctx, reason)
		return
	}
	if err := ensureStore(); err != nil {
		replyText(ctx, "反馈系统暂时不可用："+err.Error())
		return
	}
	images := downloadImages(imgURLs, appID)
	nickname := ctx.CardOrNickName(ctx.Event.UserID)
	if strings.TrimSpace(nickname) == "" {
		nickname = "群友"
	}
	fb := &feedbackRow{
		AppID:       appID,
		GroupOpenID: groupOID,
		UserOpenID:  userOID,
		Nickname:    nickname,
		Content:     content,
		Images:      imagePathsJSON(images),
		Status:      statusNew,
	}
	id, err := insertFeedback(fb)
	if err != nil {
		replyText(ctx, "提交失败："+err.Error())
		return
	}
	fb.ID = id
	replyText(ctx, fmt.Sprintf("反馈已提交，编号 #%d\n管理员处理后会通知你；发送「反馈补充 %d 内容」可补充说明。", id, id))
	notifyAdminsNewFeedback(bot, fb)
}

func handleMyFeedback(ctx *zero.Ctx) {
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		return
	}
	appID := bot.AppID()
	userOID := openIDOf(ctx, ctx.Event.UserID)
	if userOID == "" {
		replyText(ctx, "拿不到用户 openid。")
		return
	}
	rows, err := listMyFeedback(appID, userOID, 5)
	if err != nil {
		replyText(ctx, "查询失败："+err.Error())
		return
	}
	ctx.SendChain(
		nb.MarkdownSegment(myFeedbackText(rows)),
		nb.KeyboardSegment(mineKeyboard(userOID)),
	)
}

func handleSupplement(ctx *zero.Ctx) {
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		return
	}
	m := supplementRE.FindStringSubmatch(strings.TrimSpace(textutil.Plain(ctx)))
	if m == nil {
		replyText(ctx, "用法：反馈补充 编号 内容")
		return
	}
	id, _ := strconv.ParseInt(m[1], 10, 64)
	content := strings.TrimSpace(m[2])
	if n := len([]rune(content)); n == 0 || n > 500 {
		replyText(ctx, "补充内容不能为空，且最多 500 字。")
		return
	}
	appID := bot.AppID()
	userOID := openIDOf(ctx, ctx.Event.UserID)
	if userOID == "" {
		replyText(ctx, "拿不到用户 openid。")
		return
	}
	addition := "\n\n[补充 " + time.Now().Format("2006-01-02 15:04") + "] " + content
	ok2, err := supplementFeedback(id, appID, userOID, addition)
	if err != nil {
		replyText(ctx, "补充失败："+err.Error())
		return
	}
	if !ok2 {
		replyText(ctx, fmt.Sprintf("找不到可补充的反馈 #%d（只能补充自己的、且未完结的反馈）。", id))
		return
	}
	replyText(ctx, fmt.Sprintf("已补充到反馈 #%d。", id))
	// 补充信息也要像新工单一样收集：配置了反馈收集群时发到收集群（带处理按钮），
	// 否则/发送失败时回退私聊超管。通知异步执行，不阻塞用户回执。
	if fb, err := getFeedback(id, appID); err == nil {
		notifyAdminsSupplement(bot, fb, content)
	} else {
		logrus.Warnf("[feedback] 读取补充后的反馈 #%d 失败，无法通知管理员: %v", id, err)
	}
}

var (
	imageMu   sync.Mutex
	imageExts = map[string]string{
		"image/png":  ".png",
		"image/jpeg": ".jpg",
		"image/gif":  ".gif",
		"image/webp": ".webp",
	}
)

func collectImageURLs(ctx *zero.Ctx) []string {
	seen := make(map[string]bool, 4)
	var out []string
	for _, seg := range ctx.Event.Message {
		if seg.Type != "image" {
			continue
		}
		u := strings.TrimSpace(seg.Data["file"])
		if u == "" {
			u = strings.TrimSpace(seg.Data["url"])
		}
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			continue
		}
		if !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out
}

// downloadImages 把图片当场下载到 data/feedback/images/，避免 rkey 过期后打不开。
func downloadImages(urls []string, appID string) []string {
	if len(urls) == 0 {
		return nil
	}
	dir := filepath.Join(engine.DataFolder(), "images")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logrus.Warnf("[feedback] 创建图片目录失败: %v", err)
		return nil
	}
	client := &http.Client{Timeout: 15 * time.Second}
	var out []string
	for i, u := range urls {
		req, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			logrus.Warnf("[feedback] 图片 URL 无效: %v", err)
			continue
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 nanobot-feedback")
		resp, err := client.Do(req)
		if err != nil {
			logrus.Warnf("[feedback] 下载图片失败: %v", err)
			continue
		}
		data, rerr := io.ReadAll(io.LimitReader(resp.Body, 10<<20+1))
		_ = resp.Body.Close()
		if rerr != nil || resp.StatusCode != http.StatusOK {
			logrus.Warnf("[feedback] 下载图片失败: status=%d err=%v", resp.StatusCode, rerr)
			continue
		}
		if len(data) == 0 || len(data) > 10<<20 {
			logrus.Warnf("[feedback] 图片大小不合法: %d", len(data))
			continue
		}
		ct := http.DetectContentType(data)
		ext, ok := imageExts[ct]
		if !ok {
			logrus.Warnf("[feedback] 不支持的图片类型: %s", ct)
			continue
		}
		name := fmt.Sprintf("fb_%d_%d_%d%s", time.Now().UnixNano(), stableAppHash(appID), i, ext)
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			logrus.Warnf("[feedback] 保存图片失败: %v", err)
			continue
		}
		out = append(out, p)
	}
	return out
}

func stableAppHash(s string) uint32 {
	var h uint32 = 2166136261
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= 16777619
	}
	return h
}

// ---------- 限流：每人 60 秒 1 条、每天 10 条 ----------

type submitRate struct {
	last  time.Time
	day   string
	count int
}

var (
	rateMu      sync.Mutex
	submitRates = make(map[string]*submitRate)
)

func allowSubmit(appID, userOID string) (bool, string) {
	now := time.Now()
	key := appID + "\x00" + userOID
	day := now.Format("2006-01-02")
	rateMu.Lock()
	defer rateMu.Unlock()
	r := submitRates[key]
	if r == nil {
		r = &submitRate{}
		submitRates[key] = r
	}
	if r.day != day {
		r.day = day
		r.count = 0
		r.last = time.Time{}
	}
	if !r.last.IsZero() && now.Sub(r.last) < 60*time.Second {
		return false, "提交太频繁，请 60 秒后再试。"
	}
	if r.count >= 10 {
		return false, "今天反馈次数已达上限（10 条）。"
	}
	r.last = now
	r.count++
	return true, ""
}

// ---------- 管理员命令 ----------

func handleAdminCommand(ctx *zero.Ctx) {
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		return
	}
	appID := bot.AppID()
	adminOID := openIDOf(ctx, ctx.Event.UserID)
	plain := strings.TrimSpace(textutil.Plain(ctx))

	if m := collectorCmdRE.FindStringSubmatch(plain); m != nil {
		action := ""
		if len(m) > 1 {
			action = m[1]
		}
		handleSetCollectGroup(ctx, bot, appID, action)
		return
	}
	if m := adminListRE.FindStringSubmatch(plain); m != nil {
		page := 1
		if len(m) > 1 && m[1] != "" {
			page, _ = strconv.Atoi(m[1])
		}
		text, kb, ok := adminListPage(bot, appID, page)
		if !ok {
			replyText(ctx, text)
			return
		}
		sendAdminList(ctx, text, kb)
		return
	}
	if m := adminDetailRE.FindStringSubmatch(plain); m != nil {
		id, _ := strconv.ParseInt(m[1], 10, 64)
		sendAdminDetail(ctx, bot, appID, id)
		return
	}
	if m := adminDoingRE.FindStringSubmatch(plain); m != nil {
		id, _ := strconv.ParseInt(m[1], 10, 64)
		text, err := adminAction(bot, appID, adminOID, "doing", id, "")
		if err != nil {
			text = "执行失败：" + err.Error()
		}
		replyText(ctx, text)
		return
	}
	if m := adminFixedRE.FindStringSubmatch(plain); m != nil {
		id, _ := strconv.ParseInt(m[1], 10, 64)
		note := ""
		if len(m) > 2 {
			note = strings.TrimSpace(m[2])
		}
		text, err := adminAction(bot, appID, adminOID, "fixed", id, note)
		if err != nil {
			text = "执行失败：" + err.Error()
		}
		replyText(ctx, text)
		return
	}
	if m := adminCloseRE.FindStringSubmatch(plain); m != nil {
		id, _ := strconv.ParseInt(m[1], 10, 64)
		text, err := adminAction(bot, appID, adminOID, "closed", id, strings.TrimSpace(m[2]))
		if err != nil {
			text = "执行失败：" + err.Error()
		}
		replyText(ctx, text)
		return
	}
	if m := adminAskRE.FindStringSubmatch(plain); m != nil {
		id, _ := strconv.ParseInt(m[1], 10, 64)
		text, err := adminAction(bot, appID, adminOID, "need_info", id, strings.TrimSpace(m[2]))
		if err != nil {
			text = "执行失败：" + err.Error()
		}
		replyText(ctx, text)
		return
	}
}

// handleSetCollectGroup 处理「设置反馈收集群」指令。
//
// 在群内不带参数发送：把当前群设为所有新反馈工单的收集群；
// 「关闭」：清除收集群，恢复私聊通知 super_openids；
// 「查看」（或私聊不带参数）：查看当前配置。
func handleSetCollectGroup(ctx *zero.Ctx, bot *nb.Bot, appID, action string) {
	switch action {
	case "关闭":
		if err := setCollectGroupOpenID(appID, ""); err != nil {
			replyText(ctx, "关闭反馈收集群失败："+err.Error())
			return
		}
		replyText(ctx, "反馈工单收集群已关闭。\n新反馈将恢复私聊通知每位 super_openids。")
		return
	case "", "查看":
		// 群内不带参数=设置当前群；私聊不带参数只能查看，避免把私聊误当群。
		if action == "" && ctx.Event.GroupID != 0 {
			groupOID := openIDOf(ctx, ctx.Event.GroupID)
			if groupOID == "" {
				replyText(ctx, "拿不到当前群 openid，设置失败。")
				return
			}
			if err := setCollectGroupOpenID(appID, groupOID); err != nil {
				replyText(ctx, "设置反馈收集群失败："+err.Error())
				return
			}
			replyText(ctx, fmt.Sprintf("反馈工单收集群已设置为当前群。\n之后各群提交的新反馈会以工单卡片汇总发送到本群（不再私聊通知超管）。\n注意：收集群内所有成员都能看到新工单卡片内容（openid 已脱敏，完整详情与附图请超管私聊机器人查看）。\n当前收集群：`%s`", groupOID))
			return
		}
		cur, err := collectGroupOpenID(appID)
		if err != nil {
			replyText(ctx, "查询反馈收集群失败："+err.Error())
			return
		}
		if cur == "" {
			replyText(ctx, "当前未设置反馈工单收集群，新反馈会私聊通知每位 super_openids。\n在目标群内发送「设置反馈收集群」即可设为收集群。")
			return
		}
		replyText(ctx, fmt.Sprintf("当前反馈工单收集群：`%s`\n新反馈会汇总发送到该群。\n更换：在目标群发送「设置反馈收集群」；关闭：发送「设置反馈收集群 关闭」。", cur))
		return
	}
}

func sendAdminList(ctx *zero.Ctx, text string, kb nb.Keyboard) {
	if ctx.Event.GroupID != 0 {
		hasBtns := kb.Content != nil && len(kb.Content.Rows) > 0
		if hasBtns {
			ctx.SendChain(nb.MarkdownSegment(text), nb.KeyboardSegment(kb))
		} else {
			ctx.SendChain(nb.MarkdownSegment(text))
		}
		return
	}
	// 私聊不保证能显示键盘，改用文字提示翻页命令。
	ctx.SendChain(message.Text(text + "\n\n（翻页请发送：反馈列表 <页码>）"))
}

func sendAdminDetail(ctx *zero.Ctx, bot *nb.Bot, appID string, id int64) {
	fb, err := getFeedback(id, appID)
	if err != nil {
		replyText(ctx, fmt.Sprintf("反馈 #%d 不存在。", id))
		return
	}
	if ctx.Event.GroupID != 0 {
		// 群内任何成员都能看到这条消息：工单卡片 openid 脱敏，且不直接广播附图。
		// 超管可私聊机器人发送「反馈详情 编号」查看完整信息与图片。
		ctx.SendChain(nb.MarkdownSegment(feedbackCardMarkdownForGroup(fb)), nb.KeyboardSegment(adminTicketKeyboard(bot, id)))
		return
	}
	// 私聊只面向超管：保留完整工单卡片（原始 openid）与附图。
	ctx.SendChain(nb.MarkdownSegment(feedbackCardMarkdown(fb)))
	for _, p := range imagePaths(fb.Images) {
		data, err := os.ReadFile(p)
		if err != nil || len(data) == 0 {
			continue
		}
		ctx.Send(message.ImageBytes(data))
	}
}

func adminListPage(bot *nb.Bot, appID string, page int) (string, nb.Keyboard, bool) {
	all, err := listOpenFeedback(appID)
	if err != nil {
		return "查询失败：" + err.Error(), nb.Keyboard{}, false
	}
	if len(all) == 0 {
		return "没有未完结的反馈。", nb.Keyboard{}, true
	}
	const pageSize = 5
	totalPages := (len(all) + pageSize - 1) / pageSize
	if page < 1 {
		page = 1
	}
	if page > totalPages {
		page = totalPages
	}
	start := (page - 1) * pageSize
	end := start + pageSize
	if end > len(all) {
		end = len(all)
	}
	rows := all[start:end]
	text := adminListText(rows, page, totalPages, len(all))
	kb := adminListKeyboard(bot, page, totalPages)
	return text, kb, true
}

// adminAction 执行管理动作：先更新数据库，再创建通知并发送。
// 返回给管理员的提示文本。
func adminAction(bot *nb.Bot, appID, adminOID, action string, id int64, note string) (string, error) {
	fb, err := getFeedback(id, appID)
	if err != nil {
		return fmt.Sprintf("反馈 #%d 不存在。", id), nil
	}
	var newStatus string
	switch action {
	case "doing":
		newStatus = statusDoing
	case "fixed":
		newStatus = statusFixed
	case "closed":
		newStatus = statusClosed
	case "need_info":
		newStatus = statusNeedInfo
	default:
		return "", fmt.Errorf("未知操作 %q", action)
	}
	changed, err := updateStatus(id, appID, newStatus, adminOID)
	if err != nil {
		return "", err
	}
	if !changed {
		return fmt.Sprintf("反馈 #%d 已处理过。", id), nil
	}
	fb.Status = newStatus
	fb.HandlerOpenID = adminOID
	fb.UpdatedAt = time.Now().Unix()
	switch action {
	case "doing":
		return fmt.Sprintf("反馈 #%d 已标记为处理中。", id), nil
	case "fixed":
		_ = queueUserNotice(bot, fb, statusFixed, note, "问题已修复，请再试一次。")
		return fmt.Sprintf("反馈 #%d 已标记为已修复，正在通知反馈人。", id), nil
	case "closed":
		_ = queueUserNotice(bot, fb, statusClosed, note, "")
		return fmt.Sprintf("反馈 #%d 已关闭，正在通知反馈人。", id), nil
	case "need_info":
		_ = queueUserNotice(bot, fb, statusNeedInfo, note, "")
		return fmt.Sprintf("反馈 #%d 已标记为待补充，正在追问反馈人。", id), nil
	}
	return fmt.Sprintf("反馈 #%d 已更新。", id), nil
}

// ---------- 按钮回调 ----------

// feedbackAckHook 是基座互动事件的同步 ACK 决策钩子。
//
// 只处理 fb: 管理按钮（mine 除外）：点击者不是机器人超管时，在事件 emit
// 之前就返回 InteractionNoPerm，基座据此直接回应 code=4，不再安排 120ms
// 后的自动 code=0，彻底消除「普通成员看到操作成功但实际被拒绝」的竞态。
// 超管点击返回 handled=false，继续走基座正常自动 ACK + 异步执行工单动作。
func feedbackAckHook(info nb.InteractionAckInfo) (int, bool) {
	if !strings.HasPrefix(info.Data, "fb:") {
		return 0, false
	}
	parts := strings.SplitN(strings.TrimPrefix(info.Data, "fb:"), ":", 2)
	if len(parts) != 2 {
		return 0, false
	}
	if parts[0] == "mine" {
		return 0, false // 群友自己的反馈列表，任何人本人可查
	}
	bot, ok := nb.BotOf(info.SelfID)
	if !ok {
		return 0, false
	}
	for _, su := range bot.SuperUserIDs() {
		if su == info.UserID {
			return 0, false
		}
	}
	return nb.InteractionNoPerm, true
}

func handleInteraction(ctx *zero.Ctx) {
	if ctx.Event.NoticeType != "interaction" {
		return
	}
	data := ctx.Event.RawEvent.Get("data").Str
	if !strings.HasPrefix(data, "fb:") {
		return // 其他插件的按钮
	}
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		return
	}
	outerID := ctx.Event.RawEvent.Get("outer_event_id").Str
	ackID := ctx.Event.RawEvent.Get("event_id").Str
	rest := strings.TrimPrefix(data, "fb:")
	parts := strings.SplitN(rest, ":", 2)
	if len(parts) != 2 {
		return
	}
	action, arg := parts[0], parts[1]

	// 群友卡片上的「我的反馈」：任何群友都能点，只展示点击者自己的最近反馈。
	if action == "mine" {
		userOID := openIDOf(ctx, ctx.Event.UserID)
		if userOID == "" {
			return
		}
		rows, err := listMyFeedback(bot.AppID(), userOID, 5)
		text := myFeedbackText(rows)
		if err != nil {
			text = "查询失败：" + err.Error()
		}
		replyEventMarkdown(ctx, outerID, text, nil)
		return
	}

	// 其余按钮都是管理员动作：非超管点击直接回「没有权限」，不发通知也不改库。
	if !zero.SuperUserPermission(ctx) {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = bot.RespondInteraction(c, ackID, nb.InteractionNoPerm)
		cancel()
		return
	}

	appID := bot.AppID()
	adminOID := openIDOf(ctx, ctx.Event.UserID)
	switch action {
	case "doing", "fixed":
		id, err := strconv.ParseInt(arg, 10, 64)
		if err != nil || id <= 0 {
			replyEventText(ctx, outerID, "无效的反馈编号。")
			return
		}
		text, err := adminAction(bot, appID, adminOID, action, id, "")
		if err != nil {
			text = "执行失败：" + err.Error()
		}
		replyEventText(ctx, outerID, text)
	case "list":
		page, _ := strconv.Atoi(arg)
		if page <= 0 {
			page = 1
		}
		text, kb, ok := adminListPage(bot, appID, page)
		if !ok {
			replyEventMarkdown(ctx, outerID, text, nil)
			return
		}
		replyEventMarkdown(ctx, outerID, text, &kb)
	case "detail":
		id, _ := strconv.ParseInt(arg, 10, 64)
		fb, err := getFeedback(id, appID)
		if err != nil {
			replyEventText(ctx, outerID, fmt.Sprintf("反馈 #%d 不存在。", id))
			return
		}
		kb := adminTicketKeyboard(bot, id)
		card := feedbackCardMarkdown(fb)
		if ctx.Event.GroupID != 0 {
			card = feedbackCardMarkdownForGroup(fb)
		}
		replyEventMarkdown(ctx, outerID, card, &kb)
	default:
		replyEventText(ctx, outerID, "未知的反馈操作。")
	}
}

func replyEventText(ctx *zero.Ctx, outerID, text string) {
	if ctx.Event.GroupID == 0 || outerID == "" {
		ctx.SendChain(message.Text(text))
		return
	}
	ctx.SendGroupMessage(ctx.Event.GroupID, []message.Segment{
		nb.EventReplySegment(outerID), message.Text(text),
	})
}

func replyEventMarkdown(ctx *zero.Ctx, outerID, text string, kb *nb.Keyboard) {
	segs := make([]message.Segment, 0, 3)
	if ctx.Event.GroupID != 0 && outerID != "" {
		segs = append(segs, nb.EventReplySegment(outerID))
	}
	segs = append(segs, nb.MarkdownSegment(text))
	if kb != nil && kb.Content != nil && len(kb.Content.Rows) > 0 {
		segs = append(segs, nb.KeyboardSegment(*kb))
	}
	if ctx.Event.GroupID != 0 {
		ctx.SendGroupMessage(ctx.Event.GroupID, segs)
		return
	}
	ctx.SendChain(segs...)
}

// ---------- 补发监听 ----------

func handleGroupMessage(ctx *zero.Ctx) {
	if err := ensurePendingLoaded(); err != nil {
		return
	}
	bot, ok := nb.BotOf(ctx.Event.SelfID)
	if !ok {
		return
	}
	groupOID := openIDOf(ctx, ctx.Event.GroupID)
	if groupOID == "" {
		return
	}
	if pendingGroupExists(bot.AppID(), groupOID) {
		scheduleFlush(bot, bot.AppID(), groupOID)
	}
}
