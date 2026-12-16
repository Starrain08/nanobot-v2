package vuln

// API key 的持久化：没有 key 时用环境变量兜底；设置后写入 data/Vuln/keys.json。
// 只允许群管理员/群主/超管通过「漏洞设置」修改，回复中永远不回显完整 key。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const keysPath = "data/Vuln/keys.json"

var (
	keysMu sync.Mutex
	keys   = map[string]string{} // nvd / cve.now / cvetodo
)

func loadKeys() {
	keysMu.Lock()
	defer keysMu.Unlock()
	b, err := os.ReadFile(keysPath)
	if err != nil {
		return
	}
	_ = json.Unmarshal(b, &keys)
}

func saveKeysLocked() {
	data, _ := json.MarshalIndent(keys, "", "  ")
	_ = os.MkdirAll(filepath.Dir(keysPath), 0o755)
	tmp := keysPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err == nil {
		_ = os.Rename(tmp, keysPath)
	}
}

// keyFor 返回某个源的 key：优先插件设置，其次环境变量。
func keyFor(source string) string {
	keysMu.Lock()
	k := keys[source]
	keysMu.Unlock()
	if k != "" {
		return k
	}
	switch source {
	case "nvd":
		return os.Getenv("NVD_API_KEY")
	case "cve.now":
		return os.Getenv("CVE_NOW_API_KEY")
	case "cvetodo":
		return os.Getenv("CVETODO_API_KEY")
	case "contrast":
		return os.Getenv("CONTRAST_API_KEY")
	}
	return ""
}

func setKey(source, key string) {
	keysMu.Lock()
	defer keysMu.Unlock()
	key = strings.TrimSpace(key)
	if key == "" {
		delete(keys, source)
	} else {
		keys[source] = key
	}
	saveKeysLocked()
	if source == "nvd" {
		if key != "" {
			nvdLimiter.gap = 600 * time.Millisecond
		} else {
			nvdLimiter.gap = 6 * time.Second
		}
	}
}

func maskKey(k string) string {
	if k == "" {
		return "未设置"
	}
	if len(k) <= 8 {
		return "****"
	}
	return k[:4] + "…" + k[len(k)-4:]
}

func keyStatus() string {
	keysMu.Lock()
	defer keysMu.Unlock()
	srcs := []string{"nvd", "cve.now", "cvetodo", "contrast"}
	var b strings.Builder
	b.WriteString("漏洞查询 API key：\n")
	for _, s := range srcs {
		k := keys[s]
		src := "插件"
		if k == "" {
			switch s {
			case "nvd":
				k = os.Getenv("NVD_API_KEY")
			case "cve.now":
				k = os.Getenv("CVE_NOW_API_KEY")
			case "cvetodo":
				k = os.Getenv("CVETODO_API_KEY")
			case "contrast":
				k = os.Getenv("CONTRAST_API_KEY")
			}
			src = "环境变量"
		}
		if k == "" {
			src = ""
		}
		line := "- " + s + "：" + maskKey(k)
		if src != "" {
			line += "（" + src + "）"
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\n用法：漏洞设置 设置 <nvd|cvenow|cvetodo|contrast> <key>\n     漏洞设置 清除 <源>\n     漏洞设置 查看\n仅群管理员/群主/超管可用。")
	return b.String()
}

func normalizeSource(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "nvd":
		return "nvd"
	case "cvenow", "cve.now", "cve-now", "now":
		return "cve.now"
	case "cvetodo", "todo":
		return "cvetodo"
	case "contrast", "contrastapi", "contrast-api":
		return "contrast"
	}
	return ""
}
