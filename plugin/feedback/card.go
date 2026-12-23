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
	var b strings.Builder
	fmt.Fprintf(&b, "## 反馈 #%d · %s\n\n", f.ID, statusLabel(f.Status))
	fmt.Fprintf(&b, "**提交人**：%s\n\n", sanitizeForMarkdown(orDefault(f.Nickname, "群友")))
	fmt.Fprintf(&b, "**用户**：`%s`\n\n", sanitizeForMarkdown(f.UserOpenID))
	fmt.Fprintf(&b, "**群**：`%s`\n\n", sanitizeForMarkdown(f.GroupOpenID))
	fmt.Fprintf(&b, "**时间**：%s\n\n", formatTime(f.CreatedAt))
	fmt.Fprintf(&b, "**内容**：\n%s\n", sanitizeForMarkdown(f.Content))
	if imgs := imagePaths(f.Images); len(imgs) > 0 {
		fmt.Fprintf(&b, "\n**附图**：%d 张（已保存到本地）\n", len(imgs))
	}
	if f.HandlerOpenID != "" {
		fmt.Fprintf(&b, "\n**处理人**：`%s`\n", sanitizeForMarkdown(f.HandlerOpenID))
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
			Permission:    buttonPermission(ownerOID, false),
			UnsupportTips: "当前客户端不支持该按钮",
		},
	}
	mine := nb.CallbackButton("我的反馈", "fb:mine:0")
	mine.Action.Permission = buttonPermission(ownerOID, false)
	return nb.Keyboard{Content: &nb.KeyboardContent{Rows: []nb.Row{
		{Buttons: []nb.Button{write, mine}},
	}}}
}

func mineKeyboard(ownerOID string) nb.Keyboard {
	mine := nb.CallbackButton("我的反馈", "fb:mine:0")
	mine.Action.Permission = buttonPermission(ownerOID, false)
	return nb.Keyboard{Content: &nb.KeyboardContent{Rows: []nb.Row{{Buttons: []nb.Button{mine}}}}}
}

// buttonPermission：卡片按钮优先只允许触发者本人点击（Type=0）；
// 取不到 openid 时按调用方的 failClosed 选择仅管理者(1)或所有人(2)。
func buttonPermission(ownerOID string, failClosed bool) *nb.Permission {
	if ownerOID != "" {
		return &nb.Permission{Type: 0, SpecifyUserIDs: []string{ownerOID}}
	}
	if failClosed {
		return &nb.Permission{Type: 1}
	}
	return &nb.Permission{Type: 2}
}

func commandButton(label, data string) nb.Button {
	return nb.Button{
		ID:         "fb_cmd_" + data,
		RenderData: &nb.RenderData{Label: label, VisitedLabel: label, Style: 1},
		Action: &nb.Action{
			Type: 2, Data: data,
			Permission:    &nb.Permission{Type: 2},
			UnsupportTips: "当前客户端不支持该按钮",
		},
	}
}

// adminTicketKeyboard 返回管理员工单卡片的操作按钮。
// 回调/指令按钮都只做客户端入口；真正权限由回调与指令规则里的 SuperUserPermission 校验。
func adminTicketKeyboard(id int64) nb.Keyboard {
	doing := nb.CallbackButton("处理中", fmt.Sprintf("fb:doing:%d", id))
	fixed := nb.CallbackButton("已修复", fmt.Sprintf("fb:fixed:%d", id))
	noteFix := commandButton("修复并说明", fmt.Sprintf("反馈修复 %d ", id))
	closeBtn := commandButton("不处理", fmt.Sprintf("反馈关闭 %d ", id))
	ask := commandButton("追问", fmt.Sprintf("反馈追问 %d ", id))
	return nb.Keyboard{Content: &nb.KeyboardContent{Rows: []nb.Row{
		{Buttons: []nb.Button{doing, fixed}},
		{Buttons: []nb.Button{noteFix, closeBtn}},
		{Buttons: []nb.Button{ask}},
	}}}
}

func adminListKeyboard(page, totalPages int) nb.Keyboard {
	row := nb.Row{}
	if page > 1 {
		prev := nb.CallbackButton("上一页", fmt.Sprintf("fb:list:%d", page-1))
		row.Buttons = append(row.Buttons, prev)
	}
	if page < totalPages {
		next := nb.CallbackButton("下一页", fmt.Sprintf("fb:list:%d", page+1))
		row.Buttons = append(row.Buttons, next)
	}
	kb := nb.Keyboard{Content: &nb.KeyboardContent{}}
	if len(row.Buttons) > 0 {
		kb.Content.Rows = append(kb.Content.Rows, row)
	}
	return kb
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
			truncateRunes(sanitizeForMarkdown(strings.TrimSpace(f.Content)), 80))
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
