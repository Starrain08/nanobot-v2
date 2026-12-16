//go:build live

package shindan

// 完全照上游 AnimeAPI/shindanmaker 的原始流程跑一次，用来对照"原版怎么请求"。
// 原版逻辑：
//  1) GET 页面，从 Set-Cookie 里取 _session，从 #shindanForm/input 取 token；
//  2) POST 同一 URL，multipart 字段 _token / user_input_value_1=名字+日期种子 /
//     randname=名無しのR / type=name；
//  3) 用 xpath 解析 //*[@id="shindanResult"]。

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	xpath "github.com/antchfx/htmlquery"
)

const upstreamUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/96.0.4664.110 Safari/537.36"

// upstreamShindan 是 AnimeAPI 原始实现的等价复刻（只把 url 参数换成完整地址）。
func upstreamShindan(t *testing.T, url string, name string) (string, error) {
	now := time.Now()
	seed := fmt.Sprintf("%d%d%d", now.Year(), now.Month(), now.Day())
	name += seed

	// 1) 取 cookie + token
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("User-Agent", upstreamUA)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	setCookies := resp.Header.Values("Set-Cookie")
	t.Logf("步骤1 GET: status=%d set-cookie=%d 条", resp.StatusCode, len(setCookies))
	if len(setCookies) == 0 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return "", fmt.Errorf("刷新 cookie 时发生错误（status=%d, len=%d, title=%s）",
			resp.StatusCode, len(body), pageTitle(body))
	}
	cookie := setCookies[len(setCookies)-1]
	if !strings.Contains(cookie, "_session") {
		resp.Body.Close()
		return "", fmt.Errorf("刷新 cookie 时发生错误（Set-Cookie 里没有 _session：%s）", cookie)
	}
	defer resp.Body.Close()

	doc, err := xpath.Parse(resp.Body)
	if err != nil {
		return "", err
	}
	list := xpath.Find(doc, `//*[@id="shindanForm"]/input`)
	if len(list) == 0 {
		return "", fmt.Errorf("刷新 token 时发生错误（页面里没有 #shindanForm/input）")
	}
	token := list[0].Attr[2].Val
	t.Logf("步骤1 成功: cookie=%.20s… token=%q", cookie, token)

	// 2) 提交
	payload := &bytes.Buffer{}
	w := multipart.NewWriter(payload)
	_ = w.WriteField("_token", token)
	_ = w.WriteField("user_input_value_1", name)
	_ = w.WriteField("randname", "名無しのR")
	_ = w.WriteField("type", "name")
	_ = w.Close()

	req2, _ := http.NewRequest("POST", url, payload)
	req2.Header.Add("Cookie", cookie)
	req2.Header.Set("User-Agent", upstreamUA)
	req2.Header.Set("Content-Type", w.FormDataContentType())
	resp2, err := (&http.Client{Timeout: 20 * time.Second}).Do(req2)
	if err != nil {
		return "", err
	}
	defer resp2.Body.Close()
	t.Logf("步骤2 POST: status=%d", resp2.StatusCode)

	// 3) 解析结果
	doc2, err := xpath.Parse(resp2.Body)
	if err != nil {
		return "", err
	}
	nodes := xpath.Find(doc2, `//*[@id="shindanResult"]`)
	if len(nodes) == 0 {
		return "", fmt.Errorf("无法查找到结果（status=%d）", resp2.StatusCode)
	}
	var out []string
	for child := nodes[0].FirstChild; child != nil; child = child.NextSibling {
		txt := xpath.InnerText(child)
		if txt != "" {
			out = append(out, txt)
		}
	}
	return strings.ReplaceAll(strings.Join(out, ""), seed, ""), nil
}

func pageTitle(body []byte) string {
	doc, err := xpath.Parse(bytes.NewReader(body))
	if err != nil {
		return "(parse fail)"
	}
	if n := xpath.FindOne(doc, "//title"); n != nil {
		return xpath.InnerText(n)
	}
	return "(no title)"
}

// TestUpstreamFlow 用原版方式请求，观察现在会发生什么。
func TestUpstreamFlow(t *testing.T) {
	got, err := upstreamShindan(t, "https://shindanmaker.com/162207", "测试用户")
	if err != nil {
		t.Logf("原版流程结果：失败 → %v", err)
		return
	}
	t.Logf("原版流程结果：成功 → %s", got)
}

// TestOurFlow 用当前插件的流程请求同一个名字，作为对照。
func TestOurFlow(t *testing.T) {
	c := New(Config{})
	ctx := t.Context()
	res, err := c.shindan(ctx, 162207, "测试用户")
	if err != nil {
		t.Fatalf("当前插件失败: %v", err)
	}
	t.Logf("当前插件结果：%s（图片 %d 张）", res.Text, len(res.Images))
}
