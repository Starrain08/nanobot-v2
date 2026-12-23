package feedback

import (
	"os"
	"testing"
	"time"
)

// 模拟“有待发通知时重启机器人”：关闭并清空内存状态后，ensureStore/补发监听
// 应能从数据库重新加载 pending 群集合。
func TestPendingNoticeSurvivesRestart(t *testing.T) {
	storeMu.Lock()
	if storeOpen {
		_ = storeDB.Close()
		storeOpen = false
	}
	pendingReady = false
	pendingGroups = make(map[string]struct{})
	storeMu.Unlock()
	_ = os.Remove(dbFilePath())

	if err := ensureStore(); err != nil {
		t.Fatalf("ensureStore: %v", err)
	}
	appID := "app-restart-test"
	groupOID := "GROUP_RESTART_TEST"
	fb := &feedbackRow{
		AppID: appID, GroupOpenID: groupOID, UserOpenID: "USER_RESTART",
		Nickname: "测试", Content: "重启持久化测试内容", Status: statusNew,
	}
	id, err := insertFeedback(fb)
	if err != nil {
		t.Fatalf("insertFeedback: %v", err)
	}
	n := &noticeRow{
		FeedbackID: id, AppID: appID, GroupOpenID: groupOID, UserOpenID: "USER_RESTART",
		Text: "**反馈 #" + itoa64(id) + " 已修复**", State: noticePending,
	}
	if _, err := insertNotice(n); err != nil {
		t.Fatalf("insertNotice: %v", err)
	}
	if !pendingGroupExists(appID, groupOID) {
		t.Fatal("新通知入队后应在 pendingGroups 中")
	}

	// 模拟进程重启：丢掉所有内存状态，只保留数据库。
	storeMu.Lock()
	_ = storeDB.Close()
	storeOpen = false
	pendingReady = false
	pendingGroups = make(map[string]struct{})
	storeMu.Unlock()

	if err := ensurePendingLoaded(); err != nil {
		t.Fatalf("ensurePendingLoaded: %v", err)
	}
	if !pendingGroupExists(appID, groupOID) {
		t.Fatal("重启后没有从数据库恢复待补发群")
	}
	rows, err := listPendingNotices(appID, groupOID, 5)
	if err != nil || len(rows) != 1 || rows[0].FeedbackID != id {
		t.Fatalf("pending notices after restart = %+v err=%v", rows, err)
	}
	if got := time.Unix(rows[0].CreatedAt, 0); got.IsZero() {
		t.Fatal("notice created_at 未落库")
	}
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [24]byte
	i := len(buf)
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
