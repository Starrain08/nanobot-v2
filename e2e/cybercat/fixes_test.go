package cybercat_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
	_ "modernc.org/sqlite"
)

func msgText(t *testing.T, r fakeplatform.Request) string {
	t.Helper()
	var body struct {
		Content  string `json:"content"`
		Markdown struct {
			Content string `json:"content"`
		} `json:"markdown"`
	}
	if err := json.Unmarshal(r.Body, &body); err != nil {
		return ""
	}
	if body.Content != "" {
		return body.Content
	}
	return body.Markdown.Content
}

// 新群直接看排行榜应回“没有人养猫哦”，而不是 no such table 的 [ERROR]。
func TestCatRankingEmptyGroup(t *testing.T) {
	h := newCatHarness(t)
	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs("G_EMPTY_RANK", "U_RANK", "member", "猫猫排行榜", fmt.Sprintf("MSG_RK%d", h.n))); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		got := msgText(t, r)
		if strings.Contains(got, "[ERROR]") || strings.Contains(got, "no such table") {
			t.Fatalf("空群排行榜报错: %q", got)
		}
		if !strings.Contains(got, "没有人养猫") {
			t.Fatalf("空群排行榜回复异常: %q", got)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("空群排行榜没有回复")
	}
}

// 上传猫猫照片依赖 ZeroBot 的 HasPicture 读取 image 段的 url 字段；
// 修复前基座只写 file 字段，命令会误以为没发图并等待 120 秒。
func TestCatUploadPhotoRecognizesAttachment(t *testing.T) {
	h := newCatHarness(t)
	groupOID, userOID := "G_UP", "U_UP"
	_ = h.say(t, groupOID, userOID, "猫猫状态")
	gid := h.bot.IDs().IID("group", groupOID)
	uid := h.bot.IDs().IID("member", userOID)
	insertCat(t, fmt.Sprintf("group%d", gid), fmt.Sprint(uid), "猫娘小橘")
	// 清掉旧缓存，让上传后写入的新缓存成为唯一来源。
	clearCacheFiles(t, uid, gid)

	img := image.NewRGBA(image.Rect(0, 0, 3, 3))
	img.Set(1, 1, color.RGBA{G: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(buf.Bytes())
	}))
	defer srv.Close()

	raw, _ := json.Marshal(map[string]interface{}{
		"id": "EVT_CAT_UP", "op": 0, "s": 1, "t": "GROUP_AT_MESSAGE_CREATE",
		"d": map[string]interface{}{
			"id": "MSG_CAT_UP", "group_openid": groupOID,
			"content": "上传猫猫照片", "timestamp": "2026-12-24T13:00:00+08:00",
			"message_type": 0,
			"author": map[string]interface{}{
				"id": userOID, "member_openid": userOID, "username": "铲屎官", "member_role": "member",
			},
			"attachments": []map[string]interface{}{
				{"url": srv.URL + "/new-cat.png?rkey=abc", "content_type": "image/png", "filename": "new-cat.png", "size": buf.Len()},
			},
		},
	})
	if err := h.bot.Feed(raw); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		got := msgText(t, r)
		if strings.Contains(got, "请发送一张图片") {
			t.Fatalf("上传图片没有被识别到: %q", got)
		}
		if !strings.Contains(got, "成功") {
			t.Fatalf("上传猫图回复异常: %q", got)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("上传猫图没有回复（可能仍在等待图片）")
	}
	cache := filepath.Join("data", "cybercat", "cache", fmt.Sprintf("%d_%d.png", uid, gid))
	if st, err := os.Stat(cache); err != nil || st.Size() == 0 {
		t.Fatalf("新上传的猫图没有保存到缓存 %s: %v", cache, err)
	}
}

func clearCacheFiles(t *testing.T, uid, gid int64) {
	t.Helper()
	for _, ext := range []string{"png", "jpg", "gif", "webp"} {
		_ = os.Remove(filepath.Join("data", "cybercat", "cache", fmt.Sprintf("%d_%d.%s", uid, gid, ext)))
	}
}

// 新猫 LastTime=0 就打工，结算时不能把 LastTime 算成 1970 年导致下次状态显示饿死。
func TestCatWorkWithZeroLastTimeDoesNotDie(t *testing.T) {
	h := newCatHarness(t)
	groupOID, userOID := "G_WORK0", "U_WORK0"
	_ = h.say(t, groupOID, userOID, "猫猫状态")
	gid := h.bot.IDs().IID("group", groupOID)
	uid := h.bot.IDs().IID("member", userOID)
	insertCat(t, fmt.Sprintf("group%d", gid), fmt.Sprint(uid), "打工猫")

	// 构造：LastTime=0，Work 是 2 小时前开始、1 小时工期的已结束工作。
	db, err := sql.Open("sqlite3", filepath.Join("data", "cybercat", "catdata.db"))
	if err != nil {
		t.Fatal(err)
	}
	work := (time.Now().Unix()-7200)*10 + 1
	if _, err := db.Exec(`UPDATE "group`+fmt.Sprint(gid)+`" SET LastTime=0, Work=?, Satiety=100, Weight=5, Mood=100 WHERE User=?`, work, uid); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	time.Sleep(300 * time.Millisecond)
	h.n++
	if err := h.bot.Feed(fakeplatform.EventAs(groupOID, userOID, "member", "猫猫状态", fmt.Sprintf("MSG_W0%d", h.n))); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-h.fp.Sent:
		got := msgText(t, r)
		if strings.Contains(got, "饿死") || strings.Contains(got, "去世") {
			t.Fatalf("LastTime=0 打工结算后猫被饿死: %q", got)
		}
		if !strings.Contains(got, "打工猫") {
			t.Fatalf("状态回复异常: %q", got)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("状态没有回复")
	}
}
