package feedback

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/sirupsen/logrus"
	"github.com/wdvxdr1123/ZeroBot/message"
)

var (
	flushDelay      = 3 * time.Second
	noticeRetryWait = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute}
	sendTimeout     = 20 * time.Second

	flushMu        sync.Mutex
	flushScheduled = make(map[string]bool)

	retryMu        sync.Mutex
	retryScheduled = make(map[int64]bool)
)

func noticeBody(n *noticeRow, text string) string {
	return `<qqbot-at-user id="` + n.UserOpenID + `" />` + "\n" + text
}

// sendGroupMarkdownOnce 发送一次群 markdown。发送前先把主动开关置为 true，
// 让平台裁决；如果平台返回 40034100/40034105，基座会自动把它改回 false 并映射
// 成 ErrNoReplyWindow。
func sendGroupMarkdownOnce(bot *nb.Bot, groupOID, body string) error {
	bot.Caps().SetProactive(nb.SceneGroup, groupOID, true)
	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()
	_, err := bot.SendGroup(ctx, groupOID, message.Message{nb.MarkdownSegment(body)})
	return err
}

func sendC2CText(bot *nb.Bot, openID, text string) error {
	bot.Caps().SetProactive(nb.SceneC2C, openID, true)
	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()
	_, err := bot.SendC2C(ctx, openID, message.Message{message.Text(text)})
	return err
}

func embeddedErrCode(err error) int {
	var ee *nb.EmbeddedError
	if errors.As(err, &ee) {
		return ee.ErrCode
	}
	return 0
}

func isBotRemovedFromGroup(err error) bool {
	// 40034101：机器人已不在该群。其余错误继续按可重试/无窗口处理。
	return embeddedErrCode(err) == 40034101
}

// sendCollectorTicket 把新工单以带操作按钮的卡片发送到收集群。
func sendCollectorTicket(bot *nb.Bot, groupOID string, fb *feedbackRow) error {
	bot.Caps().SetProactive(nb.SceneGroup, groupOID, true)
	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()
	_, err := bot.SendGroup(ctx, groupOID, message.Message{
		nb.MarkdownSegment(feedbackCardMarkdownForGroup(fb)),
		nb.KeyboardSegment(adminTicketKeyboard(bot, fb.ID)),
	})
	return err
}

// sendCollectorSupplement 把补充信息以带操作按钮的卡片发送到收集群。
func sendCollectorSupplement(bot *nb.Bot, groupOID string, fb *feedbackRow, supplement string) error {
	bot.Caps().SetProactive(nb.SceneGroup, groupOID, true)
	ctx, cancel := context.WithTimeout(context.Background(), sendTimeout)
	defer cancel()
	_, err := bot.SendGroup(ctx, groupOID, message.Message{
		nb.MarkdownSegment(feedbackSupplementCardMarkdown(fb, supplement)),
		nb.KeyboardSegment(adminTicketKeyboard(bot, fb.ID)),
	})
	return err
}

// notifyAdminsSupplement 通知管理员工单收到补充信息：配置了收集群时汇总到
// 收集群（卡片带管理按钮）；未配置或发送失败时回退私聊所有 super_openids。
// 与 notifyAdminsNewFeedback 一样异步执行，发送失败不影响用户补充本身。
func notifyAdminsSupplement(bot *nb.Bot, fb *feedbackRow, supplement string) {
	go func() {
		if groupOID, err := collectGroupOpenID(bot.AppID()); err == nil && groupOID != "" {
			if err := sendCollectorSupplement(bot, groupOID, fb, supplement); err == nil {
				return
			} else {
				logrus.Warnf("[feedback] 发送反馈 #%d 补充信息到收集群失败，回退私聊通知管理员: %v", fb.ID, err)
			}
		} else if err != nil {
			logrus.Warnf("[feedback] 读取收集群配置失败，回退私聊通知管理员: %v", err)
		}
		text := adminSupplementText(fb, supplement)
		for _, oid := range bot.SuperOpenIDs() {
			if strings.TrimSpace(oid) == "" {
				continue
			}
			if err := sendC2CText(bot, strings.TrimSpace(oid), text); err != nil {
				logrus.Infof("[feedback] 私聊通知管理员补充信息失败 %s: %v", oid, err)
			}
		}
	}()
}

// notifyAdminsNewFeedback 通知新反馈：配置了收集群时发到该群（带管理按钮卡片）；
// 未配置或收集群发送失败时，回退为私聊通知每位 super_openids；私聊失败不影响提交。
func notifyAdminsNewFeedback(bot *nb.Bot, fb *feedbackRow) {
	go func() {
		if groupOID, err := collectGroupOpenID(bot.AppID()); err == nil && groupOID != "" {
			if err := sendCollectorTicket(bot, groupOID, fb); err == nil {
				return
			} else {
				logrus.Warnf("[feedback] 发送反馈 #%d 到收集群失败，回退私聊通知管理员: %v", fb.ID, err)
			}
		} else if err != nil {
			logrus.Warnf("[feedback] 读取收集群配置失败，回退私聊通知管理员: %v", err)
		}
		text := adminNewFeedbackText(fb)
		for _, oid := range bot.SuperOpenIDs() {
			if strings.TrimSpace(oid) == "" {
				continue
			}
			if err := sendC2CText(bot, strings.TrimSpace(oid), text); err != nil {
				// 没加好友/主动私聊被拒都是可预期的，不影响工单本身。
				logrus.Infof("[feedback] 私聊通知管理员 %s 失败: %v", oid, err)
			}
		}
	}()
}

func notifyAdminsFailure(bot *nb.Bot, fb *feedbackRow, reason string) {
	go func() {
		text := fmt.Sprintf("反馈 #%d 的通知发送失败：%s\n可发送「反馈详情 %d」查看工单。", fb.ID, reason, fb.ID)
		if groupOID, err := collectGroupOpenID(bot.AppID()); err == nil && groupOID != "" {
			if err := sendGroupMarkdownOnce(bot, groupOID, text); err == nil {
				return
			} else {
				logrus.Warnf("[feedback] 发送通知失败告警到收集群失败，回退私聊管理员: %v", err)
			}
		}
		for _, oid := range bot.SuperOpenIDs() {
			if strings.TrimSpace(oid) == "" {
				continue
			}
			if err := sendC2CText(bot, strings.TrimSpace(oid), text); err != nil {
				logrus.Infof("[feedback] 私聊告知管理员失败 %s: %v", oid, err)
			}
		}
	}()
}

// deliverNotice 尝试投递一条已经落库的 pending 通知。
//
// 处理顺序对齐方案：
//   - 无回复窗口：立即再试一次，仍失败就留 pending 等群里下一条消息；
//   - 内容被审核拦截：去掉问题和说明，只发精简标题；仍失败标 failed 并告知管理员；
//   - 40034101 机器人已不在群：标 failed，告知管理员；
//   - 网络错误：记录 tries/last_error，按 1/5/30 分钟重试，之后等群消息补发。
func deliverNotice(bot *nb.Bot, n *noticeRow, fb *feedbackRow) error {
	body := noticeBody(n, n.Text)
	var lastErr error
	tries := n.Tries
	for i := 0; i < 2; i++ {
		err := sendGroupMarkdownOnce(bot, n.GroupOpenID, body)
		if err == nil {
			tries++
			return markNoticeSent(n.ID, tries, "")
		}
		lastErr = err
		if errors.Is(err, nb.ErrNoReplyWindow) {
			tries++
			_ = recordNoticeTries(n.ID, tries, err.Error())
			if i == 0 {
				continue
			}
			return err // 留在队列，等群里有消息时补发
		}
		break
	}
	if lastErr == nil {
		return nil
	}
	tries++

	if errors.Is(lastErr, nb.ErrContentRejected) {
		simple := noticeBody(n, fallbackNoticeText(fb.ID, fb.Status))
		if err2 := sendGroupMarkdownOnce(bot, n.GroupOpenID, simple); err2 == nil {
			return markNoticeSent(n.ID, tries, "内容被拦截，已发送精简通知: "+lastErr.Error())
		} else {
			_ = markNoticeState(n.ID, noticeFailed, tries, "content rejected: "+err2.Error())
			notifyAdminsFailure(bot, fb, "内容被审核拦截且精简通知也失败: "+err2.Error())
			return err2
		}
	}
	if isBotRemovedFromGroup(lastErr) {
		_ = markNoticeState(n.ID, noticeFailed, tries, lastErr.Error())
		notifyAdminsFailure(bot, fb, "机器人已不在该群: "+lastErr.Error())
		return lastErr
	}

	// 网络/其他错误：保留 pending，安排定时重试，之后仍等群消息补发。
	_ = recordNoticeTries(n.ID, tries, lastErr.Error())
	scheduleNoticeRetry(bot, n, fb, tries)
	return lastErr
}

// queueUserNotice 先写 notice 表，再尝试发送。
func queueUserNotice(bot *nb.Bot, fb *feedbackRow, status, note, defaultNote string) error {
	n := &noticeRow{
		FeedbackID:  fb.ID,
		AppID:       fb.AppID,
		GroupOpenID: fb.GroupOpenID,
		UserOpenID:  fb.UserOpenID,
		Text:        userNoticeText(fb, status, note, defaultNote),
		State:       noticePending,
		LastError:   "",
	}
	if _, err := insertNotice(n); err != nil {
		return err
	}
	return deliverNotice(bot, n, fb)
}

func scheduleNoticeRetry(bot *nb.Bot, n *noticeRow, fb *feedbackRow, tries int) {
	idx := tries - 1
	if idx < 0 || idx >= len(noticeRetryWait) {
		return
	}
	retryMu.Lock()
	if retryScheduled[n.ID] {
		retryMu.Unlock()
		return
	}
	retryScheduled[n.ID] = true
	retryMu.Unlock()
	delay := noticeRetryWait[idx]
	go func(id int64) {
		defer func() {
			retryMu.Lock()
			delete(retryScheduled, id)
			retryMu.Unlock()
		}()
		time.Sleep(delay)
		nn, err := getNotice(id)
		if err != nil || nn.State != noticePending {
			return
		}
		ff, err := getFeedback(nn.FeedbackID, nn.AppID)
		if err != nil {
			return
		}
		_ = deliverNotice(bot, nn, ff)
	}(n.ID)
}

// flushPendingGroup 在群里出现新消息 3 秒后补发待发通知：同群合并一条，每次最多 5 条。
func flushPendingGroup(bot *nb.Bot, appID, groupOID string) {
	rows, err := listPendingNotices(appID, groupOID, 5)
	if err != nil || len(rows) == 0 {
		dropPendingGroup(appID, groupOID)
		return
	}
	now := time.Now()
	bodies := make([]string, 0, len(rows))
	sendRows := make([]noticeRow, 0, len(rows))
	for _, n := range rows {
		if now.Sub(time.Unix(n.CreatedAt, 0)) > noticeMaxAge {
			_ = markNoticeState(n.ID, noticeExpired, n.Tries, "超过30天未送达")
			continue
		}
		bodies = append(bodies, noticeBody(&n, n.Text))
		sendRows = append(sendRows, n)
	}
	if len(sendRows) == 0 {
		dropPendingGroup(appID, groupOID)
		return
	}
	combined := strings.Join(bodies, "\n\n")
	err = sendGroupMarkdownOnce(bot, groupOID, combined)
	if err == nil {
		for _, n := range sendRows {
			_ = markNoticeSent(n.ID, n.Tries+1, "")
		}
		return
	}
	if errors.Is(err, nb.ErrNoReplyWindow) {
		for _, n := range sendRows {
			_ = recordNoticeTries(n.ID, n.Tries+1, err.Error())
		}
		return // 留在队列等下一次群消息
	}
	if errors.Is(err, nb.ErrContentRejected) {
		var simple []string
		for _, n := range sendRows {
			fb, ferr := getFeedback(n.FeedbackID, n.AppID)
			status := statusFixed
			if ferr == nil && fb != nil {
				status = fb.Status
			}
			simple = append(simple, noticeBody(&n, fallbackNoticeText(n.FeedbackID, status)))
		}
		if err2 := sendGroupMarkdownOnce(bot, groupOID, strings.Join(simple, "\n\n")); err2 == nil {
			for _, n := range sendRows {
				_ = markNoticeSent(n.ID, n.Tries+1, "内容被拦截，已发送精简通知")
			}
			return
		}
		for _, n := range sendRows {
			_ = markNoticeState(n.ID, noticeFailed, n.Tries+1, "补发内容被审核拦截")
		}
		if fb, ferr := getFeedback(sendRows[0].FeedbackID, sendRows[0].AppID); ferr == nil {
			notifyAdminsFailure(bot, fb, "补发内容被审核拦截")
		}
		return
	}
	if isBotRemovedFromGroup(err) {
		for _, n := range sendRows {
			_ = markNoticeState(n.ID, noticeFailed, n.Tries+1, err.Error())
		}
		if fb, ferr := getFeedback(sendRows[0].FeedbackID, sendRows[0].AppID); ferr == nil {
			notifyAdminsFailure(bot, fb, "机器人已不在该群: "+err.Error())
		}
		return
	}
	// 网络错误：记录尝试次数并继续留在队列（下次群消息还会尝试补发）。
	for _, n := range sendRows {
		_ = recordNoticeTries(n.ID, n.Tries+1, err.Error())
	}
}

func scheduleFlush(bot *nb.Bot, appID, groupOID string) {
	key := pendingKey(appID, groupOID)
	flushMu.Lock()
	if flushScheduled[key] {
		flushMu.Unlock()
		return
	}
	flushScheduled[key] = true
	flushMu.Unlock()
	go func() {
		defer func() {
			flushMu.Lock()
			delete(flushScheduled, key)
			flushMu.Unlock()
		}()
		time.Sleep(flushDelay)
		flushPendingGroup(bot, appID, groupOID)
	}()
}
