package core

import (
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	KeyTrustStrict = "strict" // 必须显式信任公钥指纹
	KeyTrustTOFU   = "tofu"   // 首次信任：首次验签通过后自动记录信任
	KeyTrustOff    = "off"    // 宽松：不校验信任（不推荐）

	ReplayStrict = "strict" // 一次性使用 + 有效期校验
	ReplayOff    = "off"    // 只校验有效期，不记录已使用

	DefaultTTLSeconds int64 = 86400                 // 24 小时
	MaxTTLSeconds     int64 = 100 * 365 * 24 * 3600 // 自定义有效期上限 100 年
	TTLInfinite       int64 = -1                    // 永久有效：信封 ExpiresAt=0，重放记录不自动过期

	ExternalIndependent = "independent" // 独立：仅本插件可验签的自定义信封
	ExternalCompatible  = "compatible"  // 兼容：输出标准 detached 签名 + SPKI PEM 公钥，可外部验证

	FileNameSignedInclude = "include" // 文件名纳入签名范围（默认）
	FileNameSignedExclude = "exclude" // 文件名不纳入签名范围：改名不改内容仍可通过

	ImageModeStrong = "strong" // 图片强签名：逐字节完整性强验签（默认）
	ImageModeWeak   = "weak"   // 图片弱派生匹配：签入视觉参考，只做弱视觉匹配
	ImageModeHybrid = "hybrid" // 混合：先强签名验证，失败后回退弱派生匹配并明确标注
)

// ScopeSettings 是群聊/私聊作用域内的签名安全设置。
type ScopeSettings struct {
	HashAlg        string `json:"hash_alg,omitempty"`
	Prehash        string `json:"prehash,omitempty"`
	KeyTrust       string `json:"key_trust,omitempty"`
	Replay         string `json:"replay,omitempty"`
	TTLSeconds     int64  `json:"ttl_seconds,omitempty"`
	ExternalCompat string `json:"external_compat,omitempty"`
	FileNameSigned string `json:"filename_signed,omitempty"`
	ImageMode      string `json:"image_mode,omitempty"`
}

// DefaultScopeSettings 返回默认设置。
func DefaultScopeSettings() ScopeSettings {
	return ScopeSettings{
		HashAlg:        HashSHA256,
		Prehash:        PrehashLegacy,
		KeyTrust:       KeyTrustStrict,
		Replay:         ReplayStrict,
		TTLSeconds:     DefaultTTLSeconds,
		ExternalCompat: ExternalIndependent,
		FileNameSigned: FileNameSignedInclude,
		ImageMode:      ImageModeStrong,
	}
}

// NormalizeImageMode 规范化图片签名模式：强签名 / 弱派生匹配 / 混合。
func NormalizeImageMode(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "strong", "强签名", "强", "strong-image":
		return ImageModeStrong, nil
	case "weak", "弱派生匹配", "弱匹配", "弱派生", "弱":
		return ImageModeWeak, nil
	case "hybrid", "混合", "混合模式", "混合签名", "strong+weak":
		return ImageModeHybrid, nil
	default:
		return "", fmt.Errorf("不支持的图片签名模式 %q（可选：强签名 / 弱派生匹配 / 混合）", s)
	}
}

// NormalizeFileNameSigned 规范化「文件名是否纳入签名范围」设置。
func NormalizeFileNameSigned(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "include", "纳入", "包含", "开启", "on", "true", "是":
		return FileNameSignedInclude, nil
	case "exclude", "不纳入", "不包含", "排除", "关闭", "off", "false", "否":
		return FileNameSignedExclude, nil
	default:
		return "", fmt.Errorf("不支持的文件名签名选项 %q（可选：纳入 / 不纳入）", s)
	}
}

// NormalizeExternalCompat 规范化外部兼容设置。
func NormalizeExternalCompat(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "independent", "独立", "本插件", "plugin":
		return ExternalIndependent, nil
	case "compatible", "兼容", "external", "外部兼容":
		return ExternalCompatible, nil
	default:
		return "", fmt.Errorf("不支持的外部兼容选项 %q（可选：独立 / 兼容）", s)
	}
}

// NormalizeKeyTrust 规范化密钥信任策略。
func NormalizeKeyTrust(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "strict", "严格":
		return KeyTrustStrict, nil
	case "tofu", "首次信任", "首次":
		return KeyTrustTOFU, nil
	case "off", "宽松", "关闭", "不校验":
		return KeyTrustOff, nil
	default:
		return "", fmt.Errorf("不支持的密钥信任策略 %q（可选：严格 / 首次信任 / 宽松）", s)
	}
}

// NormalizeReplay 规范化重放保护策略。
func NormalizeReplay(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "strict", "on", "开启", "严格":
		return ReplayStrict, nil
	case "off", "关闭", "宽松":
		return ReplayOff, nil
	default:
		return "", fmt.Errorf("不支持的重放保护选项 %q（可选：开启 / 关闭）", s)
	}
}

// Normalize 填充默认值并校验设置。
func (s *ScopeSettings) Normalize() error {
	def := DefaultScopeSettings()
	h, err := NormalizeHashAlg(s.HashAlg)
	if err != nil {
		if strings.TrimSpace(s.HashAlg) == "" {
			h = def.HashAlg
		} else {
			return err
		}
	}
	pre, err := NormalizePrehash(s.Prehash)
	if err != nil {
		if strings.TrimSpace(s.Prehash) == "" {
			pre = def.Prehash
		} else {
			return err
		}
	}
	trust, err := NormalizeKeyTrust(s.KeyTrust)
	if err != nil {
		if strings.TrimSpace(s.KeyTrust) == "" {
			trust = def.KeyTrust
		} else {
			return err
		}
	}
	replay, err := NormalizeReplay(s.Replay)
	if err != nil {
		if strings.TrimSpace(s.Replay) == "" {
			replay = def.Replay
		} else {
			return err
		}
	}
	ttl := s.TTLSeconds
	if ttl == 0 {
		ttl = def.TTLSeconds
	}
	if ttl != TTLInfinite && (ttl < 60 || ttl > MaxTTLSeconds) {
		return fmt.Errorf("有效期需要为 1 分钟到 %d 年之间，或设置无限期", MaxTTLSeconds/(365*86400))
	}
	compatMode, err := NormalizeExternalCompat(s.ExternalCompat)
	if err != nil {
		if strings.TrimSpace(s.ExternalCompat) == "" {
			compatMode = def.ExternalCompat
		} else {
			return err
		}
	}
	fileNameSigned, err := NormalizeFileNameSigned(s.FileNameSigned)
	if err != nil {
		if strings.TrimSpace(s.FileNameSigned) == "" {
			fileNameSigned = def.FileNameSigned
		} else {
			return err
		}
	}
	imageMode, err := NormalizeImageMode(s.ImageMode)
	if err != nil {
		if strings.TrimSpace(s.ImageMode) == "" {
			imageMode = def.ImageMode
		} else {
			return err
		}
	}
	s.HashAlg, s.Prehash, s.KeyTrust, s.Replay, s.TTLSeconds, s.ExternalCompat, s.FileNameSigned, s.ImageMode = h, pre, trust, replay, ttl, compatMode, fileNameSigned, imageMode
	return nil
}

// TrustedKey 是某用户显式信任的公钥绑定记录。
type TrustedKey struct {
	Fingerprint string `json:"fingerprint"`
	KeyID       string `json:"key_id,omitempty"`
	Algorithm   string `json:"algorithm,omitempty"`
	AddedAt     int64  `json:"added_at"`
}

// GetSettings 返回指定作用域的设置（无记录或加载失败时返回错误；缺省字段自动补默认值）。
func (s *Store) GetSettings(scopeID int64) (ScopeSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return ScopeSettings{}, err
	}
	def := DefaultScopeSettings()
	key := strconv.FormatInt(scopeID, 10)
	if stored := s.state.Settings[key]; stored != nil {
		def = *stored
	}
	if err := def.Normalize(); err != nil {
		// 存储内容损坏时退回默认值，不让验签/签名流程崩溃。
		return DefaultScopeSettings(), nil
	}
	return def, nil
}

// SaveSettings 保存指定作用域的设置。
func (s *Store) SaveSettings(scopeID int64, cfg ScopeSettings) error {
	if err := cfg.Normalize(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return err
	}
	if s.state.Settings == nil {
		s.state.Settings = map[string]*ScopeSettings{}
	}
	key := strconv.FormatInt(scopeID, 10)
	copyCfg := cfg
	old, hadOld := s.state.Settings[key]
	s.state.Settings[key] = &copyCfg
	if err := s.saveLocked(); err != nil {
		if hadOld {
			s.state.Settings[key] = old
		} else {
			delete(s.state.Settings, key)
		}
		return err
	}
	return nil
}

func validFingerprint(fp string) bool {
	if len(fp) != 16 {
		return false
	}
	_, err := hex.DecodeString(fp)
	return err == nil
}

func ensureTrustMapsLocked(s *Store) {
	if s.state.Trusted == nil {
		s.state.Trusted = map[string]map[string]*TrustedKey{}
	}
}

// TrustKey 为用户个人信任列表添加/更新一条公钥指纹信任记录。
//
// keyID/algorithm 可为空；若提供 keyID，则同一用户下该 keyID 不能绑定不同指纹。
func (s *Store) TrustKey(ownerUID int64, fingerprint, keyID, algorithm string) error {
	fp := NormalizeFingerprint(fingerprint)
	if !validFingerprint(fp) {
		return errors.New("公钥指纹格式非法（应为 16 位十六进制）")
	}
	kid := NormalizeKeyID(keyID)
	if kid != "" && !validKeyID(kid) {
		return errors.New("密钥编号格式非法（应形如 K + 12 位十六进制）")
	}
	alg := strings.ToLower(strings.TrimSpace(algorithm))
	owner := strconv.FormatInt(ownerUID, 10)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return err
	}
	ensureTrustMapsLocked(s)
	if s.state.Trusted[owner] == nil {
		s.state.Trusted[owner] = map[string]*TrustedKey{}
	}
	list := s.state.Trusted[owner]
	// 检查同一 keyID 是否已绑定到另一个指纹。
	if kid != "" {
		for otherFP, ent := range list {
			if ent.KeyID == kid && otherFP != fp {
				return fmt.Errorf("密钥编号 %s 已绑定到指纹 %s，不能再绑定到 %s", kid, otherFP, fp)
			}
		}
	}
	if old, ok := list[fp]; ok {
		if old.KeyID != "" && kid != "" && old.KeyID != kid {
			return fmt.Errorf("指纹 %s 已绑定到密钥编号 %s，不能改为 %s", fp, old.KeyID, kid)
		}
		if kid != "" {
			old.KeyID = kid
		}
		if alg != "" {
			old.Algorithm = alg
		}
		if old.KeyID == "" && kid == "" {
			old.KeyID = ""
		}
		old.AddedAt = time.Now().Unix()
	} else {
		list[fp] = &TrustedKey{Fingerprint: fp, KeyID: kid, Algorithm: alg, AddedAt: time.Now().Unix()}
	}
	if err := s.saveLocked(); err != nil {
		return err
	}
	return nil
}

func validKeyID(kid string) bool {
	if len(kid) != 13 || kid[0] != 'K' {
		return false
	}
	_, err := hex.DecodeString(kid[1:])
	return err == nil
}

// UntrustKey 按指纹或密钥编号移除用户信任记录。
func (s *Store) UntrustKey(ownerUID int64, query string) error {
	q := strings.ToUpper(strings.TrimSpace(query))
	if q == "" {
		return errors.New("请提供要取消信任的公钥指纹或密钥编号")
	}
	owner := strconv.FormatInt(ownerUID, 10)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return err
	}
	if s.state.Trusted == nil {
		return errors.New("信任列表为空")
	}
	list := s.state.Trusted[owner]
	removed := false
	for fp, ent := range list {
		if fp == q || (ent.KeyID != "" && ent.KeyID == q) {
			delete(list, fp)
			removed = true
		}
	}
	if !removed {
		return fmt.Errorf("信任列表中找不到 %s", q)
	}
	return s.saveLocked()
}

// ListTrusted 返回用户个人信任的公钥记录（按添加时间倒序）。
func (s *Store) ListTrusted(ownerUID int64) ([]*TrustedKey, error) {
	owner := strconv.FormatInt(ownerUID, 10)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return nil, err
	}
	list := s.state.Trusted[owner]
	out := make([]*TrustedKey, 0, len(list))
	for _, ent := range list {
		c := *ent
		out = append(out, &c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AddedAt != out[j].AddedAt {
			return out[i].AddedAt > out[j].AddedAt
		}
		return out[i].Fingerprint < out[j].Fingerprint
	})
	return out, nil
}

// IsTrusted 判断某用户是否信任给定公钥指纹/密钥编号。
// conflict=true 表示密钥编号与已信任的指纹发生冲突（疑似密钥替换）。
func (s *Store) IsTrusted(ownerUID int64, fingerprint, keyID string) (trusted bool, conflict bool, err error) {
	fp := NormalizeFingerprint(fingerprint)
	kid := NormalizeKeyID(keyID)
	owner := strconv.FormatInt(ownerUID, 10)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return false, false, err
	}
	list := s.state.Trusted[owner]
	if kid != "" {
		for otherFP, ent := range list {
			if ent.KeyID == kid && otherFP != fp {
				return false, true, nil
			}
		}
	}
	if ent, ok := list[fp]; ok {
		if ent.KeyID != "" && kid != "" && ent.KeyID != kid {
			return false, true, nil
		}
		return true, false, nil
	}
	return false, false, nil
}

// IsSignatureUsed 查询某用户是否在指定作用域已经使用过该签名编号（用于防重放）。
// 重放保护粒度为「作用域 + 验签用户 + 签名编号」：同一作用域内每个用户对同一个 .sig
// 各自可以成功验签一次，不同用户互不影响；不同作用域之间也互相独立。
func (s *Store) IsSignatureUsed(scopeID int64, userID int64, sigID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return false, err
	}
	key := replayKey(scopeID, userID, sigID)
	exp, ok := s.state.Used[key]
	if !ok {
		return false, nil
	}
	if exp > 0 && exp <= time.Now().Unix() {
		return false, nil
	}
	return true, nil
}

func replayKey(scopeID, userID int64, sigID string) string {
	return strconv.FormatInt(scopeID, 10) + ":" + strconv.FormatInt(userID, 10) + ":" + NormalizeSigID(sigID)
}

// MarkSignatureUsed 原子标记某用户已在指定作用域对签名编号使用一次；若该用户已使用过则返回 true。
// 会自动清理已过期的使用记录（不影响其他用户/作用域），永久签名记录（expiresAt=0）不会被清理。
func (s *Store) MarkSignatureUsed(scopeID int64, userID int64, sigID string, expiresAt int64, now int64) (alreadyUsed bool, err error) {
	key := replayKey(scopeID, userID, sigID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureLoadedLocked(); err != nil {
		return false, err
	}
	if s.state.Used == nil {
		s.state.Used = map[string]int64{}
	}
	for k, exp := range s.state.Used {
		if exp > 0 && exp <= now {
			delete(s.state.Used, k)
		}
	}
	if _, ok := s.state.Used[key]; ok {
		return true, nil
	}
	s.state.Used[key] = expiresAt
	if err := s.saveLocked(); err != nil {
		delete(s.state.Used, key)
		return false, err
	}
	return false, nil
}
