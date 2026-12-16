package nb

// 花名册（谁在这个群说过话）的持久化。
//
// 早期版本把整份花名册序列化成 roster.json，每 30 秒全量重写一次：
//   - 群多了以后每次都要把几十万个条目 marshal 一遍；
//   - 写文件是"全有或全无"，进程被 kill 时最多丢 30 秒，但也可能写出半截；
//   - 想按群查、按时间淘汰都得在内存里全量遍历。
//
// 现在改成 SQLite：一条 (gid, iid) 一行，只在有变化时增量 upsert，
// 每个群保留最近活跃的 maxRosterPerGroup 个成员。

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const rosterSchema = `
CREATE TABLE IF NOT EXISTS roster (
	gid      INTEGER NOT NULL,
	iid      INTEGER NOT NULL,
	nickname TEXT    NOT NULL DEFAULT '',
	card     TEXT    NOT NULL DEFAULT '',
	role     TEXT    NOT NULL DEFAULT '',
	seen     INTEGER NOT NULL,
	PRIMARY KEY (gid, iid)
);
CREATE INDEX IF NOT EXISTS idx_roster_gid_seen ON roster (gid, seen DESC);
`

// rosterStore 是花名册的 SQLite 存储。
type rosterStore struct {
	db    *sql.DB
	path  string
	mu    sync.Mutex
	views map[int64]bool
}

// openRosterStore 打开（必要时创建）dir 下的 roster.db。
func openRosterStore(dir string) (*rosterStore, error) {
	if dir == "" {
		return nil, errors.New("roster: empty data dir")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "roster.db")
	// WAL + busy_timeout：插件也会读写 sqlite，并发下不至于立刻 database is locked
	dsn := "file:" + filepath.ToSlash(path) +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(rosterSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("roster: create schema: %w", err)
	}
	s := &rosterStore{db: db, path: path, views: make(map[int64]bool, 8)}
	if err := s.ensureGroupViews(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// ensureGroupView 为某个群建一张只读视图 group_<gid>。
//
// 存储仍是单表 roster（(gid, iid) 主键），视图只是给数据库工具一个"按群
// 点开看"的入口，不参与写入；新建群在 flush 后自动补建。
func (s *rosterStore) ensureGroupView(gid int64) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	if s.views[gid] {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	q := fmt.Sprintf(`CREATE VIEW IF NOT EXISTS "group_%d" AS
SELECT iid, nickname, card, role, seen FROM roster WHERE gid = %d`, gid, gid)
	if _, err := s.db.Exec(q); err != nil {
		return err
	}
	s.mu.Lock()
	s.views[gid] = true
	s.mu.Unlock()
	return nil
}

// ensureGroupViews 为库里已有的所有群补建视图（老库升级时用）。
func (s *rosterStore) ensureGroupViews() error {
	rows, err := s.db.Query(`SELECT DISTINCT gid FROM roster`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var gids []int64
	for rows.Next() {
		var gid int64
		if err := rows.Scan(&gid); err != nil {
			return err
		}
		gids = append(gids, gid)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, gid := range gids {
		if err := s.ensureGroupView(gid); err != nil {
			return err
		}
	}
	return nil
}

// loadAll 读出全部群的花名册。
func (s *rosterStore) loadAll() (map[int64]map[int64]rosterEntry, error) {
	if s == nil {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT gid, iid, nickname, card, role, seen FROM roster`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[int64]map[int64]rosterEntry, 8)
	for rows.Next() {
		var (
			gid, iid, seen   int64
			nick, card, role string
		)
		if err := rows.Scan(&gid, &iid, &nick, &card, &role, &seen); err != nil {
			return nil, err
		}
		m := out[gid]
		if m == nil {
			m = make(map[int64]rosterEntry, 32)
			out[gid] = m
		}
		m[iid] = rosterEntry{Nickname: nick, Card: card, Role: role, Seen: seen}
	}
	return out, rows.Err()
}

// flush 把脏数据写进库，并把每个群裁剪到只留最近活跃的 limit 个成员。
func (s *rosterStore) flush(dirty map[int64]map[int64]rosterEntry) error {
	if s == nil || len(dirty) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	upsert, err := tx.Prepare(`INSERT INTO roster (gid, iid, nickname, card, role, seen)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT(gid, iid) DO UPDATE SET
	nickname = excluded.nickname,
	card     = excluded.card,
	role     = excluded.role,
	seen     = excluded.seen
WHERE excluded.seen >= roster.seen`)
	if err != nil {
		return err
	}
	defer upsert.Close()

	prune, err := tx.Prepare(`DELETE FROM roster WHERE gid = ? AND iid NOT IN (
	SELECT iid FROM roster WHERE gid = ? ORDER BY seen DESC, iid DESC LIMIT ?
)`)
	if err != nil {
		return err
	}
	defer prune.Close()

	for gid, members := range dirty {
		if len(members) == 0 {
			continue
		}
		for iid, e := range members {
			if _, err := upsert.Exec(gid, iid, e.Nickname, e.Card, e.Role, e.Seen); err != nil {
				return err
			}
		}
		if _, err := prune.Exec(gid, gid, maxRosterPerGroup); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// 新群补建只读视图；失败不影响主流程。
	for gid := range dirty {
		_ = s.ensureGroupView(gid)
	}
	return nil
}

// count 返回库里某个群的成员数（测试用）。
func (s *rosterStore) count(gid int64) (int, error) {
	if s == nil {
		return 0, nil
	}
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM roster WHERE gid = ?`, gid).Scan(&n)
	return n, err
}

// Close 关闭数据库。
func (s *rosterStore) Close() error {
	if s == nil {
		return nil
	}
	return s.db.Close()
}

// rosterLoop periodically persists the roster so a crash loses little.
func (b *Bot) rosterLoop() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-b.done:
			return
		case <-t.C:
			b.saveRoster()
		}
	}
}
