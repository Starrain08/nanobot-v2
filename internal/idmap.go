package nb

import (
	"encoding/json"
	"hash/crc64"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// IDMap keeps a persistent bijection between platform openids (32-hex strings
// that cannot be reversed) and the int64 ids the OneBot/ZeroBot world expects.
//
// The mapping MUST be persisted: losing it renumbers every group and user and
// silently orphans plugin databases.
type IDMap struct {
	mu    sync.RWMutex
	byOID map[string]int64
	byIID map[int64]string
	// msgTTL drops ephemeral message ids (only needed for reply/recall).
	expire map[int64]time.Time

	path  string
	dirty bool
	saveC chan struct{}
	stop  chan struct{}
	// saveMu 串行化整次落盘（复制 + 写 tmp + rename）。
	// 之前 Save 只在复制时持读锁，两个并发 Save 会同时写同一个
	// "ids.json.tmp"，Windows 上直接 rename 失败（file in use），
	// POSIX 上则可能互相覆盖。
	saveMu sync.Mutex

	// loopDone 让 Close 等后台保存协程真正退出后再收尾。
	// 没有它，Close 关掉 stop 后 saveC 里可能已经躺着一次保存请求：
	// 协程仍会在 200ms debounce 后写 idmap.json，把文件落进已经"关闭"的目录
	// （Windows 上表现为 t.TempDir cleanup: directory is not empty）。
	loopDone chan struct{}
	once     sync.Once
}

type idEntry struct {
	Kind string `json:"kind"`
	OID  string `json:"oid"`
	IID  int64  `json:"iid"`
}

// OpenIDMap loads (or creates) the mapping file.
func OpenIDMap(path string) (*IDMap, error) {
	m := &IDMap{
		byOID:    make(map[string]int64, 1024),
		byIID:    make(map[int64]string, 1024),
		expire:   make(map[int64]time.Time),
		path:     path,
		saveC:    make(chan struct{}, 1),
		stop:     make(chan struct{}),
		loopDone: make(chan struct{}),
	}
	if path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			var list []idEntry
			if json.Unmarshal(raw, &list) == nil {
				for _, e := range list {
					k := e.Kind + "\x00" + e.OID
					m.byOID[k] = e.IID
					m.byIID[e.IID] = e.OID
				}
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	m.migratePersonIDs()
	go m.loop()
	return m, nil
}

// KindPerson is the single identity space for people.
//
// Measured 2026-11-13: one bot sees the SAME openid for a user across groups and
// across group/private, so a person must map to one int64 everywhere. Older maps
// used per-scene kinds (member / user / guild_user); normalizeKind folds them in.
const KindPerson = "person"

// normalizeKind folds the legacy per-scene person kinds into KindPerson.
func normalizeKind(kind string) string {
	switch kind {
	case "member", "user", "guild_user":
		return KindPerson
	}
	return kind
}

// key builds the composite map key.
func key(kind, oid string) string { return kind + "\x00" + oid }

// splitKey reverses key().
func splitKey(k string) (kind, oid string, ok bool) {
	for i := 0; i < len(k); i++ {
		if k[i] == 0 {
			return k[:i], k[i+1:], true
		}
	}
	return "", "", false
}

// migratePersonIDs folds legacy per-scene person entries into KindPerson,
// keeping the group id when one exists so data stored under it still resolves.
func (m *IDMap) migratePersonIDs() {
	// Preference: group id first (most existing data lives there), then private.
	for _, kind := range []string{"member", "user", "guild_user"} {
		for k, iid := range m.byOID {
			kk, oid, ok := splitKey(k)
			if !ok || kk != kind {
				continue
			}
			pk := key(KindPerson, oid)
			if _, exists := m.byOID[pk]; exists {
				continue
			}
			m.byOID[pk] = iid
			m.byIID[iid] = oid
			m.dirty = true
		}
	}
}

// IID returns the stable int64 for oid, allocating one on first use.
func (m *IDMap) IID(kind, oid string) int64 {
	if oid == "" {
		return 0
	}
	kind = normalizeKind(kind)
	k := key(kind, oid)
	m.mu.RLock()
	if v, ok := m.byOID[k]; ok {
		m.mu.RUnlock()
		return v
	}
	m.mu.RUnlock()

	m.mu.Lock()
	defer m.mu.Unlock()
	if v, ok := m.byOID[k]; ok {
		return v
	}
	v := hashID(kind, oid)
	for {
		if other, taken := m.byIID[v]; !taken || other == oid {
			break
		}
		v++ // linear probe on collision
	}
	m.byOID[k] = v
	m.byIID[v] = oid
	// 消息 id 只在被动回复窗口（最长 60 分钟）内有意义，进程重启后必然失效；
	// 它们既不落盘也不触发保存——否则每条入站消息都会让整份 idmap 重写一遍，
	// 高流量下磁盘写放大能把事件处理拖垮（本地压测：20k 条 178ms/次，连续写）。
	if kind != "msg" {
		m.dirty = true
		m.scheduleSave()
	}
	return v
}

// OID resolves an int64 back to its openid.
// IDsByOID returns every numeric id issued for this openid. The same openid may
// exist under several kinds (member / user / guild_user).
func (m *IDMap) IDsByOID(oid string) []int64 {
	if oid == "" {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []int64
	for iid, v := range m.byIID {
		if v == oid {
			out = append(out, iid)
		}
	}
	return out
}

func (m *IDMap) OID(iid int64) (string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.byIID[iid]
	return v, ok
}

// msgTTL is how long a message id stays resolvable. Recalls are only valid for
// 2 minutes and passive replies for 5, so 10 minutes is generous; without this
// the map would grow by one entry per message forever.
var msgTTL = 10 * time.Minute

// PutMsg records an outbound/inbound message id and arms its expiry.
func (m *IDMap) PutMsg(oid string) int64 {
	iid := m.IID("msg", oid)
	m.mu.Lock()
	m.expire[iid] = time.Now().Add(msgTTL)
	m.mu.Unlock()
	return iid
}

// DropMsg removes an expired message mapping.
func (m *IDMap) DropMsg(iid int64) {
	m.mu.Lock()
	delete(m.expire, iid)
	m.mu.Unlock()
}

// Len reports how many ids are tracked.
func (m *IDMap) Len() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.byOID)
}

func hashID(kind, oid string) int64 {
	c := crc64.New(crc64.MakeTable(crc64.ISO))
	_, _ = c.Write([]byte(kind))
	_, _ = c.Write([]byte{0})
	_, _ = c.Write([]byte(oid))
	v := int64(c.Sum64() & 0x7fff_ffff_ffff_ffff)
	if v <= 0xffff_ffff {
		v |= 0x1_0000_0000 // keep away from small real QQ numbers
	}
	return v
}

func (m *IDMap) scheduleSave() {
	select {
	case m.saveC <- struct{}{}:
	default:
	}
}

func (m *IDMap) loop() {
	defer close(m.loopDone)
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-t.C:
			m.prune()
		case <-m.saveC:
			// debounce 期间可能已经收到 stop：直接退出，由 Close 做最后一次 Save。
			select {
			case <-m.stop:
				return
			case <-time.After(200 * time.Millisecond): // debounce bursts
			}
			_ = m.Save()
		}
	}
}

// Prune drops expired message ids; it runs periodically and is safe to call
// from ops tooling.
func (m *IDMap) Prune() { m.prune() }

func (m *IDMap) prune() {
	now := time.Now()
	m.mu.Lock()
	for id, exp := range m.expire {
		if now.After(exp) {
			delete(m.expire, id)
			if oid, ok := m.byIID[id]; ok {
				delete(m.byIID, id)
				delete(m.byOID, key("msg", oid))
			}
		}
	}
	m.dirty = true
	m.mu.Unlock()
	m.scheduleSave()
}

// Save flushes the mapping to disk atomically.
func (m *IDMap) Save() error {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()

	m.mu.RLock()
	if !m.dirty || m.path == "" {
		m.mu.RUnlock()
		return nil
	}
	list := make([]idEntry, 0, len(m.byOID))
	for k, iid := range m.byOID {
		kind, oid, ok := splitKey(k)
		if !ok {
			continue
		}
		// 兼容旧文件：早先版本可能把 msg 映射写进来了，保存时顺手剔掉。
		if kind == "msg" {
			continue
		}
		list = append(list, idEntry{Kind: kind, OID: oid, IID: iid})
	}
	path := m.path
	m.mu.RUnlock()

	buf, err := json.Marshal(list)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	m.mu.Lock()
	m.dirty = false
	m.mu.Unlock()
	return nil
}

// Close stops the background saver, waits for it to exit, then flushes.
//
// 先等协程退出再 Save 是故意顺序：否则可能出现"Close 的 Save 先写、协程的
// 迟到 Save 后写"，最后一次写入落在 Close 返回之后（测试目录已被清理）。
func (m *IDMap) Close() error {
	m.once.Do(func() { close(m.stop) })
	<-m.loopDone
	return m.Save()
}
