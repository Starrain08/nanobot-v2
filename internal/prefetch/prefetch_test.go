package prefetch

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestFetchRacesMirrors: 只要有一个镜像可用就应该成功落盘。
func TestFetchRacesMirrors(t *testing.T) {
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("font-bytes"))
	}))
	defer good.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer bad.Close()

	old := mirrors
	mirrors = []string{bad.URL + "/", good.URL + "/"}
	defer func() { mirrors = old }()

	dst := filepath.Join(t.TempDir(), "Font", "x.ttf")
	if err := fetch("Font/x.ttf", dst); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "font-bytes" {
		t.Fatalf("content = %q", got)
	}
	// 临时文件不应残留
	if _, err := os.Stat(dst + ".part"); err == nil {
		t.Fatal(".part 残留")
	}
}

// TestFetchAllMirrorsFail: 全部失败时返回错误且不落盘。
func TestFetchAllMirrorsFail(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer bad.Close()

	old := mirrors
	mirrors = []string{bad.URL + "/", bad.URL + "/"}
	defer func() { mirrors = old }()

	dst := filepath.Join(t.TempDir(), "Font", "y.ttf")
	if err := fetch("Font/y.ttf", dst); err == nil {
		t.Fatal("应当返回错误")
	}
	if _, err := os.Stat(dst); err == nil {
		t.Fatal("失败时不应落盘")
	}
}

// TestStartSkipsExisting: 已存在的文件不重复下载。
func TestStartSkipsExisting(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "Font", "done.ttf")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
	}))
	defer srv.Close()
	old := mirrors
	mirrors = []string{srv.URL + "/"}
	defer func() { mirrors = old }()

	Start(dir, "Font/done.ttf")
	time.Sleep(200 * time.Millisecond)
	if hit {
		t.Fatal("已存在的文件不应再请求")
	}
}
