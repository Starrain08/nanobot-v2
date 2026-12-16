package score

import (
	"sync"
	"time"

	sql "github.com/FloatTech/sqlite"
)

// sdb 得分数据库
var sdb *scoredb

// scoredb 分数数据库
//
// 上游用 jinzhu/gorm + mattn/go-sqlite3（需要 cgo）。基座用的是 modernc 的纯
// Go 驱动，所以这里换成 FloatTech/sqlite，表结构与列名保持不变：
//
//	score    (uid INTEGER PRIMARY KEY, score INTEGER)
//	sign_in  (uid INTEGER PRIMARY KEY, count INTEGER, updated_at DATETIME)
type scoredb struct {
	db      sql.Sqlite
	scoremu sync.Mutex
}

// scoretable 分数结构体
type scoretable struct {
	UID   int64 `db:"uid"`
	Score int   `db:"score"`
}

// signintable 签到结构体
type signintable struct {
	UID   int64 `db:"uid"`
	Count int   `db:"count"`
	// UpdatedAt 存 Unix 秒而不是 time.Time：FloatTech/sqlite 不做 time.Time 的
	// 编解码，存进去能写但读出来是零值，会被误判成"跨天"而重复签到。
	UpdatedAt int64 `db:"updated_at"`
}

// day 返回签到日期，格式与上游 time.Format("20060102") 一致。
func (si signintable) day() string {
	if si.UpdatedAt == 0 {
		return ""
	}
	return time.Unix(si.UpdatedAt, 0).Format("20060102")
}

// initialize 初始化 ScoreDB 数据库
func initialize(dbpath string) *scoredb {
	sdb := &scoredb{}
	sdb.db = sql.New(dbpath)
	if err := sdb.db.Open(24 * time.Hour); err != nil {
		panic(err)
	}
	if err := sdb.db.Create("score", &scoretable{}); err != nil {
		panic(err)
	}
	if err := sdb.db.Create("sign_in", &signintable{}); err != nil {
		panic(err)
	}
	return sdb
}

// Close ...
func (sdb *scoredb) Close() error {
	sdb.scoremu.Lock()
	defer sdb.scoremu.Unlock()
	return sdb.db.Close()
}

// GetScoreByUID 取得分数
func (sdb *scoredb) GetScoreByUID(uid int64) (s scoretable) {
	sdb.scoremu.Lock()
	defer sdb.scoremu.Unlock()
	if !sdb.db.CanFind("score", "where uid = ?", uid) {
		return scoretable{UID: uid}
	}
	_ = sdb.db.Find("score", &s, "where uid = ?", uid)
	return
}

// InsertOrUpdateScoreByUID 插入或更新分数
func (sdb *scoredb) InsertOrUpdateScoreByUID(uid int64, score int) error {
	sdb.scoremu.Lock()
	defer sdb.scoremu.Unlock()
	// FloatTech/sqlite 的 InsertUnique 实际是普通 INSERT，主键冲突会报错，
	// 这里用 SQLite 的 upsert 语义保持上游 FirstOrCreate/Create/Update 的行为。
	_, err := sdb.db.Exec("insert into score(uid, score) values(?, ?) "+
		"on conflict(uid) do update set score = excluded.score", uid, score)
	return err
}

// GetSignInByUID 取得签到次数
func (sdb *scoredb) GetSignInByUID(uid int64) (si signintable) {
	sdb.scoremu.Lock()
	defer sdb.scoremu.Unlock()
	if !sdb.db.CanFind("sign_in", "where uid = ?", uid) {
		return signintable{UID: uid}
	}
	_ = sdb.db.Find("sign_in", &si, "where uid = ?", uid)
	return
}

// InsertOrUpdateSignInCountByUID 插入或更新签到次数
func (sdb *scoredb) InsertOrUpdateSignInCountByUID(uid int64, count int) error {
	sdb.scoremu.Lock()
	defer sdb.scoremu.Unlock()
	_, err := sdb.db.Exec("insert into sign_in(uid, count, updated_at) values(?, ?, ?) "+
		"on conflict(uid) do update set count = excluded.count, updated_at = excluded.updated_at",
		uid, count, time.Now().Unix())
	return err
}

func (sdb *scoredb) GetScoreRankByTopN(n int) (st []scoretable, err error) {
	sdb.scoremu.Lock()
	defer sdb.scoremu.Unlock()
	list, err := sql.QueryAll[scoretable](&sdb.db, "select uid, score from score order by score desc limit ?", n)
	if err != nil {
		return nil, err
	}
	st = make([]scoretable, 0, len(list))
	for _, p := range list {
		if p != nil {
			st = append(st, *p)
		}
	}
	return st, nil
}

type scdata struct {
	drawedfile string
	picfile    string
	uid        int64
	nickname   string
	inc        int // 增加币
	score      int // 钱包
	level      int
	rank       int
}
