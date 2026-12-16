package vuln

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const userAgent = "nanobot-vuln/1.0"

var errRateLimited = errors.New("rate limited")

// limiter 是每个上游的简单节流器：不阻塞调用方，超限时直接跳过该源。
type limiter struct {
	mu       sync.Mutex
	gap      time.Duration
	next     time.Time
	cooldown time.Time
}

func (l *limiter) allow() (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Before(l.cooldown) {
		return l.cooldown.Sub(now), false
	}
	if now.Before(l.next) {
		return l.next.Sub(now), false
	}
	l.next = now.Add(l.gap)
	return 0, true
}

func (l *limiter) penalize(d time.Duration) {
	if d <= 0 {
		d = time.Minute
	}
	l.mu.Lock()
	l.cooldown = time.Now().Add(d)
	l.mu.Unlock()
}

var (
	nvdLimiter    = &limiter{gap: 6 * time.Second} // 无 key: 5 次/30s
	cveNowLimiter = &limiter{gap: 500 * time.Millisecond}
	todoLimiter   = &limiter{gap: 2 * time.Second}
	osvLimiter    = &limiter{gap: 300 * time.Millisecond}
	// ContrastAPI 免费 30 credits/小时，每次查询 1 credit；间隔大一点并缓存。
	contrastLimiter = &limiter{gap: 2 * time.Second}
	mitreLimiter    = &limiter{gap: time.Second}
	epssLimiter     = &limiter{gap: 500 * time.Millisecond}
)

func init() {
	if os.Getenv("NVD_API_KEY") != "" {
		nvdLimiter.gap = 600 * time.Millisecond
	}
}

var httpc = &http.Client{Timeout: 15 * time.Second}

type cacheEntry struct {
	body []byte
	at   time.Time
}

var (
	cacheMu sync.Mutex
	cache   = map[string]cacheEntry{}
)

func cached(key string, ttl time.Duration) ([]byte, bool) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	e, ok := cache[key]
	if !ok || time.Since(e.at) > ttl {
		return nil, false
	}
	return e.body, true
}

func store(key string, body []byte) {
	cacheMu.Lock()
	cache[key] = cacheEntry{body: body, at: time.Now()}
	if len(cache) > 256 {
		for k, v := range cache {
			if time.Since(v.at) > 10*time.Minute {
				delete(cache, k)
			}
		}
	}
	cacheMu.Unlock()
}

func getJSON(ctx context.Context, rawurl string, hdr map[string]string, out any) error {
	// 同一 URL 10 分钟内直接命中内存缓存，减少 NVD/素材源压力。
	if body, ok := cached(rawurl, 10*time.Minute); ok {
		if out == nil {
			return nil
		}
		return json.Unmarshal(body, out)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawurl, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		d := parseRetryAfter(resp.Header.Get("Retry-After"))
		return &limitError{wait: d}
	case resp.StatusCode == http.StatusPaymentRequired:
		return &limitError{wait: time.Hour}
	case resp.StatusCode == http.StatusNotFound:
		return errNotFound
	case resp.StatusCode >= 300:
		return fmt.Errorf("%s: HTTP %d", rawurl, resp.StatusCode)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("decode %s: %w", rawurl, err)
		}
	}
	store(rawurl, body)
	return nil
}

type limitError struct{ wait time.Duration }

func (e *limitError) Error() string { return "HTTP 429" }

func parseRetryAfter(s string) time.Duration {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Minute
	}
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(s); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return time.Minute
}

var errNotFound = errors.New("not found")

// flexFloat 兼容平台把浮点数返回成数字或字符串。
type flexFloat float64

func (f *flexFloat) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return err
	}
	*f = flexFloat(v)
	return nil
}

// Finding 是合并后的漏洞信息。
type Finding struct {
	Source      string
	ID          string
	Title       string
	Summary     string
	Description string
	Severity    string
	Score       float64
	Vector      string
	KEV         bool
	KEVAdded    string
	KEVDue      string
	EPSS        float64
	CWE         []string
	Affected    []string
	Fixed       []string
	Published   string
	Modified    string
	URL         string
	Packages    []AffectedPackage
}

// AffectedPackage 是 cve.now 给出的受影响包（依赖项）。
type AffectedPackage struct {
	Ecosystem string
	Name      string
	Range     string
}

func severityOf(score float64, s string) string {
	if s != "" {
		return strings.ToUpper(s)
	}
	switch {
	case score >= 9:
		return "CRITICAL"
	case score >= 7:
		return "HIGH"
	case score >= 4:
		return "MEDIUM"
	case score > 0:
		return "LOW"
	}
	return "UNKNOWN"
}

// ---------- cve.now ----------

type cveNowEntry struct {
	ID                  string `json:"id"`
	URL                 string `json:"url"`
	Title               string `json:"title"`
	OriginalDescription string `json:"originalDescription"`
	PublishedAt         string `json:"publishedAt"`
	ModifiedAt          string `json:"modifiedAt"`
	Summary             struct {
		Text string `json:"text"`
	} `json:"summary"`
	Severity struct {
		CVSS   float64 `json:"cvss"`
		Vector string  `json:"vector"`
	} `json:"severity"`
	Exploitation struct {
		KEV struct {
			DateAdded string `json:"dateAdded"`
			DueDate   string `json:"dueDate"`
		} `json:"kev"`
	} `json:"exploitation"`
	FixedIn  []string `json:"fixedIn"`
	CWE      []string `json:"cwe"`
	Affected []struct {
		Vendor    string `json:"vendor"`
		Product   string `json:"product"`
		Ecosystem string `json:"ecosystem"`
		Package   string `json:"package"`
		Ranges    []struct {
			Introduced   string `json:"introduced"`
			Fixed        string `json:"fixed"`
			LastAffected string `json:"lastAffected"`
		} `json:"ranges"`
	} `json:"affected"`
}

func fetchCVENow(ctx context.Context, id string) (*Finding, error) {
	hdr := map[string]string{"Accept": "application/json"}
	if k := keyFor("cve.now"); k != "" {
		hdr["Authorization"] = "Bearer " + k
	}
	var e cveNowEntry
	if err := getJSON(ctx, "https://cve.now/api/v1/entries/"+id, hdr, &e); err != nil {
		return nil, err
	}
	f := &Finding{Source: "cve.now", ID: e.ID, Title: e.Title, Summary: e.Summary.Text,
		Description: e.OriginalDescription,
		Severity:    severityOf(e.Severity.CVSS, ""), Score: e.Severity.CVSS, Vector: e.Severity.Vector,
		Published: e.PublishedAt, Modified: e.ModifiedAt, URL: e.URL, CWE: e.CWE, Fixed: e.FixedIn}
	if e.Exploitation.KEV.DateAdded != "" {
		f.KEV, f.KEVAdded, f.KEVDue = true, e.Exploitation.KEV.DateAdded, e.Exploitation.KEV.DueDate
	}
	for _, a := range e.Affected {
		var name, rge string
		switch {
		case a.Vendor != "" || a.Product != "":
			name = strings.TrimSpace(a.Vendor + " " + a.Product)
		case a.Package != "":
			name = a.Ecosystem + " " + a.Package
		}
		name = strings.TrimSpace(name)
		for _, r := range a.Ranges {
			switch {
			case r.Introduced != "" && r.Fixed != "":
				part := fmt.Sprintf("(%s → %s)", r.Introduced, r.Fixed)
				name += " " + part
				rge += part + " "
			case r.Introduced != "" && r.LastAffected != "":
				part := fmt.Sprintf("(%s ~ %s)", r.Introduced, r.LastAffected)
				name += " " + part
				rge += part + " "
			}
		}
		if name != "" {
			f.Affected = append(f.Affected, name)
		}
		if a.Package != "" {
			f.Packages = append(f.Packages, AffectedPackage{
				Ecosystem: a.Ecosystem, Name: a.Package, Range: strings.TrimSpace(rge),
			})
		}
	}
	if f.Summary == "" {
		f.Summary = e.OriginalDescription
	}
	return f, nil
}

// ---------- NVD ----------

type nvdResponse struct {
	Vulnerabilities []struct {
		CVE struct {
			ID           string `json:"id"`
			Published    string `json:"published"`
			LastModified string `json:"lastModified"`
			Descriptions []struct {
				Lang  string `json:"lang"`
				Value string `json:"value"`
			} `json:"descriptions"`
			Metrics struct {
				CvssMetricV31 []struct {
					Type     string `json:"type"`
					CVSSData struct {
						BaseScore    float64 `json:"baseScore"`
						BaseSeverity string  `json:"baseSeverity"`
						VectorString string  `json:"vectorString"`
					} `json:"cvssData"`
				} `json:"cvssMetricV31"`
				CvssMetricV2 []struct {
					CVSSData struct {
						BaseScore float64 `json:"baseScore"`
					} `json:"cvssData"`
				} `json:"cvssMetricV2"`
			} `json:"metrics"`
			Weaknesses []struct {
				Description []struct {
					Value string `json:"value"`
				} `json:"description"`
			} `json:"weaknesses"`
		} `json:"cve"`
	} `json:"vulnerabilities"`
}

func fetchNVD(ctx context.Context, id string) (*Finding, error) {
	hdr := map[string]string{"Accept": "application/json"}
	if k := keyFor("nvd"); k != "" {
		hdr["apiKey"] = k
	}
	var r nvdResponse
	if err := getJSON(ctx, "https://services.nvd.nist.gov/rest/json/cves/2.0?cveId="+id, hdr, &r); err != nil {
		return nil, err
	}
	if len(r.Vulnerabilities) == 0 {
		return nil, errNotFound
	}
	c := r.Vulnerabilities[0].CVE
	f := &Finding{Source: "NVD", ID: c.ID, Published: c.Published, Modified: c.LastModified,
		URL: "https://nvd.nist.gov/vuln/detail/" + id}
	for _, d := range c.Descriptions {
		if strings.EqualFold(d.Lang, "en") {
			f.Description = d.Value
			break
		}
	}
	if len(c.Metrics.CvssMetricV31) > 0 {
		m := c.Metrics.CvssMetricV31[0]
		f.Score = m.CVSSData.BaseScore
		f.Vector = m.CVSSData.VectorString
		f.Severity = severityOf(f.Score, m.CVSSData.BaseSeverity)
	} else if len(c.Metrics.CvssMetricV2) > 0 {
		f.Score = c.Metrics.CvssMetricV2[0].CVSSData.BaseScore
		f.Severity = severityOf(f.Score, "")
	}
	for _, w := range c.Weaknesses {
		for _, d := range w.Description {
			if strings.HasPrefix(d.Value, "CWE-") {
				f.CWE = append(f.CWE, d.Value)
			}
		}
	}
	return f, nil
}

// ---------- CVETodo ----------

type todoEntry struct {
	ID           string `json:"id"`
	Description  string `json:"description"`
	Severity     string `json:"severity"`
	BaseScore    string `json:"base_score"`
	Published    string `json:"published"`
	LastModified string `json:"last_modified"`
	AIText       string `json:"ai_text"`
	KEVDate      string `json:"CISA_KEV_dateAdded"`
	EPSS         string `json:"epss_score"`
	AttackVector string `json:"attack_vector"`
}

func fetchCVETodo(ctx context.Context, id string) (*Finding, error) {
	hdr := map[string]string{"Accept": "application/json"}
	if k := keyFor("cvetodo"); k != "" {
		hdr["X-API-Key"] = k
	}
	var e todoEntry
	if err := getJSON(ctx, "https://cvetodo.com/api/v1/cves/"+id, hdr, &e); err != nil {
		return nil, err
	}
	f := &Finding{Source: "CVETodo", ID: e.ID, Description: e.Description, Severity: severityOf(0, e.Severity),
		Published: e.Published, Modified: e.LastModified, URL: "https://cvetodo.com/cve/" + id}
	f.Score, _ = strconv.ParseFloat(e.BaseScore, 64)
	if f.Severity == "" || f.Severity == "UNKNOWN" {
		f.Severity = severityOf(f.Score, "")
	}
	if e.EPSS != "" {
		f.EPSS, _ = strconv.ParseFloat(e.EPSS, 64)
	}
	if e.KEVDate != "" {
		f.KEV, f.KEVAdded = true, e.KEVDate
	}
	if f.Summary == "" && e.AIText != "" {
		f.Summary = firstLine(e.AIText)
	}
	return f, nil
}

// ---------- ContrastAPI ----------

type contrastEntry struct {
	CVEID       string   `json:"cve_id"`
	Severity    string   `json:"severity"`
	CVSSV3      float64  `json:"cvss_v3"`
	CVSSV3Vec   string   `json:"cvss_v3_vector"`
	Published   string   `json:"published_time"`
	EPSS        float64  `json:"epss_score"`
	InKEV       bool     `json:"in_kev"`
	KEVAdded    string   `json:"kev_date_added"`
	CWEs        []string `json:"cwes"`
	Description string   `json:"description"`
	Products    []struct {
		Vendor           string `json:"vendor"`
		Product          string `json:"product"`
		IsVulnerable     bool   `json:"is_vulnerable"`
		VersionStartIncl string `json:"version_start_including"`
		VersionEndExcl   string `json:"version_end_excluding"`
		VersionEndIncl   string `json:"version_end_including"`
	} `json:"affected_products"`
}

func fetchContrast(ctx context.Context, id string) (*Finding, error) {
	hdr := map[string]string{"Accept": "application/json"}
	if k := keyFor("contrast"); k != "" {
		hdr["Authorization"] = "Bearer " + k
	}
	var e contrastEntry
	if err := getJSON(ctx, "https://api.contrastcyber.com/cve_lookup/"+id+"?include_ghsa=true", hdr, &e); err != nil {
		return nil, err
	}
	f := &Finding{Source: "ContrastAPI", ID: e.CVEID, Summary: "", Description: e.Description,
		Severity: severityOf(float64(e.CVSSV3), e.Severity), Score: float64(e.CVSSV3), Vector: e.CVSSV3Vec,
		Published: e.Published, URL: "https://contrastcyber.com/security/" + id}
	if e.InKEV {
		f.KEV, f.KEVAdded = true, e.KEVAdded
	}
	f.EPSS = float64(e.EPSS)
	for _, c := range e.CWEs {
		if strings.HasPrefix(c, "CWE-") {
			f.CWE = append(f.CWE, c)
		}
	}
	for i, p := range e.Products {
		if i >= 8 {
			break
		}
		name := strings.TrimSpace(p.Vendor + " " + p.Product)
		if p.VersionStartIncl != "" && p.VersionEndExcl != "" {
			name += fmt.Sprintf(" (%s → <%s)", p.VersionStartIncl, p.VersionEndExcl)
		} else if p.VersionEndExcl != "" {
			name += " (<" + p.VersionEndExcl + ")"
		}
		f.Affected = append(f.Affected, name)
	}
	return f, nil
}

// ---------- MITRE CVE Services (cveawg) ----------

type mitreRecord struct {
	Metadata struct {
		State         string `json:"state"`
		CVEID         string `json:"cveId"`
		DatePublished string `json:"datePublished"`
		DateUpdated   string `json:"dateUpdated"`
	} `json:"cveMetadata"`
	Containers struct {
		CNA struct {
			Title        string `json:"title"`
			Descriptions []struct {
				Lang  string `json:"lang"`
				Value string `json:"value"`
			} `json:"descriptions"`
			Affected []struct {
				Vendor   string `json:"vendor"`
				Product  string `json:"product"`
				Versions []struct {
					Version string `json:"version"`
					Status  string `json:"status"`
				} `json:"versions"`
			} `json:"affected"`
			ProblemTypes []struct {
				Descriptions []struct {
					CWEID       string `json:"cweId"`
					Description string `json:"description"`
				} `json:"descriptions"`
			} `json:"problemTypes"`
		} `json:"cna"`
		ADP []struct {
			Metrics []struct {
				CVSSV31 *struct {
					BaseScore    float64 `json:"baseScore"`
					BaseSeverity string  `json:"baseSeverity"`
					VectorString string  `json:"vectorString"`
				} `json:"cvssV3_1"`
				Other *struct {
					Type    string `json:"type"`
					Content struct {
						DateAdded string `json:"dateAdded"`
					} `json:"content"`
				} `json:"other"`
			} `json:"metrics"`
		} `json:"adp"`
	} `json:"containers"`
}

func fetchMITRE(ctx context.Context, id string) (*Finding, error) {
	var r mitreRecord
	if err := getJSON(ctx, "https://cveawg.mitre.org/api/cve/"+id, nil, &r); err != nil {
		return nil, err
	}
	f := &Finding{Source: "MITRE", ID: r.Metadata.CVEID, Title: r.Containers.CNA.Title,
		Published: r.Metadata.DatePublished, Modified: r.Metadata.DateUpdated,
		URL: "https://www.cve.org/CVERecord?id=" + id}
	for _, d := range r.Containers.CNA.Descriptions {
		if strings.EqualFold(d.Lang, "en") {
			f.Description = d.Value
			break
		}
	}
	for _, a := range r.Containers.CNA.Affected {
		name := strings.TrimSpace(a.Vendor + " " + a.Product)
		for i, v := range a.Versions {
			if i >= 3 {
				name += " …"
				break
			}
			if v.Version != "" {
				name += " " + v.Version
			}
		}
		if name != "" {
			f.Affected = append(f.Affected, name)
		}
	}
	for _, pt := range r.Containers.CNA.ProblemTypes {
		for _, d := range pt.Descriptions {
			if strings.HasPrefix(d.CWEID, "CWE-") {
				f.CWE = append(f.CWE, d.CWEID)
			}
		}
	}
	for _, adp := range r.Containers.ADP {
		for _, m := range adp.Metrics {
			if m.CVSSV31 != nil && m.CVSSV31.BaseScore > 0 {
				f.Score = m.CVSSV31.BaseScore
				f.Vector = m.CVSSV31.VectorString
				f.Severity = severityOf(f.Score, m.CVSSV31.BaseSeverity)
			}
			if m.Other != nil && m.Other.Type == "kev" && m.Other.Content.DateAdded != "" {
				f.KEV, f.KEVAdded = true, m.Other.Content.DateAdded
			}
		}
	}
	return f, nil
}

// ---------- FIRST EPSS（EPSS 数值兜底） ----------

func fetchEPSS(ctx context.Context, id string) (float64, error) {
	var out struct {
		Data []struct {
			EPSS       string `json:"epss"`
			Percentile string `json:"percentile"`
		} `json:"data"`
	}
	if err := getJSON(ctx, "https://api.first.org/data/v1/epss?cve="+urlQueryEscape(id), nil, &out); err != nil {
		return 0, err
	}
	if len(out.Data) == 0 {
		return 0, errNotFound
	}
	return strconv.ParseFloat(out.Data[0].EPSS, 64)
}

// ---------- OSV ----------

type osvVuln struct {
	ID       string   `json:"id"`
	Summary  string   `json:"summary"`
	Details  string   `json:"details"`
	Aliases  []string `json:"aliases"`
	Modified string   `json:"modified"`
	Severity []struct {
		Type  string `json:"type"`
		Score string `json:"score"`
	} `json:"severity"`
	Affected []struct {
		Package struct {
			Name      string `json:"name"`
			Ecosystem string `json:"ecosystem"`
		} `json:"package"`
		Ranges []struct {
			Events []map[string]string `json:"events"`
		} `json:"ranges"`
	} `json:"affected"`
	References []struct {
		Type string `json:"type"`
		URL  string `json:"url"`
	} `json:"references"`
	DatabaseSpecific struct {
		Severity string `json:"severity"`
	} `json:"database_specific"`
}

func fetchOSVByID(ctx context.Context, id string) (*osvVuln, error) {
	var v osvVuln
	if err := getJSON(ctx, "https://api.osv.dev/v1/vulns/"+id, nil, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

type osvQuery struct {
	Package struct {
		Name      string `json:"name"`
		Ecosystem string `json:"ecosystem"`
	} `json:"package"`
	Version string `json:"version,omitempty"`
}

func queryOSV(ctx context.Context, eco, name, version string) ([]osvVuln, error) {
	var q osvQuery
	q.Package.Name, q.Package.Ecosystem, q.Version = name, eco, version
	body, _ := json.Marshal(q)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.osv.dev/v1/query", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := httpc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, &limitError{wait: parseRetryAfter(resp.Header.Get("Retry-After"))}
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("osv: HTTP %d", resp.StatusCode)
	}
	var out struct {
		Vulns []osvVuln `json:"vulns"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out.Vulns, nil
}
