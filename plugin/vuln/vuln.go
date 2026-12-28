// Package vuln 漏洞查询：CVE 详情与依赖漏洞。
//
// 数据源：cve.now、NVD CVE API 2.0、CVETodo、OSV.dev。
// 四个源并发查询，任何一个限速/失败只做降级标注，不影响其余结果。
package vuln

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	nb "github.com/FloatTech/NanoBot/v2/internal"
	_ "github.com/FloatTech/NanoBot/v2/plugin/prio"
	ctrl "github.com/FloatTech/zbpctrl"
	"github.com/FloatTech/zbputils/control"
	"github.com/FloatTech/zbputils/ctxext"
	zero "github.com/wdvxdr1123/ZeroBot"
	"github.com/wdvxdr1123/ZeroBot/message"
)

var (
	idRE  = regexp.MustCompile(`^(CVE-\d{4}-\d{4,}|GHSA-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4}|OSV-\d{4}-\d+)$`)
	pkgRE = regexp.MustCompile(`^(npm|pypi|go|maven|crates\.io|nuget|rubygems|packagist|hex)[/:\s]+([^\s@]+)(?:@([^\s]+))?$`)
)

func init() {
	loadKeys()
	en := control.AutoRegister(&ctrl.Options[*zero.Ctx]{
		DisableOnDefault: false,
		Brief:            "漏洞查询",
		Help: "- 漏洞 CVE-2021-44228\n" +
			"- 漏洞设置 查看 / 漏洞设置 设置 <nvd|cvenow|cvetodo|contrast> <key>（群管/超管）\n" +
			"- 漏洞查询 CVE-2021-44228\n" +
			"- 漏洞搜索 log4j\n" +
			"- 依赖漏洞 npm lodash 4.17.20\n" +
			"- 漏洞 npm/lodash@4.17.20\n" +
			"数据源：cve.now / NVD / CVETodo / OSV.dev / ContrastAPI / MITRE；可用 漏洞设置 配置 NVD/cve.now/CVETodo/ContrastAPI 的 key。",
		PublicDataFolder: "Vuln",
	}).ApplySingle(ctxext.DefaultSingle)

	// key 设置：只能群管理员/群主/超管。
	en.On("message", keyCmdRule).SetBlock(true).Handle(handleKeyCommand)

	en.On("message", vulnRule).SetBlock(true).Handle(func(ctx *zero.Ctx) {
		cmd, arg := parseVulnCommand(ctx)
		if cmd == "" {
			return
		}
		go func() {
			out := runQuery(cmd, arg)
			segs := []message.Segment{nb.MarkdownText(out)}
			id := strings.ToUpper(strings.TrimSpace(arg))
			if cmd == "id" || idRE.MatchString(id) {
				if v, ok := pkgCache.Load(id); ok && len(v.([]AffectedPackage)) > 0 {
					segs = append(segs, nb.KeyboardSegment(pkgKeyboard(id)))
				}
			}
			ctx.SendChain(segs...)
		}()
	})

	// 「查看依赖项」按钮回调：用 event_id 被动回复依赖项列表。
	en.OnNotice().SetBlock(false).Handle(func(ctx *zero.Ctx) {
		if ctx.Event.NoticeType != "interaction" {
			return
		}
		bot, ok := nb.BotOf(ctx.Event.SelfID)
		if !ok {
			return
		}
		hit, ok := nb.InteractionOf(ctx)
		if !ok {
			hit, ok = bot.LastInteraction(ctx.Event.GroupID)
		}
		if !ok || !strings.HasPrefix(hit.Data, "vuln:pkgs:") {
			return
		}
		id := strings.ToUpper(strings.TrimPrefix(hit.Data, "vuln:pkgs:"))
		var pkgs []AffectedPackage
		if v, ok := pkgCache.Load(id); ok {
			pkgs = v.([]AffectedPackage)
		} else {
			c, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			f, err := fetchCVENow(c, id)
			cancel()
			if err == nil {
				pkgs = f.Packages
			}
		}
		md := packagesMarkdown(id, pkgs)
		if hit.EventID == "" {
			ctx.SendChain(nb.MarkdownText(md))
			return
		}
		ctx.SendGroupMessage(ctx.Event.GroupID, []message.Segment{
			nb.EventReplySegment(hit.EventID), nb.MarkdownText(md),
		})
	})
}

var pkgCache sync.Map // CVE id -> []AffectedPackage

func pkgKeyboard(id string) nb.Keyboard {
	return nb.Keyboard{Content: &nb.KeyboardContent{Rows: []nb.Row{{Buttons: []nb.Button{{
		ID:         "vuln_pkgs_" + id,
		RenderData: &nb.RenderData{Label: "查看依赖项", VisitedLabel: "查看依赖项", Style: 1},
		Action: &nb.Action{
			Type: 1, Data: "vuln:pkgs:" + id,
			Permission:    &nb.Permission{Type: 2},
			UnsupportTips: "当前客户端不支持该按钮",
		},
	}}}}}}
}

func packagesMarkdown(id string, pkgs []AffectedPackage) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## %s 影响的依赖项\n\n", id)
	if len(pkgs) == 0 {
		b.WriteString("该 CVE 没有登记具体的包依赖项，可查看详情页确认受影响的软件范围。\n")
		fmt.Fprintf(&b, "\n详情：https://cve.now/%s", id)
		return b.String()
	}
	// 同一包的多段受影响区间合并成一条。
	type key struct{ eco, name string }
	var order []key
	ranges := map[key][]string{}
	for _, p := range pkgs {
		k := key{p.Ecosystem, p.Name}
		if _, ok := ranges[k]; !ok {
			order = append(order, k)
		}
		if p.Range != "" {
			ranges[k] = append(ranges[k], p.Range)
		}
	}
	fmt.Fprintf(&b, "共 **%d** 项：\n\n", len(order))
	for i, k := range order {
		if i >= 15 {
			fmt.Fprintf(&b, "…另有 **%d** 项，见 https://cve.now/%s\n", len(order)-15, id)
			break
		}
		fmt.Fprintf(&b, "%d. **%s / %s**\n", i+1, k.eco, k.name)
		if rs := uniq(ranges[k]); len(rs) > 0 {
			fmt.Fprintf(&b, "   - 受影响：%s\n", strings.Join(rs, "，"))
		}
	}
	fmt.Fprintf(&b, "\n来源：cve.now")
	return b.String()
}

func firstText(ctx *zero.Ctx) string {
	for _, seg := range ctx.Event.Message {
		if seg.Type == "text" {
			return strings.TrimSpace(seg.Data["text"])
		}
	}
	return ""
}

// adminOnly：群管理员/群主，或超管；私聊普通用户不通过。
func adminOnly(ctx *zero.Ctx) bool {
	if zero.SuperUserPermission(ctx) {
		return true
	}
	if ctx.Event.GroupID == 0 {
		return false
	}
	role := ctx.GetGroupMemberInfo(ctx.Event.GroupID, ctx.Event.UserID, false).Get("role").Str
	return role == "owner" || role == "admin"
}

func keyCmdRule(ctx *zero.Ctx) bool {
	t := firstText(ctx)
	if !strings.HasPrefix(t, "漏洞设置") {
		return false
	}
	rest := strings.TrimPrefix(t, "漏洞设置")
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return r == ' ' || r == '\t' || r == '\u3000' || r == ':' || r == '：'
}

func handleKeyCommand(ctx *zero.Ctx) {
	if !adminOnly(ctx) {
		ctx.SendChain(message.Text("漏洞设置仅群管理员/群主/超管可用。"))
		return
	}
	rest := strings.TrimSpace(strings.TrimPrefix(firstText(ctx), "漏洞设置"))
	rest = strings.TrimLeft(rest, " :：\t\u3000")
	if rest == "" || rest == "查看" {
		ctx.SendChain(message.Text(keyStatus()))
		return
	}
	f := strings.Fields(rest)
	switch f[0] {
	case "设置", "set":
		if len(f) < 3 {
			ctx.SendChain(message.Text("用法：漏洞设置 设置 <nvd|cvenow|cvetodo|contrast> <key>"))
			return
		}
		src := normalizeSource(f[1])
		if src == "" {
			ctx.SendChain(message.Text("未知数据源：" + f[1] + "（可用 nvd / cvenow / cvetodo / contrast）"))
			return
		}
		key := strings.TrimSpace(strings.TrimPrefix(rest, f[0]))
		key = strings.TrimSpace(strings.TrimPrefix(key, f[1]))
		setKey(src, key)
		ctx.SendChain(message.Text("已设置 " + src + " 的 API key：" + maskKey(key) + "\n（写入 data/Vuln/keys.json，立即生效）"))
	case "清除", "删除", "clear":
		if len(f) < 2 {
			ctx.SendChain(message.Text("用法：漏洞设置 清除 <nvd|cvenow|cvetodo>"))
			return
		}
		src := normalizeSource(f[1])
		if src == "" {
			ctx.SendChain(message.Text("未知数据源：" + f[1]))
			return
		}
		setKey(src, "")
		ctx.SendChain(message.Text("已清除 " + src + " 的 API key（环境变量仍可能生效）"))
	default:
		ctx.SendChain(message.Text("用法：漏洞设置 查看 / 漏洞设置 设置 <源> <key> / 漏洞设置 清除 <源>"))
	}
}

func vulnRule(ctx *zero.Ctx) bool {
	cmd, arg := parseVulnCommand(ctx)
	return cmd != "" && arg != ""
}

func parseVulnCommand(ctx *zero.Ctx) (cmd, arg string) {
	var first string
	for _, seg := range ctx.Event.Message {
		if seg.Type == "text" {
			first = strings.TrimSpace(seg.Data["text"])
			break
		}
	}
	if first == "" {
		return "", ""
	}
	// 整条消息就是一个漏洞 ID（CVE-xxxx-xxxx / GHSA / OSV）。
	if idRE.MatchString(strings.ToUpper(first)) {
		return "id", first
	}
	// 命令词后面必须是空格或冒号，避免"漏洞太多了"这类正常聊天误触发。
	for _, p := range []string{"漏洞查询", "漏洞搜索", "依赖漏洞", "漏洞", "cve", "CVE"} {
		if !strings.HasPrefix(first, p) {
			continue
		}
		rest := first[len(p):]
		if rest == "" {
			continue
		}
		r, _ := utf8.DecodeRuneInString(rest)
		if r != ' ' && r != '\t' && r != '\u3000' && r != ':' && r != '：' {
			continue
		}
		rest = strings.TrimLeft(rest, " \t\u3000:：")
		if rest == "" {
			continue
		}
		if p == "CVE" {
			p = "cve"
		}
		return p, rest
	}
	return "", ""
}

func runQuery(cmd, arg string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	lower := strings.ToLower(arg)
	switch cmd {
	case "依赖漏洞":
		return lookupPackage(ctx, arg)
	case "漏洞搜索":
		return searchCVE(ctx, arg)
	}
	if cmd == "id" || idRE.MatchString(strings.ToUpper(arg)) {
		return lookupCVE(ctx, strings.ToUpper(arg))
	}
	if strings.HasPrefix(lower, "npm/") || strings.HasPrefix(lower, "pypi/") || strings.HasPrefix(lower, "go/") ||
		strings.HasPrefix(lower, "maven/") || strings.HasPrefix(lower, "crates.io/") || strings.HasPrefix(lower, "nuget/") ||
		strings.HasPrefix(lower, "rubygems/") || strings.HasPrefix(lower, "packagist/") || strings.HasPrefix(lower, "hex/") {
		return lookupPackage(ctx, arg)
	}
	return searchCVE(ctx, arg)
}

func lookupCVE(ctx context.Context, id string) string {
	type result struct {
		f   *Finding
		err error
		src string
	}
	ch := make(chan result, 6)
	var wg sync.WaitGroup
	run := func(src string, fn func() (*Finding, error), lim *limiter) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if wait, ok := lim.allow(); !ok {
				ch <- result{err: fmt.Errorf("%s 限速，约 %s 后可用", src, wait.Round(time.Second)), src: src}
				return
			}
			f, err := fn()
			if le, ok := err.(*limitError); ok {
				lim.penalize(le.wait)
			}
			ch <- result{f: f, err: err, src: src}
		}()
	}
	run("cve.now", func() (*Finding, error) { return fetchCVENow(ctx, id) }, cveNowLimiter)
	run("NVD", func() (*Finding, error) { return fetchNVD(ctx, id) }, nvdLimiter)
	run("CVETodo", func() (*Finding, error) { return fetchCVETodo(ctx, id) }, todoLimiter)
	run("ContrastAPI", func() (*Finding, error) { return fetchContrast(ctx, id) }, contrastLimiter)
	run("MITRE", func() (*Finding, error) { return fetchMITRE(ctx, id) }, mitreLimiter)
	run("OSV", func() (*Finding, error) {
		v, err := fetchOSVByID(ctx, id)
		if err != nil {
			return nil, err
		}
		f := &Finding{Source: "OSV", ID: v.ID, Summary: v.Summary, Modified: v.Modified,
			URL: "https://osv.dev/vulnerability/" + v.ID}
		if f.Summary == "" {
			f.Summary = firstLine(v.Details)
		}
		return f, nil
	}, osvLimiter)
	wg.Wait()
	close(ch)

	var got []*Finding
	var notes []string
	for r := range ch {
		switch {
		case r.err == nil && r.f != nil:
			got = append(got, r.f)
		case r.err != nil:
			if strings.Contains(r.err.Error(), "限速") {
				notes = append(notes, r.src+" 限速")
			} else {
				notes = append(notes, r.src+" 无结果")
			}
		}
	}
	if len(got) == 0 {
		if len(notes) > 0 {
			return fmt.Sprintf("漏洞 %s：查询失败（%s）", id, strings.Join(notes, "；"))
		}
		return fmt.Sprintf("漏洞 %s：没有找到记录", id)
	}
	merged := mergeFindings(got)
	// EPSS 兜底：ContrastAPI/CVETodo 被限速或没给分时，直接查 FIRST EPSS。
	if merged.EPSS == 0 {
		if wait, ok := epssLimiter.allow(); ok {
			epssCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			if v, err := fetchEPSS(epssCtx, id); err == nil {
				merged.EPSS = v
			}
			cancel()
		} else {
			_ = wait
		}
	}
	pkgCache.Store(strings.ToUpper(id), merged.Packages)
	if len(notes) > 0 {
		merged.Source += "（" + strings.Join(notes, "，") + "）"
	}
	return formatCVE(merged)
}

func mergeFindings(list []*Finding) *Finding {
	out := &Finding{ID: list[0].ID}
	// 优先 cve.now 的标题/摘要
	for _, f := range list {
		if f.Source == "cve.now" {
			out.Title, out.Summary = f.Title, f.Summary
			out.Affected, out.Fixed, out.CWE = f.Affected, f.Fixed, f.CWE
			out.Published, out.Modified = f.Published, f.Modified
			out.URL = f.URL
		}
	}
	if out.Summary == "" {
		for _, f := range list {
			if f.Summary != "" {
				out.Summary = f.Summary
				break
			}
		}
	}
	// 具体描述取最完整的一份（cve.now 的 originalDescription 通常最全）。
	for _, f := range list {
		if len([]rune(f.Description)) > len([]rune(out.Description)) {
			out.Description = f.Description
		}
	}
	for _, f := range list {
		if f.Score > out.Score {
			out.Score, out.Vector = f.Score, f.Vector
		}
		if f.KEV && !out.KEV {
			out.KEV, out.KEVAdded, out.KEVDue = true, f.KEVAdded, f.KEVDue
		}
		if f.EPSS > out.EPSS {
			out.EPSS = f.EPSS
		}
		if out.Published == "" {
			out.Published = f.Published
		}
		if out.Modified == "" {
			out.Modified = f.Modified
		}
		if out.URL == "" {
			out.URL = f.URL
		}
		if len(out.CWE) == 0 {
			out.CWE = f.CWE
		}
		if out.Description == "" {
			out.Description = f.Description
		}
		if len(out.Packages) == 0 {
			out.Packages = f.Packages
		}
		if len(out.Fixed) == 0 {
			out.Fixed = f.Fixed
		}
		if len(out.Affected) == 0 {
			out.Affected = f.Affected
		}
	}
	out.Severity = severityOf(out.Score, "")
	for _, f := range list {
		if f.Score == out.Score && f.Severity != "" && f.Severity != "UNKNOWN" {
			out.Severity = f.Severity
			break
		}
	}
	seen := map[string]bool{}
	for _, f := range list {
		if !seen[f.Source] {
			seen[f.Source] = true
			if out.Source != "" {
				out.Source += " / "
			}
			out.Source += f.Source
		}
	}
	return out
}

func formatCVE(f *Finding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## %s\n\n", f.ID)
	if f.Title != "" {
		fmt.Fprintf(&b, "**%s**\n\n", f.Title)
	}
	if f.Severity != "" && f.Severity != "UNKNOWN" {
		fmt.Fprintf(&b, "- **严重性**：%s", f.Severity)
		if f.Score > 0 {
			fmt.Fprintf(&b, " %.1f", f.Score)
		}
		if f.Vector != "" {
			fmt.Fprintf(&b, "  `%s`", f.Vector)
		}
		b.WriteString("\n")
	}
	if f.Published != "" {
		fmt.Fprintf(&b, "- **发布**：%s", shortTime(f.Published))
		if f.Modified != "" {
			fmt.Fprintf(&b, "　**更新**：%s", shortTime(f.Modified))
		}
		b.WriteString("\n")
	}
	flags := make([]string, 0, 3)
	if f.KEV {
		s := "CISA KEV 已知在野利用"
		if f.KEVAdded != "" {
			s += "（" + shortTime(f.KEVAdded) + "）"
		}
		if f.KEVDue != "" {
			s += "，截止 " + shortTime(f.KEVDue)
		}
		flags = append(flags, s)
	}
	if f.EPSS > 0 {
		flags = append(flags, fmt.Sprintf("EPSS %.1f%%", f.EPSS*100))
	}
	if len(flags) > 0 {
		fmt.Fprintf(&b, "- **利用**：%s\n", strings.Join(flags, "；"))
	}
	if len(f.CWE) > 0 {
		fmt.Fprintf(&b, "- **CWE**：%s\n", strings.Join(uniq(f.CWE), ", "))
	}
	if len(f.Affected) > 0 {
		fmt.Fprintf(&b, "- **影响**：%s\n", truncateList(f.Affected, 4))
	}
	if len(f.Fixed) > 0 {
		fmt.Fprintf(&b, "- **修复**：%s\n", strings.Join(uniq(f.Fixed), " / "))
	}
	if f.Summary != "" {
		fmt.Fprintf(&b, "- **摘要**：%s\n", truncate(f.Summary, 300))
	}
	if f.Description != "" && f.Description != f.Summary {
		fmt.Fprintf(&b, "- **漏洞描述**：%s\n", truncate(f.Description, 600))
	}
	fmt.Fprintf(&b, "- **来源**：%s\n", f.Source)
	if f.URL != "" {
		fmt.Fprintf(&b, "\n[详情](%s)", f.URL)
	}
	return strings.TrimRight(b.String(), "\n")
}

func lookupPackage(ctx context.Context, arg string) string {
	eco, name, ver := parsePackage(arg)
	if eco == "" {
		return "用法：依赖漏洞 <生态> <包名> [版本]\n生态：npm / pypi / go / maven / crates.io / nuget / rubygems / packagist / hex"
	}
	if wait, ok := osvLimiter.allow(); !ok {
		return fmt.Sprintf("OSV 限速，约 %s 后再试", wait.Round(time.Second))
	}
	vulns, err := queryOSV(ctx, eco, name, ver)
	if le, ok := err.(*limitError); ok {
		osvLimiter.penalize(le.wait)
		return "OSV 限速（429），请稍后再试"
	}
	if err != nil {
		return "OSV 查询失败：" + err.Error()
	}
	title := fmt.Sprintf("依赖漏洞 %s/%s", eco, name)
	if ver != "" {
		title += "@" + ver
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## %s\n\n", title)
	if len(vulns) == 0 {
		b.WriteString("未发现已知漏洞（OSV.dev）。\n\n> 只覆盖 OSV 收录的生态与版本范围，不代表绝对安全。")
		return b.String()
	}
	fmt.Fprintf(&b, "共 **%d** 条：\n\n", len(vulns))
	for i, v := range vulns {
		if i >= 8 {
			fmt.Fprintf(&b, "…另有 **%d** 条，见 https://osv.dev/list?q=%s\n", len(vulns)-8, name)
			break
		}
		sev := osvSeverity(v)
		fmt.Fprintf(&b, "%d. **%s**", i+1, v.ID)
		if sev != "" {
			fmt.Fprintf(&b, " `%s`", sev)
		}
		if v.Summary != "" {
			fmt.Fprintf(&b, " %s", truncate(v.Summary, 120))
		}
		b.WriteString("\n")
		if fx := osvFixed(v); len(fx) > 0 {
			fmt.Fprintf(&b, "   - 修复：%s\n", strings.Join(fx, " / "))
		}
	}
	b.WriteString("\n来源：OSV.dev")
	return b.String()
}

func parsePackage(arg string) (eco, name, ver string) {
	arg = strings.TrimSpace(arg)
	if m := pkgRE.FindStringSubmatch(arg); m != nil {
		return m[1], m[2], m[3]
	}
	f := strings.Fields(arg)
	if len(f) >= 2 {
		e := strings.ToLower(f[0])
		switch e {
		case "npm", "pypi", "go", "maven", "crates.io", "nuget", "rubygems", "packagist", "hex":
			v := ""
			if len(f) >= 3 {
				v = f[2]
			}
			return e, f[1], v
		}
	}
	return "", "", ""
}

func osvSeverity(v osvVuln) string {
	if v.DatabaseSpecific.Severity != "" {
		return strings.ToUpper(v.DatabaseSpecific.Severity)
	}
	return ""
}

func osvFixed(v osvVuln) []string {
	var out []string
	for _, a := range v.Affected {
		for _, r := range a.Ranges {
			for _, ev := range r.Events {
				if f := ev["fixed"]; f != "" {
					out = append(out, f)
				}
			}
		}
	}
	return uniq(out)
}

func searchCVE(ctx context.Context, q string) string {
	if wait, ok := cveNowLimiter.allow(); !ok {
		return fmt.Sprintf("cve.now 搜索限速，约 %s 后再试", wait.Round(time.Second))
	}
	var out struct {
		Items []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			URL   string `json:"url"`
		} `json:"items"`
	}
	url := "https://cve.now/api/v1/search?q=" + urlQueryEscape(q) + "&limit=6"
	if err := getJSON(ctx, url, nil, &out); err != nil {
		if le, ok := err.(*limitError); ok {
			cveNowLimiter.penalize(le.wait)
			return "cve.now 搜索限速（429），请稍后再试"
		}
		return "搜索失败：" + err.Error()
	}
	if len(out.Items) == 0 {
		return "没有找到与「" + q + "」相关的记录。"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## 漏洞搜索「%s」\n\n", q)
	for i, it := range out.Items {
		if i >= 6 {
			break
		}
		fmt.Fprintf(&b, "%d. **%s** %s\n", i+1, it.ID, truncate(it.Title, 90))
		if it.URL != "" {
			fmt.Fprintf(&b, "   - %s\n", it.URL)
		}
	}
	b.WriteString("\n来源：cve.now")
	return b.String()
}

func shortTime(s string) string {
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

func truncate(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func truncateList(list []string, n int) string {
	if len(list) <= n {
		return strings.Join(list, "；")
	}
	return strings.Join(list[:n], "；") + fmt.Sprintf(" …（共 %d 项）", len(list))
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func urlQueryEscape(s string) string { return url.QueryEscape(s) }
