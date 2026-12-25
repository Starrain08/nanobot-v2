package feedback

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	nb "github.com/FloatTech/NanoBot/v2/internal"
)

func statusLabel(status string) string {
	switch status {
	case statusNew:
		return "待处理"
	case statusDoing:
		return "处理中"
	case statusNeedInfo:
		return "待补充"
	case statusFixed:
		return "已修复"
	case statusClosed:
		return "已关闭"
	default:
		return status
	}
}

func imagePaths(images string) []string {
	var paths []string
	if strings.TrimSpace(images) == "" {
		return nil
	}
	_ = json.Unmarshal([]byte(images), &paths)
	return paths
}

func imagePathsJSON(paths []string) string {
	if len(paths) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(paths)
	return string(b)
}

// truncateRunes 按字符截断，避免把中文/emoji 截成半个字节。
func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

func formatTime(ts int64) string {
	if ts <= 0 {
		return "—"
	}
	return time.Unix(ts, 0).Format("2006-01-02 15:04:05")
}

func feedbackCardMarkdown(f *feedbackRow) string {
	return feedbackCardMarkdownWith(f, false)
}

// feedbackCardMarkdownForGroup 用于群聊（包括反馈收集群）：群内任何成员都
// 能看到消息内容，因此 openid 一律脱敏；完整原始 openid 只在私聊详情里展示。
// 附图不会跟随群内详情广播，超管可私聊机器人发送「反馈详情 编号」查看。
func feedbackCardMarkdownForGroup(f *feedbackRow) string {
	return feedbackCardMarkdownWith(f, true)
}

// maskOpenID 把 openid 脱敏为只保留首尾少量字符的展示形式。
func maskOpenID(oid string) string {
	oid = strings.TrimSpace(oid)
	r := []rune(oid)
	switch {
	case len(r) == 0:
		return "—"
	case len(r) <= 4:
		return "****"
	case len(r) <= 8:
		return string(r[:1]) + "****" + string(r[len(r)-1:])
	default:
		return string(r[:4]) + "…" + string(r[len(r)-4:])
	}
}

func feedbackCardMarkdownWith(f *feedbackRow, maskIDs bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## 反馈 #%d · %s\n\n", f.ID, statusLabel(f.Status))
	fmt.Fprintf(&b, "**提交人**：%s\n\n", sanitizeForMarkdown(orDefault(f.Nickname, "群友")))
	userID, groupID, handlerID := f.UserOpenID, f.GroupOpenID, f.HandlerOpenID
	if maskIDs {
		userID = maskOpenID(userID)
		groupID = maskOpenID(groupID)
		handlerID = maskOpenID(handlerID)
	}
	fmt.Fprintf(&b, "**用户**：`%s`\n\n", sanitizeForMarkdown(userID))
	fmt.Fprintf(&b, "**群**：`%s`\n\n", sanitizeForMarkdown(groupID))
	fmt.Fprintf(&b, "**时间**：%s\n\n", formatTime(f.CreatedAt))
	fmt.Fprintf(&b, "**内容**：\n%s\n", sanitizeForMarkdown(f.Content))
	if imgs := imagePaths(f.Images); len(imgs) > 0 {
		fmt.Fprintf(&b, "\n**附图**：%d 张（已保存到本地）\n", len(imgs))
	}
	if f.HandlerOpenID != "" {
		fmt.Fprintf(&b, "\n**处理人**：`%s`\n", sanitizeForMarkdown(handlerID))
	}
	if maskIDs {
		fmt.Fprintf(&b, "\n> 群内只显示脱敏信息；完整详情与附图请超管私聊机器人发送「反馈详情 %d」查看。\n", f.ID)
	}
	return strings.TrimRight(b.String(), "\n")
}

// adminNewFeedbackText 是新反馈私聊通知给超管的文本。
func adminNewFeedbackText(f *feedbackRow) string {
	var b strings.Builder
	fmt.Fprintf(&b, "收到新反馈 #%d\n", f.ID)
	fmt.Fprintf(&b, "提交人：%s\n", orDefault(f.Nickname, "群友"))
	fmt.Fprintf(&b, "群：%s\n", f.GroupOpenID)
	fmt.Fprintf(&b, "内容：%s\n", truncateRunes(f.Content, 300))
	if imgs := imagePaths(f.Images); len(imgs) > 0 {
		fmt.Fprintf(&b, "附图：%d 张\n", len(imgs))
	}
	fmt.Fprintf(&b, "\n处理命令：\n反馈处理 %d\n反馈修复 %d 说明\n反馈关闭 %d 原因\n反馈追问 %d 问题\n反馈详情 %d",
		f.ID, f.ID, f.ID, f.ID, f.ID)
	return b.String()
}

// feedbackSupplementCardMarkdown 是反馈补充信息在收集群/群内的卡片。
// 群内可见，openid 脱敏，补充正文清洗后展示；不携带原始 openid。
func feedbackSupplementCardMarkdown(f *feedbackRow, supplement string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## 反馈 #%d 收到补充信息\n\n", f.ID)
	fmt.Fprintf(&b, "**提交人**：%s\n\n", sanitizeForMarkdown(orDefault(f.Nickname, "群友")))
	fmt.Fprintf(&b, "**用户**：`%s`\n\n", sanitizeForMarkdown(maskOpenID(f.UserOpenID)))
	fmt.Fprintf(&b, "**群**：`%s`\n\n", sanitizeForMarkdown(maskOpenID(f.GroupOpenID)))
	fmt.Fprintf(&b, "**当前状态**：%s\n\n", statusLabel(f.Status))
	fmt.Fprintf(&b, "**补充内容**：\n%s\n", sanitizeForMarkdown(strings.TrimSpace(supplement)))
	fmt.Fprintf(&b, "\n**时间**：%s\n", formatTime(f.UpdatedAt))
	fmt.Fprintf(&b, "\n> 可在下方按钮继续处理工单；完整内容与附图请超管私聊机器人发送「反馈详情 %d」查看。\n", f.ID)
	return strings.TrimRight(b.String(), "\n")
}

// adminSupplementText 是无收集群/收集群发送失败时私聊通知超管的补充信息文本。
func adminSupplementText(f *feedbackRow, supplement string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "收到反馈 #%d 的补充信息\n", f.ID)
	fmt.Fprintf(&b, "提交人：%s\n", orDefault(f.Nickname, "群友"))
	fmt.Fprintf(&b, "群：%s\n", f.GroupOpenID)
	fmt.Fprintf(&b, "状态：%s\n", statusLabel(f.Status))
	fmt.Fprintf(&b, "补充内容：%s\n", truncateRunes(strings.TrimSpace(supplement), 500))
	fmt.Fprintf(&b, "\n处理命令：\n反馈处理 %d\n反馈修复 %d 说明\n反馈关闭 %d 原因\n反馈追问 %d 问题\n反馈详情 %d",
		f.ID, f.ID, f.ID, f.ID, f.ID)
	return b.String()
}

func orDefault(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

// userNoticeText 构造发给群友的通知正文（不含开头的 <qqbot-at-user/>）。
func userNoticeText(f *feedbackRow, status, note string, defaultNote string) string {
	note = strings.TrimSpace(note)
	if note == "" {
		note = defaultNote
	}
	problem := truncateRunes(strings.TrimSpace(sanitizeForMarkdown(f.Content)), 200)
	if problem == "" {
		problem = "（无）"
	}
	var b strings.Builder
	switch status {
	case statusFixed:
		fmt.Fprintf(&b, "**反馈 #%d 已修复**\n\n问题：%s", f.ID, problem)
		if note != "" {
			fmt.Fprintf(&b, "\n\n说明：%s", sanitizeForMarkdown(note))
		}
	case statusClosed:
		fmt.Fprintf(&b, "**反馈 #%d 已关闭**\n\n问题：%s", f.ID, problem)
		if note != "" {
			fmt.Fprintf(&b, "\n\n说明：%s", sanitizeForMarkdown(note))
		}
	case statusNeedInfo:
		fmt.Fprintf(&b, "**反馈 #%d 需要补充信息**\n\n问题：%s", f.ID, problem)
		if note != "" {
			fmt.Fprintf(&b, "\n\n管理员追问：%s", sanitizeForMarkdown(note))
		}
		fmt.Fprintf(&b, "\n\n请发送：`反馈补充 %d 内容` 来补充说明。", f.ID)
	default:
		fmt.Fprintf(&b, "**反馈 #%d 状态更新：%s**", f.ID, statusLabel(status))
	}
	return b.String()
}

// fallbackNoticeText 是内容审核拦截后去掉问题/说明的精简通知。
func fallbackNoticeText(id int64, status string) string {
	return fmt.Sprintf("**反馈 #%d %s**", id, statusLabel(status))
}

func userKeyboard(ownerOID string) nb.Keyboard {
	write := nb.Button{
		ID:         "fb_write",
		RenderData: &nb.RenderData{Label: "写反馈", VisitedLabel: "写反馈", Style: 1},
		Action: &nb.Action{
			Type: 2, Data: "反馈 ",
			Permission:    buttonPermission(ownerOID),
			UnsupportTips: "当前客户端不支持该按钮",
		},
	}
	mine := nb.CallbackButton("我的反馈", "fb:mine:0")
	mine.Action.Permission = buttonPermission(ownerOID)
	return nb.Keyboard{Content: &nb.KeyboardContent{Rows: []nb.Row{
		{Buttons: []nb.Button{write, mine}},
	}}}
}

func mineKeyboard(ownerOID string) nb.Keyboard {
	mine := nb.CallbackButton("我的反馈", "fb:mine:0")
	mine.Action.Permission = buttonPermission(ownerOID)
	return nb.Keyboard{Content: &nb.KeyboardContent{Rows: []nb.Row{{Buttons: []nb.Button{mine}}}}}
}

// buttonPermission 返回本人限定按钮权限（Type=0 + 触发者 openid）。
// 取不到 openid 时 fail-closed 为仅管理者(Type=1)，绝不回退成所有人可点。
func buttonPermission(ownerOID string) *nb.Permission {
	ownerOID = strings.TrimSpace(ownerOID)
	if ownerOID == "" {
		return &nb.Permission{Type: 1}
	}
	return &nb.Permission{Type: 0, SpecifyUserIDs: []string{ownerOID}}
}

// adminButtonPermission 返回管理员工单按钮的客户端权限。
//
// QQ 客户端只认识 Type=0 指定用户清单；机器人超管来自 bots.yaml 的
// super_openids，必须用 Type=0 逐一点名，客户端才会在点击时直接拦截普通成员
// （桌面/安卓实测显示「无权限操作」，不会产生 INTERACTION_CREATE）。
// 没有配置 super_openids 时返回 Type=2，仍由服务端 SuperUserPermission 兜底；
// 不能返回空的 Type=0 列表，否则连超管也无法点击。
func adminButtonPermission(bot *nb.Bot) *nb.Permission {
	if bot != nil {
		seen := make(map[string]struct{}, 4)
		ids := make([]string, 0, 4)
		for _, raw := range bot.SuperOpenIDs() {
			oid := strings.TrimSpace(raw)
			if oid == "" {
				continue
			}
			if _, dup := seen[oid]; dup {
				continue
			}
			seen[oid] = struct{}{}
			ids = append(ids, oid)
		}
		if len(ids) > 0 {
			return &nb.Permission{Type: 0, SpecifyUserIDs: ids}
		}
	}
	return &nb.Permission{Type: 2}
}

func commandButton(label, data string, perm *nb.Permission) nb.Button {
	return nb.Button{
		ID:         "fb_cmd_" + data,
		RenderData: &nb.RenderData{Label: label, VisitedLabel: label, Style: 1},
		Action: &nb.Action{
			Type: 2, Data: data,
			Permission:    perm,
			UnsupportTips: "当前客户端不支持该按钮",
		},
	}
}

// adminTicketKeyboard 返回管理员工单卡片的操作按钮。
// 客户端用 Type=0 指定 super_openids（非超管点击直接提示无权限、不发事件）；
// 服务端仍保留 SuperUserPermission 校验，作为旧客户端/伪造回调的兜底。
func adminTicketKeyboard(bot *nb.Bot, id int64) nb.Keyboard {
	perm := adminButtonPermission(bot)
	doing := nb.CallbackButton("处理中", fmt.Sprintf("fb:doing:%d", id))
	doing.Action.Permission = perm
	fixed := nb.CallbackButton("已修复", fmt.Sprintf("fb:fixed:%d", id))
	fixed.Action.Permission = perm
	noteFix := commandButton("修复并说明", fmt.Sprintf("反馈修复 %d ", id), perm)
	closeBtn := commandButton("不处理", fmt.Sprintf("反馈关闭 %d ", id), perm)
	ask := commandButton("追问", fmt.Sprintf("反馈追问 %d ", id), perm)
	return nb.Keyboard{Content: &nb.KeyboardContent{Rows: []nb.Row{
		{Buttons: []nb.Button{doing, fixed}},
		{Buttons: []nb.Button{noteFix, closeBtn}},
		{Buttons: []nb.Button{ask}},
	}}}
}

func adminListKeyboard(bot *nb.Bot, page, totalPages int) nb.Keyboard {
	perm := adminButtonPermission(bot)
	row := nb.Row{}
	if page > 1 {
		prev := nb.CallbackButton("上一页", fmt.Sprintf("fb:list:%d", page-1))
		prev.Action.Permission = perm
		row.Buttons = append(row.Buttons, prev)
	}
	if page < totalPages {
		next := nb.CallbackButton("下一页", fmt.Sprintf("fb:list:%d", page+1))
		next.Action.Permission = perm
		row.Buttons = append(row.Buttons, next)
	}
	kb := nb.Keyboard{Content: &nb.KeyboardContent{}}
	if len(row.Buttons) > 0 {
		kb.Content.Rows = append(kb.Content.Rows, row)
	}
	return kb
}

// myFeedbackSummaryRunes 是「我的反馈」列表里每条问题摘要的最大字符数。
// 不输出完整反馈正文：长内容截断加省略号，多行内容折叠成单行摘要。
const myFeedbackSummaryRunes = 24

// feedbackSummary 生成紧凑的问题摘要：折叠所有空白/换行、清洗 Markdown 特殊
// 字符并截断到 maxRunes 个字符（超出加省略号）。仅用于列表摘要展示，
// 不改数据库里的完整内容。
func feedbackSummary(content string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = myFeedbackSummaryRunes
	}
	s := collapseSpaces(sanitizeForMarkdown(strings.TrimSpace(content)))
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func myFeedbackText(rows []feedbackRow) string {
	if len(rows) == 0 {
		return "你还没有提交过反馈。\n发送 `反馈 内容` 即可提交（内容 5~500 字，最多 3 张图片）。"
	}
	var b strings.Builder
	b.WriteString("## 我的反馈（最近 " + fmt.Sprint(len(rows)) + " 条）\n\n")
	for _, f := range rows {
		fmt.Fprintf(&b, "**#%d · %s**（%s）\n%s\n\n",
			f.ID, statusLabel(f.Status), formatTime(f.UpdatedAt),
			feedbackSummary(f.Content, myFeedbackSummaryRunes))
	}
	return strings.TrimRight(b.String(), "\n")
}

func adminListText(rows []feedbackRow, page, totalPages, total int) string {
	if len(rows) == 0 {
		return "没有未完结的反馈。"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## 未完结反馈（第 %d/%d 页，共 %d 条）\n\n", page, totalPages, total)
	for _, f := range rows {
		fmt.Fprintf(&b, "**#%d · %s** %s（%s）\n%s\n\n",
			f.ID, statusLabel(f.Status), sanitizeForMarkdown(orDefault(f.Nickname, "群友")),
			formatTime(f.UpdatedAt),
			truncateRunes(sanitizeForMarkdown(strings.TrimSpace(f.Content)), 100))
	}
	return strings.TrimRight(b.String(), "\n")
}
