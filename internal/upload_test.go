package nb_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	"github.com/FloatTech/NanoBot/v2/internal/fakeplatform"
)

// TestDirectUploadUsesBase64 covers the ≤5MB path: one request with file_data.
func TestDirectUploadUsesBase64(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)

	data := []byte("hello media")
	fi, err := b.UploadBytes(context.Background(), nb.SceneGroup, "G1", "a.txt", data, 4)
	if err != nil {
		t.Fatalf("UploadBytes: %v", err)
	}
	if fi != "FILE_INFO_DIRECT" {
		t.Fatalf("file_info = %q", fi)
	}
	var found bool
	for _, r := range fp.Requests() {
		if strings.HasSuffix(r.Path, "/files") {
			found = true
			var body struct {
				FileData string `json:"file_data"`
				FileName string `json:"file_name"`
				FileType int    `json:"file_type"`
			}
			if err := json.Unmarshal(r.Body, &body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			decoded, err := base64.StdEncoding.DecodeString(body.FileData)
			if err != nil {
				t.Fatalf("file_data must be base64: %v", err)
			}
			if string(decoded) != string(data) {
				t.Fatalf("roundtrip mismatch: %q", decoded)
			}
			if body.FileName != "a.txt" || body.FileType != 4 {
				t.Fatalf("bad metadata: %+v", body)
			}
		}
	}
	if !found {
		t.Fatal("no /files request")
	}
}

// TestChunkedUploadFourSteps covers the >5MB path: prepare → PUT ×N →
// part_finish ×N → files{upload_id}.
func TestChunkedUploadFourSteps(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)

	data := make([]byte, 6<<20) // 6MB > 5MB direct limit
	for i := range data {
		data[i] = byte(i % 251)
	}
	fi, err := b.UploadBytes(context.Background(), nb.SceneGroup, "G1", "big.bin", data, 4)
	if err != nil {
		t.Fatalf("UploadBytes: %v", err)
	}
	if fi != "FILE_INFO_CHUNKED" {
		t.Fatalf("file_info = %q", fi)
	}

	paths := fp.Paths()
	var prepares, puts, finishes, merges int
	for _, p := range paths {
		switch {
		case strings.Contains(p, "/upload_prepare"):
			prepares++
		case strings.HasPrefix(p, "PUT /presigned/"):
			puts++
		case strings.Contains(p, "/upload_part_finish"):
			finishes++
		case strings.HasSuffix(p, "/files"):
			merges++
		}
	}
	if prepares != 1 {
		t.Fatalf("upload_prepare calls = %d", prepares)
	}
	if puts != 3 || finishes != 3 {
		t.Fatalf("parts put=%d finish=%d, want 3/3", puts, finishes)
	}
	if merges != 1 {
		t.Fatalf("merge calls = %d", merges)
	}

	// prepare must carry the three checksums.
	for _, r := range fp.Requests() {
		if strings.HasSuffix(r.Path, "/upload_prepare") {
			var body map[string]interface{}
			_ = json.Unmarshal(r.Body, &body)
			for _, k := range []string{"md5", "sha1", "md5_10m", "file_size", "file_name"} {
				if body[k] == nil || body[k] == "" {
					t.Fatalf("prepare missing %s: %v", k, body)
				}
			}
			if body["file_size"] != "6291456" {
				t.Fatalf("file_size = %v", body["file_size"])
			}
		}
	}
}

// TestUploadDedupSkipsNetwork verifies the file_info cache.
func TestUploadDedupSkipsNetwork(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)
	data := []byte("same bytes")
	ctx := context.Background()
	if _, err := b.UploadBytes(ctx, nb.SceneGroup, "G1", "x.bin", data, 4); err != nil {
		t.Fatal(err)
	}
	before := fp.Count(func(r fakeplatform.Request) bool { return strings.HasSuffix(r.Path, "/files") })
	if _, err := b.UploadBytes(ctx, nb.SceneGroup, "G1", "x.bin", data, 4); err != nil {
		t.Fatal(err)
	}
	after := fp.Count(func(r fakeplatform.Request) bool { return strings.HasSuffix(r.Path, "/files") })
	if after != before {
		t.Fatalf("second upload hit the network: %d -> %d", before, after)
	}
}

// TestSendImageUsesUpload ties segments to the upload pipeline.
func TestSendImageUsesUpload(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_IMG"))
	drain(t, b)

	img := base64.StdEncoding.EncodeToString([]byte("PNGDATA"))
	if _, err := b.SendGroup(context.Background(), "G1", message.Message{message.Image("base64://" + img)}); err != nil {
		t.Fatalf("send image: %v", err)
	}
	sent, ok := fp.WaitSend()
	if !ok {
		t.Fatal("nothing sent")
	}
	var body map[string]interface{}
	_ = json.Unmarshal(sent.Body, &body)
	if int(body["msg_type"].(float64)) != 7 {
		t.Fatalf("msg_type = %v", body["msg_type"])
	}
	media := body["media"].(map[string]interface{})
	if media["file_info"] != "FILE_INFO_DIRECT" {
		t.Fatalf("media.file_info = %v", media["file_info"])
	}
}

// TestArkSegment covers msg_type=3.
func TestArkSegment(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)
	_ = b.Feed(fakeplatform.Event("G1", "U1", "hi", "MSG_ARK"))
	drain(t, b)

	seg := nb.ArkSegment(23, []nb.ArkKV{nb.ArkTextKV("#DESC#", "desc")})
	if _, err := b.SendGroup(context.Background(), "G1", message.Message{seg}); err != nil {
		t.Fatalf("send ark: %v", err)
	}
	sent, ok := fp.WaitSend()
	if !ok {
		t.Fatal("nothing sent")
	}
	var body map[string]interface{}
	_ = json.Unmarshal(sent.Body, &body)
	if int(body["msg_type"].(float64)) != 3 {
		t.Fatalf("msg_type = %v", body["msg_type"])
	}
	ark := body["ark"].(map[string]interface{})
	if int(ark["template_id"].(float64)) != 23 {
		t.Fatalf("template_id = %v", ark["template_id"])
	}
}

// TestEmbedSegment covers the channel embed payload.
//
// The channel endpoint has no msg_type: embed is a top-level field, so the old
// "msg_type=4" expectation was wrong.
func TestEmbedSegment(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)

	resp, err := b.CallAPI(context.Background(), zeroReq("send_guild_channel_msg", map[string]interface{}{
		"guild_id": "GUILD1", "channel_id": "CH1",
		"message": message.Message{nb.EmbedSegment("标题", "提示", "字段1")},
	}))
	if err != nil {
		t.Fatalf("send embed: %v", err)
	}
	if resp.RetCode != 0 {
		t.Fatalf("retcode = %d", resp.RetCode)
	}
	sent, ok := fp.WaitSend()
	if !ok {
		t.Fatal("nothing sent")
	}
	var body map[string]interface{}
	_ = json.Unmarshal(sent.Body, &body)
	if _, has := body["msg_type"]; has {
		t.Fatalf("channel payload must not contain msg_type: %v", body)
	}
	if body["embed"].(map[string]interface{})["title"] != "标题" {
		t.Fatalf("embed = %v", body["embed"])
	}
}

// TestStreamChunks verifies cumulative content and stream_msg_id propagation.
func TestStreamChunks(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)
	_ = b.Feed(fakeplatform.C2CEvent("UO", "hi", "MSG_STREAM"))
	drain(t, b)

	ctx := context.Background()
	s, err := b.NewStream(ctx, "UO")
	if err != nil {
		t.Fatalf("NewStream: %v", err)
	}
	if err := s.Append(ctx, " second"); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := s.Finish(ctx, " third"); err != nil {
		t.Fatalf("Finish: %v", err)
	}

	var chunks []map[string]interface{}
	for _, r := range fp.Requests() {
		if strings.HasSuffix(r.Path, "/stream_messages") {
			var body map[string]interface{}
			_ = json.Unmarshal(r.Body, &body)
			chunks = append(chunks, body)
		}
	}
	if len(chunks) != 3 {
		t.Fatalf("chunks = %d, want 3", len(chunks))
	}
	if int(chunks[0]["index"].(float64)) != 0 || int(chunks[2]["index"].(float64)) != 2 {
		t.Fatalf("bad index sequence: %v", chunks)
	}
	if int(chunks[0]["input_state"].(float64)) != 1 {
		t.Fatalf("first chunk state = %v", chunks[0]["input_state"])
	}
	if int(chunks[2]["input_state"].(float64)) != 10 {
		t.Fatalf("last chunk state = %v", chunks[2]["input_state"])
	}
	if chunks[2]["content_raw"] != " second third" {
		t.Fatalf("cumulative content = %q", chunks[2]["content_raw"])
	}
	if chunks[0]["stream_msg_id"] != nil {
		t.Fatalf("first chunk must not carry stream_msg_id")
	}
	if chunks[1]["stream_msg_id"] != "stream_fake_1" || chunks[2]["stream_msg_id"] != "stream_fake_1" {
		t.Fatalf("stream_msg_id not propagated: %v", chunks)
	}
	if chunks[0]["msg_id"] != "MSG_STREAM" {
		t.Fatalf("passive credential not used: %v", chunks[0]["msg_id"])
	}
}

// zeroReq builds a raw OneBot action for low-level assertions.
func zeroReq(action string, params map[string]interface{}) zero.APIRequest {
	return zero.APIRequest{Action: action, Params: zero.Params(params)}
}

// 线上实测 upload_prepare 的 index 是 1 起始：单分片 index=1、block_size=整个文件。
// 旧代码用 index*block_size 切 data 会跳过全部分片，合并时平台报 40093006。
func TestChunkedUploadSingleOneBasedPart(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	fp.BlockParts = 1
	fp.OneBasedParts = true
	b := newBot(t, fp)

	data := make([]byte, 6<<20)
	for i := range data {
		data[i] = byte(i % 251)
	}
	fi, err := b.UploadBytes(context.Background(), nb.SceneGroup, "G_ONE_PART", "big.png", data, 1)
	if err != nil {
		t.Fatalf("UploadBytes: %v", err)
	}
	if fi != "FILE_INFO_CHUNKED" {
		t.Fatalf("file_info = %q", fi)
	}
	var puts, finishes int
	var finishIndexes []int
	for _, r := range fp.Requests() {
		switch {
		case r.Method == "PUT" && strings.Contains(r.Path, "/presigned/"):
			puts++
		case strings.HasSuffix(r.Path, "/upload_part_finish"):
			finishes++
			var body struct {
				PartIndex int    `json:"part_index"`
				BlockSize string `json:"block_size"`
			}
			_ = json.Unmarshal(r.Body, &body)
			finishIndexes = append(finishIndexes, body.PartIndex)
			if body.BlockSize != "6291456" {
				t.Fatalf("finish block_size = %q, want 6291456", body.BlockSize)
			}
		}
	}
	if puts != 1 || finishes != 1 {
		t.Fatalf("one-based single part: puts=%d finishes=%d, want 1/1", puts, finishes)
	}
	if len(finishIndexes) != 1 || finishIndexes[0] != 1 {
		t.Fatalf("finish part_index = %v, want [1] (server index preserved)", finishIndexes)
	}
}

// 多分片 1 起始（1..3）也必须每片都上传、按原始 index 回报并成功合并。
func TestChunkedUploadMultipleOneBasedParts(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	fp.BlockParts = 3
	fp.OneBasedParts = true
	b := newBot(t, fp)

	data := make([]byte, 6<<20)
	for i := range data {
		data[i] = byte(i % 251)
	}
	if _, err := b.UploadBytes(context.Background(), nb.SceneGroup, "G_THREE_PARTS", "big.bin", data, 4); err != nil {
		t.Fatalf("UploadBytes: %v", err)
	}
	var puts, finishes int
	var indexes []int
	for _, r := range fp.Requests() {
		switch {
		case r.Method == "PUT" && strings.Contains(r.Path, "/presigned/"):
			puts++
		case strings.HasSuffix(r.Path, "/upload_part_finish"):
			finishes++
			var body struct {
				PartIndex int `json:"part_index"`
			}
			_ = json.Unmarshal(r.Body, &body)
			indexes = append(indexes, body.PartIndex)
		}
	}
	if puts != 3 || finishes != 3 {
		t.Fatalf("puts=%d finishes=%d, want 3/3", puts, finishes)
	}
	want := []int{1, 2, 3}
	if len(indexes) != 3 || indexes[0] != want[0] || indexes[1] != want[1] || indexes[2] != want[2] {
		t.Fatalf("finish indexes = %v, want %v", indexes, want)
	}
}

// file_info 缓存必须按 scene 隔离：群上传的 file_info 不能复用到单聊。
func TestUploadCacheIsSceneScoped(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)
	data := []byte("same image bytes for both scenes")
	ctx := context.Background()
	fiGroup, err := b.UploadBytes(ctx, nb.SceneGroup, "G1", "x.png", data, 1)
	if err != nil {
		t.Fatalf("group upload: %v", err)
	}
	fiC2C, err := b.UploadBytes(ctx, nb.SceneC2C, "U1", "x.png", data, 1)
	if err != nil {
		t.Fatalf("c2c upload: %v", err)
	}
	if fiGroup != "FILE_INFO_DIRECT" || fiC2C != "FILE_INFO_DIRECT_C2C" {
		t.Fatalf("unexpected file_info group=%q c2c=%q", fiGroup, fiC2C)
	}
	var groupUploads, userUploads int
	for _, r := range fp.Requests() {
		if !strings.HasSuffix(r.Path, "/files") {
			continue
		}
		switch {
		case strings.Contains(r.Path, "/v2/groups/"):
			groupUploads++
		case strings.Contains(r.Path, "/v2/users/"):
			userUploads++
		}
	}
	if groupUploads != 1 || userUploads != 1 {
		t.Fatalf("uploads group=%d user=%d, want 1/1 (cache must not cross scenes)", groupUploads, userUploads)
	}
}

// 同一场景、同一份字节但 fileType 不同（图片/文件）也不能共用 file_info。
func TestUploadCacheIsFileTypeScoped(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)
	data := []byte("same bytes different file_type")
	ctx := context.Background()
	if _, err := b.UploadBytes(ctx, nb.SceneGroup, "G1", "same.bin", data, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := b.UploadBytes(ctx, nb.SceneGroup, "G1", "same.bin", data, 4); err != nil {
		t.Fatal(err)
	}
	n := fp.Count(func(r fakeplatform.Request) bool { return strings.HasSuffix(r.Path, "/files") })
	if n != 2 {
		t.Fatalf("upload calls = %d, want 2 (different file_type must not hit cache)", n)
	}
}

// 标准 SILK v3（#!SILK_V3）自动补腾讯头 0x02；已有腾讯头不能重复加。
func TestUploadNormalizesStandardSilkHeader(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)
	plain := []byte("#!SILK_V3" + "payload-plain")
	tencent := append([]byte{0x02}, []byte("#!SILK_V3"+"payload-tencent")...)
	if _, err := b.UploadBytes(context.Background(), nb.SceneGroup, "G1", "a.silk", plain, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := b.UploadBytes(context.Background(), nb.SceneGroup, "G1", "b.silk", tencent, 3); err != nil {
		t.Fatal(err)
	}
	var decoded [][]byte
	for _, r := range fp.Requests() {
		if !strings.HasSuffix(r.Path, "/files") {
			continue
		}
		var body struct {
			FileData string `json:"file_data"`
		}
		_ = json.Unmarshal(r.Body, &body)
		raw, err := base64.StdEncoding.DecodeString(body.FileData)
		if err != nil {
			t.Fatal(err)
		}
		decoded = append(decoded, raw)
	}
	if len(decoded) != 2 {
		t.Fatalf("upload requests = %d, want 2", len(decoded))
	}
	wantPlain := append([]byte{0x02}, plain...)
	if string(decoded[0]) != string(wantPlain) {
		t.Fatalf("plain silk upload bytes = %x, want %x", decoded[0], wantPlain)
	}
	if string(decoded[1]) != string(tencent) {
		t.Fatalf("tencent silk was modified: %x, want %x", decoded[1], tencent)
	}
	// 非语音 file_type 不改写文件头。
	fp2 := fakeplatform.New()
	defer fp2.Close()
	b2 := newBot(t, fp2)
	if _, err := b2.UploadBytes(context.Background(), nb.SceneGroup, "G1", "a.txt", plain, 4); err != nil {
		t.Fatal(err)
	}
	for _, r := range fp2.Requests() {
		if !strings.HasSuffix(r.Path, "/files") {
			continue
		}
		var body struct {
			FileData string `json:"file_data"`
		}
		_ = json.Unmarshal(r.Body, &body)
		raw, _ := base64.StdEncoding.DecodeString(body.FileData)
		if string(raw) != string(plain) {
			t.Fatalf("file_type=4 silk-like bytes were modified: %x", raw)
		}
	}
}

// message.File(file, "展示名") 的上传 file_name 应使用指定展示名而不是本地 basename。
func TestFileSegmentDisplayNameHonored(t *testing.T) {
	fp := fakeplatform.New()
	defer fp.Close()
	b := newBot(t, fp)
	dir := t.TempDir()
	path := filepath.Join(dir, "local-name.txt")
	if err := os.WriteFile(path, []byte("file body"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = b.Feed(fakeplatform.Event("G_NAME", "U1", "hi", "MSG_NAME"))
	drain(t, b)
	ref := "file:///" + filepath.ToSlash(path)
	if _, err := b.SendGroup(context.Background(), "G_NAME", message.Message{message.File(ref, "展示名称.txt")}); err != nil {
		t.Fatalf("send file: %v", err)
	}
	var gotName string
	for _, r := range fp.Requests() {
		if strings.HasSuffix(r.Path, "/files") {
			var body struct {
				FileName string `json:"file_name"`
			}
			_ = json.Unmarshal(r.Body, &body)
			gotName = body.FileName
		}
	}
	if gotName != "展示名称.txt" {
		t.Fatalf("uploaded file_name = %q, want 展示名称.txt", gotName)
	}
}
