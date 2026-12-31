package core

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// MaxSignatures 限制服务端保留的签名索引总数（超出淘汰最旧的）。
	MaxSignatures = 5000
)

// KeyRecord 是保存在机器人私有目录的签名密钥记录。
// 私钥仅保存在服务端 state.json（0600 权限），不会随公钥文件导出。
type KeyRecord struct {
	KeyID      string `json:"key_id"`
	OwnerUID   int64  `json:"owner_uid"`
	Algorithm  string `json:"algorithm"`
	Label      string `json:"label,omitempty"`
	PublicKey  string `json:"public_key"`  // base64
	PrivateKey string `json:"private_key"` // base64，仅服务端持有
	CreatedAt  int64  `json:"created_at"`
}

type diskState struct {
	Keys     map[string]*KeyRecord             `json:"keys"`
	Sigs     map[string]*SignatureRecord       `json:"signatures"`
	Settings map[string]*ScopeSettings         `json:"settings,omitempty"`
	Trusted  map[string]map[string]*TrustedKey `json:"trusted_keys,omitempty"`
	Used     map[string]int64                  `json:"used_signatures,omitempty"`
}

// Store 管理密钥与签名索引，线程安全，使用单个 JSON 文件原子落盘。
type Store struct {
	mu     sync.RWMutex
	dir    string
	path   string
	loaded bool
	state  diskState
}

// NewStore 在 dataDir 下创建/打开持久化存储（实际文件为 dataDir/state.json）。
func NewStore(dataDir string) *Store {
	return &Store{
		dir:  dataDir,
		path: filepath.Join(dataDir, "state.json"),
	}
}

func (s *Store) ensureLoadedLocked() error {
	if s.loaded {
		return nil
	}
	state := diskState{Keys: map[string]*KeyRecord{}, Sigs: map[string]*SignatureRecord{}}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	} else if len(raw) > 0 {
		if err := json.Unmarshal(raw, &state); err != nil {
			return fmt.Errorf("解析签名插件状态文件失败: %w", err)
		}
	}
	if state.Keys == nil {
		state.Keys = map[string]*KeyRecord{}
	}
	if state.Sigs == nil {
		state.Sigs = map[string]*SignatureRecord{}
	}
	if state.Trusted == nil {
		state.Trusted = map[string]map[string]*TrustedKey{}
	}
	if state.Used == nil {
		state.Used = map[string]int64{}
	}
	s.state = state
	s.loaded = true
	return nil
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(&s.state, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(s.dir, "state-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	return nil
}

func newKeyID() (string, error) {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "K" + strings.ToUpper(hex.EncodeToString(buf)), nil
}

func copyKey(k *KeyRecord) *KeyRecord {
	if k == nil {
		return nil
	}
	c := *k
	return &c
}

func copySigAndEnv(rec *SignatureRecord) *SignatureRecord {
	if rec == nil {
		return nil
	}
	c := *rec
	return &c
}

// CreateKey 生成新密钥并落盘；不再限制单用户密钥数量与标签长度。
func (s *Store) CreateKey(ownerUID int64, alg *Algorithm, label string) (*KeyRecord, error) {
	if ownerUID == 0 {
		return nil, errors.New("无效的用户 ID")
	}
	if alg == nil {
		return nil, errors.New("无效的签名算法")
	}
	label = strings.TrimSpace(label)

	// 密钥生成（RSA / SLH-DSA 可能较慢）放在锁外，不阻塞其他用户。
	pub, priv, err := alg.KeyGen()
	if err != nil {
		return nil, err
	}
	if len(pub) == 0 || len(priv) == 0 {
		return nil, errors.New("密钥生成返回空密钥")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return nil, err
	}
	var id string
	for attempt := 0; attempt < 16; attempt++ {
		id, err = newKeyID()
		if err != nil {
			return nil, err
		}
		if _, exists := s.state.Keys[id]; !exists {
			break
		}
		id = ""
	}
	if id == "" {
		return nil, errors.New("无法生成唯一密钥编号")
	}
	rec := &KeyRecord{
		KeyID:      id,
		OwnerUID:   ownerUID,
		Algorithm:  alg.ID,
		Label:      label,
		PublicKey:  base64.StdEncoding.EncodeToString(pub),
		PrivateKey: base64.StdEncoding.EncodeToString(priv),
		CreatedAt:  time.Now().Unix(),
	}
	s.state.Keys[id] = rec
	// 自己生成的密钥自动加入本人的信任列表（只影响该用户自己的验签）；外部密钥仍需显式信任。
	owner := strconv.FormatInt(ownerUID, 10)
	if s.state.Trusted == nil {
		s.state.Trusted = map[string]map[string]*TrustedKey{}
	}
	if s.state.Trusted[owner] == nil {
		s.state.Trusted[owner] = map[string]*TrustedKey{}
	}
	fp := Fingerprint(pub)
	oldTrust, hadTrust := s.state.Trusted[owner][fp]
	s.state.Trusted[owner][fp] = &TrustedKey{Fingerprint: fp, KeyID: id, Algorithm: alg.ID, AddedAt: rec.CreatedAt}
	if err := s.saveLocked(); err != nil {
		delete(s.state.Keys, id)
		if hadTrust {
			s.state.Trusted[owner][fp] = oldTrust
		} else {
			delete(s.state.Trusted[owner], fp)
		}
		return nil, err
	}
	return copyKey(rec), nil
}

// GetKey 返回密钥完整副本（包含私钥，仅供插件内部使用；不要直接发给聊天）。
func (s *Store) GetKey(keyID string) (*KeyRecord, bool, error) {
	id := NormalizeKeyID(keyID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return nil, false, err
	}
	rec, ok := s.state.Keys[id]
	if !ok {
		return nil, false, nil
	}
	return copyKey(rec), true, nil
}

// ListKeys 返回某用户的密钥列表（按创建时间倒序，清除私钥字段，可安全展示）。
func (s *Store) ListKeys(ownerUID int64) ([]*KeyRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return nil, err
	}
	out := make([]*KeyRecord, 0)
	for _, k := range s.state.Keys {
		if k.OwnerUID != ownerUID {
			continue
		}
		c := copyKey(k)
		c.PrivateKey = ""
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].KeyID < out[j].KeyID
	})
	return out, nil
}

// DeleteKey 删除某用户自己的一把密钥；已签出的签名信封自带公钥，仍可验证。
func (s *Store) DeleteKey(ownerUID int64, keyID string) error {
	id := NormalizeKeyID(keyID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return err
	}
	rec, ok := s.state.Keys[id]
	if !ok || rec.OwnerUID != ownerUID {
		return fmt.Errorf("找不到属于你的密钥 %s", id)
	}
	delete(s.state.Keys, id)
	return s.saveLocked()
}

// SaveEnvelope 校验并保存签名信封，返回带签名编号的记录。
func (s *Store) SaveEnvelope(ownerUID int64, env *Envelope) (*SignatureRecord, error) {
	if env == nil {
		return nil, errors.New("nil envelope")
	}
	raw, err := MarshalEnvelope(env)
	if err != nil {
		return nil, err
	}
	checked, _, _, sig, err := ParseEnvelope(raw)
	if err != nil {
		return nil, err
	}
	sigID := SigIDFromSignature(sig)
	rec := &SignatureRecord{
		SigID:     sigID,
		OwnerUID:  ownerUID,
		CreatedAt: time.Now().Unix(),
		Envelope:  *checked,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return nil, err
	}
	if old, ok := s.state.Sigs[sigID]; ok {
		if old.Signature == rec.Signature && old.PublicKey == rec.PublicKey &&
			old.SHA256 == rec.SHA256 && old.FileSize == rec.FileSize {
			return copySigAndEnv(old), nil
		}
		return nil, fmt.Errorf("签名编号 %s 已存在且内容不同", sigID)
	}
	// 超上限时淘汰最旧记录。
	if len(s.state.Sigs) >= MaxSignatures {
		var oldest *SignatureRecord
		for _, v := range s.state.Sigs {
			if oldest == nil || v.CreatedAt < oldest.CreatedAt || (v.CreatedAt == oldest.CreatedAt && v.SigID < oldest.SigID) {
				oldest = v
			}
		}
		if oldest != nil {
			delete(s.state.Sigs, oldest.SigID)
		}
	}
	s.state.Sigs[sigID] = rec
	if err := s.saveLocked(); err != nil {
		delete(s.state.Sigs, sigID)
		return nil, err
	}
	return copySigAndEnv(rec), nil
}

// ImportEnvelope 解析外部 .sig 签名文件并保存（例如别人发来的签名）。
func (s *Store) ImportEnvelope(ownerUID int64, data []byte) (*SignatureRecord, error) {
	env, _, _, _, err := ParseEnvelope(data)
	if err != nil {
		return nil, err
	}
	return s.SaveEnvelope(ownerUID, env)
}

// FindSignatureByRawSignature 根据 .sig 原始签名字节查找本机保存的签名记录。
// 用于外部兼容模式（.sig 为原始二进制签名）在自动验签时恢复算法/公钥/元数据。
func (s *Store) FindSignatureByRawSignature(rawSig []byte) (*SignatureRecord, bool, error) {
	if len(rawSig) == 0 {
		return nil, false, errors.New("empty signature")
	}
	sigID := SigIDFromSignature(rawSig)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return nil, false, err
	}
	rec, ok := s.state.Sigs[sigID]
	if !ok {
		return nil, false, nil
	}
	stored, err := base64.StdEncoding.DecodeString(rec.Signature)
	if err != nil || !bytes.Equal(stored, rawSig) {
		return nil, false, nil
	}
	return copySigAndEnv(rec), true, nil
}

// GetSignature 按签名编号取出记录（用于验签/详情）。
func (s *Store) GetSignature(sigID string) (*SignatureRecord, bool, error) {
	id := NormalizeSigID(sigID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return nil, false, err
	}
	rec, ok := s.state.Sigs[id]
	if !ok {
		return nil, false, nil
	}
	return copySigAndEnv(rec), true, nil
}

// ListSignatures 返回某用户最近的签名记录（按创建时间倒序）。
func (s *Store) ListSignatures(ownerUID int64, limit int) ([]*SignatureRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return nil, err
	}
	out := make([]*SignatureRecord, 0)
	for _, rec := range s.state.Sigs {
		if rec.OwnerUID != ownerUID {
			continue
		}
		out = append(out, copySigAndEnv(rec))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].SigID > out[j].SigID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
