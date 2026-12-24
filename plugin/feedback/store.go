package feedback

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	sql "github.com/FloatTech/sqlite"
)

const (
	statusNew      = "new"
	statusDoing    = "doing"
	statusNeedInfo = "need_info"
	statusFixed    = "fixed"
	statusClosed   = "closed"

	noticePending = "pending"
	noticeSent    = "sent"
	noticeFailed  = "failed"
	noticeExpired = "expired"

	// 待发通知超过 30 天不再补发。
	noticeMaxAge = 30 * 24 * time.Hour
)

type feedbackRow struct {
	ID            int64  `db:"id"`
	AppID         string `db:"app_id"`
	GroupOpenID   string `db:"group_openid"`
	UserOpenID    string `db:"user_openid"`
	Nickname      string `db:"nickname"`
	Content       string `db:"content"`
	Images        string `db:"images"`
	Status        string `db:"status"`
	HandlerOpenID string `db:"handler_openid"`
	CreatedAt     int64  `db:"created_at"`
	UpdatedAt     int64  `db:"updated_at"`
}

// feedbackSettingRow 保存每个机器人的反馈插件配置（目前是工单收集群）。
type feedbackSettingRow struct {
	AppID              string `db:"app_id"`
	CollectGroupOpenID string `db:"collect_group_openid"`
	UpdatedAt          int64  `db:"updated_at"`
}

type noticeRow struct {
	ID          int64  `db:"id"`
	FeedbackID  int64  `db:"feedback_id"`
	AppID       string `db:"app_id"`
	GroupOpenID string `db:"group_openid"`
	UserOpenID  string `db:"user_openid"`
	Text        string `db:"text"`
	State       string `db:"state"`
	Tries       int    `db:"tries"`
	LastError   string `db:"last_error"`
	CreatedAt   int64  `db:"created_at"`
	SentAt      int64  `db:"sent_at"`
}

var (
	storeMu      sync.Mutex
	storeDB      sql.Sqlite
	storeOpen    bool
	pendingReady bool
	// pendingGroups 内存里记录哪些群还有待发通知，避免每条群消息都查库。
	pendingGroups = make(map[string]struct{})
)

func pendingKey(appID, groupOID string) string { return appID + "\x00" + groupOID }

func dbFilePath() string {
	return filepath.Join(engine.DataFolder(), "feedback.db")
}

// ensureStore 打开数据库并建表；失败时下次调用仍会重试。
func ensureStore() error {
	storeMu.Lock()
	defer storeMu.Unlock()
	if storeOpen {
		return nil
	}
	dir := engine.DataFolder()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	storeDB = sql.New(filepath.Join(dir, "feedback.db"))
	if err := storeDB.Open(time.Hour); err != nil {
		return err
	}
	if err := storeDB.Create("feedback", &feedbackRow{}); err != nil {
		_ = storeDB.Close()
		return err
	}
	if err := storeDB.Create("notice", &noticeRow{}); err != nil {
		_ = storeDB.Close()
		return err
	}
	if err := storeDB.Create("setting", &feedbackSettingRow{}); err != nil {
		_ = storeDB.Close()
		return err
	}
	storeOpen = true
	loadPendingGroupsLocked()
	pendingReady = true
	return nil
}

// ensurePendingLoaded 让补发监听在第一次收到群消息时只加载一次待发群集合。
func ensurePendingLoaded() error {
	storeMu.Lock()
	if pendingReady {
		storeMu.Unlock()
		return nil
	}
	// 数据库文件都还没创建：说明从未有人提交过反馈，没有待发通知。
	if _, err := os.Stat(dbFilePath()); err != nil {
		pendingReady = true
		storeMu.Unlock()
		return nil
	}
	storeMu.Unlock()
	return ensureStore()
}

// loadPendingGroupsLocked 需持有 storeMu。
func loadPendingGroupsLocked() {
	pendingGroups = make(map[string]struct{})
	cutoff := time.Now().Add(-noticeMaxAge).Unix()
	// 超过 30 天仍未发出的 pending 通知先标过期，不再进入补发队列。
	_, _ = storeDB.Exec("UPDATE notice SET state = ?, last_error = ? WHERE state = ? AND created_at <= ?",
		noticeExpired, "超过30天未送达", noticePending, cutoff)
	n := noticeRow{}
	_ = storeDB.FindFor("notice", &n, "WHERE state = ? AND created_at > ?",
		func() error {
			pendingGroups[pendingKey(n.AppID, n.GroupOpenID)] = struct{}{}
			return nil
		}, noticePending, cutoff)
}

func dropPendingGroup(appID, groupOID string) {
	if err := ensureStore(); err != nil {
		return
	}
	storeMu.Lock()
	delete(pendingGroups, pendingKey(appID, groupOID))
	storeMu.Unlock()
}

func insertFeedbackLocked(f *feedbackRow) (int64, error) {
	var max feedbackRow
	err := storeDB.Find("feedback", &max, "ORDER BY id DESC LIMIT 1")
	id := int64(1)
	if err == nil {
		id = max.ID + 1
	} else if !errors.Is(err, sql.ErrNullResult) {
		return 0, err
	}
	now := time.Now().Unix()
	f.CreatedAt, f.UpdatedAt = now, now
	for attempt := int64(0); attempt < 8; attempt++ {
		f.ID = id + attempt
		if err := storeDB.InsertUnique("feedback", f); err == nil {
			return f.ID, nil
		}
	}
	return 0, fmt.Errorf("分配反馈编号失败")
}

func insertFeedback(f *feedbackRow) (int64, error) {
	if err := ensureStore(); err != nil {
		return 0, err
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	return insertFeedbackLocked(f)
}

func getFeedback(id int64, appID string) (*feedbackRow, error) {
	if err := ensureStore(); err != nil {
		return nil, err
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	var f feedbackRow
	if err := storeDB.Find("feedback", &f, "WHERE id = ? AND app_id = ?", id, appID); err != nil {
		return nil, err
	}
	return &f, nil
}

// getFeedbackAny 给需要按 id 查找（但随后还要校验 app_id 的场景用）。
func getFeedbackAny(id int64) (*feedbackRow, error) {
	if err := ensureStore(); err != nil {
		return nil, err
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	var f feedbackRow
	if err := storeDB.Find("feedback", &f, "WHERE id = ?", id); err != nil {
		return nil, err
	}
	return &f, nil
}

// updateStatus 带旧状态条件更新；没更新到行说明已经处理过/已关闭。
func updateStatus(id int64, appID, newStatus, handlerOID string) (bool, error) {
	if err := ensureStore(); err != nil {
		return false, err
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	res, err := storeDB.Exec(
		"UPDATE feedback SET status = ?, handler_openid = ?, updated_at = ? "+
			"WHERE id = ? AND app_id = ? AND status IN (?, ?, ?)",
		newStatus, handlerOID, time.Now().Unix(), id, appID,
		statusNew, statusDoing, statusNeedInfo)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func supplementFeedback(id int64, appID, userOID, addition string) (bool, error) {
	if err := ensureStore(); err != nil {
		return false, err
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	res, err := storeDB.Exec(
		"UPDATE feedback SET content = content || ?, updated_at = ? "+
			"WHERE id = ? AND app_id = ? AND user_openid = ? AND status IN (?, ?, ?)",
		addition, time.Now().Unix(), id, appID, userOID,
		statusNew, statusDoing, statusNeedInfo)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func listMyFeedback(appID, userOID string, limit int) ([]feedbackRow, error) {
	if err := ensureStore(); err != nil {
		return nil, err
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	out := make([]feedbackRow, 0, limit)
	var f feedbackRow
	err := storeDB.FindFor("feedback", &f,
		"WHERE app_id = ? AND user_openid = ? ORDER BY id DESC LIMIT ?",
		func() error { out = append(out, f); return nil }, appID, userOID, limit)
	if err != nil && !errors.Is(err, sql.ErrNullResult) {
		return nil, err
	}
	return out, nil
}

func listOpenFeedback(appID string) ([]feedbackRow, error) {
	if err := ensureStore(); err != nil {
		return nil, err
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	out := make([]feedbackRow, 0, 16)
	var f feedbackRow
	err := storeDB.FindFor("feedback", &f,
		"WHERE app_id = ? AND status IN (?, ?, ?) ORDER BY id DESC",
		func() error { out = append(out, f); return nil }, appID, statusNew, statusDoing, statusNeedInfo)
	if err != nil && !errors.Is(err, sql.ErrNullResult) {
		return nil, err
	}
	return out, nil
}

func insertNoticeLocked(n *noticeRow) (int64, error) {
	var max noticeRow
	err := storeDB.Find("notice", &max, "ORDER BY id DESC LIMIT 1")
	id := int64(1)
	if err == nil {
		id = max.ID + 1
	} else if !errors.Is(err, sql.ErrNullResult) {
		return 0, err
	}
	n.CreatedAt = time.Now().Unix()
	for attempt := int64(0); attempt < 8; attempt++ {
		n.ID = id + attempt
		if err := storeDB.InsertUnique("notice", n); err == nil {
			if n.State == noticePending {
				pendingGroups[pendingKey(n.AppID, n.GroupOpenID)] = struct{}{}
			}
			return n.ID, nil
		}
	}
	return 0, fmt.Errorf("分配通知编号失败")
}

func insertNotice(n *noticeRow) (int64, error) {
	if err := ensureStore(); err != nil {
		return 0, err
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	return insertNoticeLocked(n)
}

func getNotice(id int64) (*noticeRow, error) {
	if err := ensureStore(); err != nil {
		return nil, err
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	var n noticeRow
	if err := storeDB.Find("notice", &n, "WHERE id = ?", id); err != nil {
		return nil, err
	}
	return &n, nil
}

// refreshPendingGroupLocked 删除已没有 pending 通知的群记录。
func refreshPendingGroupLocked(appID, groupOID string) {
	key := pendingKey(appID, groupOID)
	if _, ok := pendingGroups[key]; !ok {
		return
	}
	cnt := 0
	var n noticeRow
	_ = storeDB.FindFor("notice", &n,
		"WHERE app_id = ? AND group_openid = ? AND state = ? LIMIT 1",
		func() error { cnt++; return nil }, appID, groupOID, noticePending)
	if cnt == 0 {
		delete(pendingGroups, key)
	}
}

func markNoticeSent(id int64, tries int, lastErr string) error {
	if err := ensureStore(); err != nil {
		return err
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	var n noticeRow
	_ = storeDB.Find("notice", &n, "WHERE id = ?", id)
	_, err := storeDB.Exec(
		"UPDATE notice SET state = ?, tries = ?, last_error = ?, sent_at = ? WHERE id = ?",
		noticeSent, tries, lastErr, time.Now().Unix(), id)
	if n.AppID != "" {
		refreshPendingGroupLocked(n.AppID, n.GroupOpenID)
	}
	return err
}

func markNoticeState(id int64, state string, tries int, lastErr string) error {
	if err := ensureStore(); err != nil {
		return err
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	var n noticeRow
	_ = storeDB.Find("notice", &n, "WHERE id = ?", id)
	_, err := storeDB.Exec(
		"UPDATE notice SET state = ?, tries = ?, last_error = ? WHERE id = ?",
		state, tries, lastErr, id)
	if n.AppID != "" {
		refreshPendingGroupLocked(n.AppID, n.GroupOpenID)
	}
	return err
}

func recordNoticeTries(id int64, tries int, lastErr string) error {
	if err := ensureStore(); err != nil {
		return err
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	_, err := storeDB.Exec("UPDATE notice SET tries = ?, last_error = ? WHERE id = ?", tries, lastErr, id)
	return err
}

func listPendingNotices(appID, groupOID string, limit int) ([]noticeRow, error) {
	if err := ensureStore(); err != nil {
		return nil, err
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	out := make([]noticeRow, 0, limit)
	var n noticeRow
	minCreated := time.Now().Add(-noticeMaxAge).Unix()
	err := storeDB.FindFor("notice", &n,
		"WHERE app_id = ? AND group_openid = ? AND state = ? AND created_at > ? ORDER BY id ASC LIMIT ?",
		func() error { out = append(out, n); return nil },
		appID, groupOID, noticePending, minCreated, limit)
	if err != nil && !errors.Is(err, sql.ErrNullResult) {
		return nil, err
	}
	return out, nil
}

func pendingGroupExists(appID, groupOID string) bool {
	if err := ensurePendingLoaded(); err != nil {
		return false
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	_, ok := pendingGroups[pendingKey(appID, groupOID)]
	return ok
}

// markExpiredNotices 把超过 30 天仍 pending 的通知标为 expired（补发监听和启动时调用）。
func markExpiredNotices() {
	if err := ensureStore(); err != nil {
		return
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	_, _ = storeDB.Exec("UPDATE notice SET state = ?, last_error = ? WHERE state = ? AND created_at <= ?",
		noticeExpired, "超过30天未送达", noticePending, time.Now().Add(-noticeMaxAge).Unix())
}

// setCollectGroupOpenID 设置/清除某机器人的反馈工单收集群（空字符串表示清除）。
func setCollectGroupOpenID(appID, groupOID string) error {
	if err := ensureStore(); err != nil {
		return err
	}
	appID = strings.TrimSpace(appID)
	groupOID = strings.TrimSpace(groupOID)
	storeMu.Lock()
	defer storeMu.Unlock()
	now := time.Now().Unix()
	res, err := storeDB.Exec("UPDATE setting SET collect_group_openid = ?, updated_at = ? WHERE app_id = ?",
		groupOID, now, appID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	_, err = storeDB.Exec("INSERT INTO setting (app_id, collect_group_openid, updated_at) VALUES (?, ?, ?)",
		appID, groupOID, now)
	return err
}

// collectGroupOpenID 返回某机器人的反馈工单收集群 openid；未设置返回空串。
func collectGroupOpenID(appID string) (string, error) {
	if err := ensureStore(); err != nil {
		return "", err
	}
	appID = strings.TrimSpace(appID)
	storeMu.Lock()
	defer storeMu.Unlock()
	var row feedbackSettingRow
	err := storeDB.Find("setting", &row, "WHERE app_id = ?", appID)
	if errors.Is(err, sql.ErrNullResult) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(row.CollectGroupOpenID), nil
}

func sanitizeForMarkdown(s string) string {
	// 不能让用户输入里的 <qqbot-at-everyone /> 或 <@...> 被平台解析成 @。
	s = strings.ReplaceAll(s, "<", "＜")
	return s
}
