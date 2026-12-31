package core

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// EnvelopeFormat 是当前 v2 签名文件格式：绑定元数据、摘要算法、prehash、时间与 nonce。
	EnvelopeFormat = "nanobot-filesign/v2"
	// LegacyEnvelopeFormat 是旧版 v1 格式：只绑定内容摘要/大小（file 模式为整文件），没有元数据/时间/nonce。
	LegacyEnvelopeFormat = "nanobot-filesign/v1"
	// PublicKeyFormat 是公钥文件的格式标识。
	PublicKeyFormat = "nanobot-filesign-public-key/v1"

	DigestDomain = "nanobot-filesign/v1"

	ModeHash     = "hash"
	ModeFile     = "file"
	ModeExternal = "external" // 外部兼容：Signature 是标准算法对原始文件字节的签名（无插件元数据签名）
)

// Envelope 是自包含的分离式签名信封（可保存为 .sig 文件）。
//
// v2 签名绑定内容与元数据：
//   - Mode=hash：签名对象是规范化元数据清单（含文件名、媒体类型、大小、摘要、时间、nonce）；
//   - Mode=file：Signature 是对完整文件字节的 pure 签名，MetadataSignature 是对元数据清单的签名；
//   - Prehash=legacy 时清单用 pure 算法签名；Prehash=standard 时使用
//     HashML-DSA / HashSLH-DSA / Ed25519ph（经典 ECDSA/RSA 用所选摘要的标准哈希签名）。
//
// 旧版 v1 信封仍可解析、验签，但不具备 v2 的元数据/时间/重放保护。
type Envelope struct {
	Format            string `json:"format"`
	Mode              string `json:"mode,omitempty"`     // hash | file
	Prehash           string `json:"prehash,omitempty"`  // legacy | standard
	HashAlg           string `json:"hash_alg,omitempty"` // sha256 | sha384 | sha512
	Algorithm         string `json:"algorithm"`
	KeyID             string `json:"key_id,omitempty"`
	KeyFingerprint    string `json:"key_fingerprint,omitempty"`
	PublicKey         string `json:"public_key"` // base64(StdEncoding)
	FileName          string `json:"file_name,omitempty"`
	ContentType       string `json:"content_type,omitempty"`
	FileSize          int64  `json:"file_size"`
	Digest            string `json:"digest,omitempty"`
	SHA256            string `json:"sha256,omitempty"`             // v1 内容摘要字段（v2 写入 Digest）
	Signature         string `json:"signature"`                    // base64；v2 hash=清单签名，v2 file=整文件签名
	MetadataSignature string `json:"metadata_signature,omitempty"` // v2 file 模式的元数据清单签名
	IssuedAt          int64  `json:"issued_at,omitempty"`
	ExpiresAt         int64  `json:"expires_at,omitempty"`
	Nonce             string `json:"nonce,omitempty"`
	// 签名溯源信息（可选；独立模式下纳入元数据签名保护）。
	SignerUID     int64  `json:"signer_uid,omitempty"`
	SignerName    string `json:"signer_name,omitempty"`
	SignGroupID   int64  `json:"sign_group_id,omitempty"`
	SignGroupName string `json:"sign_group_name,omitempty"`
	// FileNameSigned 为 nil（旧签名/默认）或 true 表示文件名纳入签名范围；
	// false 表示文件名不纳入签名范围（改名后仍可验签）。
	FileNameSigned *bool `json:"file_name_signed,omitempty"`
	// 图片弱派生匹配（仅图片签名流程使用；不影响强签名逐字节校验路径）。
	ImageMatchMode string `json:"image_match_mode,omitempty"` // weak | hybrid
	VisualAlg      string `json:"visual_alg,omitempty"`
	VisualDigest   string `json:"visual_digest,omitempty"` // sha256(visual_data 原始字节)
	VisualData     string `json:"visual_data,omitempty"`   // base64 视觉参考数据
}

// IsFileNameSigned 返回文件名是否纳入签名保护范围（默认纳入）。
func (e *Envelope) IsFileNameSigned() bool {
	return e == nil || e.FileNameSigned == nil || *e.FileNameSigned
}

// SignatureRecord 是机器人服务端保存的签名索引项。
type SignatureRecord struct {
	SigID     string `json:"sig_id"`
	OwnerUID  int64  `json:"owner_uid"`
	CreatedAt int64  `json:"created_at"`
	Envelope
}

// PublicKeyFile 是导出的公钥文件内容（可公开分享）。
type PublicKeyFile struct {
	Format      string `json:"format"`
	KeyID       string `json:"key_id"`
	Algorithm   string `json:"algorithm"`
	Label       string `json:"label,omitempty"`
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
	CreatedAt   int64  `json:"created_at"`
}

// signedManifest 是 v2 被元数据签名覆盖的规范化内容。
type signedManifest struct {
	Domain         string `json:"domain"`
	Mode           string `json:"mode"`
	Prehash        string `json:"prehash"`
	HashAlg        string `json:"hash_alg"`
	Algorithm      string `json:"algorithm"`
	KeyID          string `json:"key_id"`
	KeyFingerprint string `json:"key_fingerprint"`
	FileName       string `json:"file_name"`
	ContentType    string `json:"content_type"`
	FileSize       int64  `json:"file_size"`
	Digest         string `json:"digest"`
	IssuedAt       int64  `json:"issued_at"`
	ExpiresAt      int64  `json:"expires_at"`
	Nonce          string `json:"nonce"`
	SignerUID      int64  `json:"signer_uid,omitempty"`
	SignerName     string `json:"signer_name,omitempty"`
	SignGroupID    int64  `json:"sign_group_id,omitempty"`
	SignGroupName  string `json:"sign_group_name,omitempty"`
	FileNameSigned *bool  `json:"file_name_signed,omitempty"`
	ImageMatchMode string `json:"image_match_mode,omitempty"`
	VisualAlg      string `json:"visual_alg,omitempty"`
	VisualDigest   string `json:"visual_digest,omitempty"`
}

// ManifestBytes 返回 v2 规范化元数据清单的确定性 JSON 字节。
func (e *Envelope) ManifestBytes() []byte {
	fileName := e.FileName
	var flag *bool
	if !e.IsFileNameSigned() {
		// 文件名不纳入签名范围：清单中置空并显式标记 false；旧签名/默认纳入时
		// 两个字段均省略，保持与历史签名清单字节完全兼容。
		fileName = ""
		f := false
		flag = &f
	}
	m := signedManifest{
		Domain:         EnvelopeFormat,
		Mode:           e.Mode,
		Prehash:        e.Prehash,
		HashAlg:        e.HashAlg,
		Algorithm:      e.Algorithm,
		KeyID:          e.KeyID,
		KeyFingerprint: e.KeyFingerprint,
		FileName:       fileName,
		ContentType:    e.ContentType,
		FileSize:       e.FileSize,
		Digest:         e.Digest,
		IssuedAt:       e.IssuedAt,
		ExpiresAt:      e.ExpiresAt,
		Nonce:          e.Nonce,
		SignerUID:      e.SignerUID,
		SignerName:     e.SignerName,
		SignGroupID:    e.SignGroupID,
		SignGroupName:  e.SignGroupName,
		FileNameSigned: flag,
		ImageMatchMode: e.ImageMatchMode,
		VisualAlg:      e.VisualAlg,
		VisualDigest:   e.VisualDigest,
	}
	raw, _ := json.Marshal(&m)
	return raw
}

// NormalizeMediaType 统一媒体类型的大小写与首尾空白；只影响元数据比较。
func NormalizeMediaType(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// HashBytes 返回 SHA-256（小写十六进制）和字节数（旧接口，保留兼容）。
func HashBytes(data []byte) (string, int64) {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), int64(len(data))
}

// HashBytesWithAlg 按指定摘要算法计算十六进制摘要与字节数。
func HashBytesWithAlg(data []byte, hashAlg string) (string, int64, error) {
	digest, err := sumWithHash(hashAlg, data)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(digest), int64(len(data)), nil
}

// DigestMessage 构造 v1 旧版被签名的消息（仅旧信封兼容使用）。
func DigestMessage(algorithm, sha256Hex string, size int64) []byte {
	return []byte(DigestDomain + "\nalgorithm=" + strings.ToLower(algorithm) +
		"\nsha256=" + strings.ToLower(sha256Hex) +
		"\nsize=" + strconv.FormatInt(size, 10) + "\n")
}

// Fingerprint 返回公钥原始字节的 SHA-256 前 16 位十六进制指纹（大写）。
func Fingerprint(pub []byte) string {
	sum := sha256.Sum256(pub)
	return strings.ToUpper(hex.EncodeToString(sum[:8]))
}

// SigIDFromSignature 由签名原始字节派生的短编号（S + 12 位十六进制）。
func SigIDFromSignature(sig []byte) string {
	sum := sha256.Sum256(sig)
	return "S" + strings.ToUpper(hex.EncodeToString(sum[:6]))
}

func NormalizeKeyID(id string) string { return strings.ToUpper(strings.TrimSpace(id)) }
func NormalizeSigID(id string) string { return strings.ToUpper(strings.TrimSpace(id)) }
func NormalizeFingerprint(fp string) string {
	return strings.ToUpper(strings.TrimSpace(fp))
}

// EffectiveMode 返回签名的有效模式：旧信封没有 mode 字段时按 hash 处理。
func (e *Envelope) EffectiveMode() string {
	if e == nil {
		return ModeHash
	}
	switch strings.ToLower(strings.TrimSpace(e.Mode)) {
	case ModeExternal:
		return ModeExternal
	case ModeFile:
		return ModeFile
	default:
		return ModeHash
	}
}

// EffectiveHashAlg 返回内容摘要算法：旧信封或空值按 sha256 处理。
func (e *Envelope) EffectiveHashAlg() string {
	if e == nil {
		return HashSHA256
	}
	norm, err := NormalizeHashAlg(e.HashAlg)
	if err != nil {
		return HashSHA256
	}
	return norm
}

// EffectivePrehash 返回有效 prehash 模式：旧信封或空值按 legacy 处理。
func (e *Envelope) EffectivePrehash() string {
	if e == nil {
		return PrehashLegacy
	}
	pre, err := NormalizePrehash(e.Prehash)
	if err != nil {
		return PrehashLegacy
	}
	return pre
}

// ContentDigest 返回信封记录的内容摘要（v2 用 Digest，v1 用 SHA256）。
func (e *Envelope) ContentDigest() string {
	if e == nil {
		return ""
	}
	if strings.TrimSpace(e.Digest) != "" {
		return strings.ToLower(strings.TrimSpace(e.Digest))
	}
	return strings.ToLower(strings.TrimSpace(e.SHA256))
}

// Normalize 规范化信封中的大小写、默认值与 v1→v2 兼容字段（不改变签名值）。
func (e *Envelope) Normalize() {
	e.Format = strings.TrimSpace(e.Format)
	if e.Format == "" {
		e.Format = LegacyEnvelopeFormat
	}
	e.Mode = strings.ToLower(strings.TrimSpace(e.Mode))
	if e.Mode == "" {
		e.Mode = ModeHash
	}
	e.Algorithm = strings.ToLower(strings.TrimSpace(e.Algorithm))
	e.KeyID = strings.ToUpper(strings.TrimSpace(e.KeyID))
	e.KeyFingerprint = NormalizeFingerprint(e.KeyFingerprint)
	e.FileName = strings.TrimSpace(e.FileName)
	e.ContentType = NormalizeMediaType(e.ContentType)
	e.PublicKey = strings.TrimSpace(e.PublicKey)
	e.Signature = strings.TrimSpace(e.Signature)
	e.MetadataSignature = strings.TrimSpace(e.MetadataSignature)
	e.SHA256 = strings.ToLower(strings.TrimSpace(e.SHA256))
	e.Digest = strings.ToLower(strings.TrimSpace(e.Digest))
	e.Nonce = strings.ToLower(strings.TrimSpace(e.Nonce))
	e.SignerName = strings.TrimSpace(e.SignerName)
	e.SignGroupName = strings.TrimSpace(e.SignGroupName)
	e.ImageMatchMode = strings.ToLower(strings.TrimSpace(e.ImageMatchMode))
	e.VisualAlg = strings.ToLower(strings.TrimSpace(e.VisualAlg))
	e.VisualDigest = strings.ToLower(strings.TrimSpace(e.VisualDigest))
	e.VisualData = strings.TrimSpace(e.VisualData)
	if e.HashAlg == "" {
		e.HashAlg = HashSHA256
	}
	if e.Prehash == "" {
		e.Prehash = PrehashLegacy
	}
	e.HashAlg = strings.ToLower(strings.TrimSpace(e.HashAlg))
	e.Prehash = strings.ToLower(strings.TrimSpace(e.Prehash))
	if e.Format == LegacyEnvelopeFormat {
		// 旧信封固定使用 SHA-256 内容摘要和 legacy pure 签名。
		e.HashAlg = HashSHA256
		e.Prehash = PrehashLegacy
		e.Digest = e.SHA256
	}
}

// MarshalEnvelope 把信封编码为可保存为 .sig 的缩进 JSON（末尾带换行）。
func MarshalEnvelope(env *Envelope) ([]byte, error) {
	raw, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// ParseEnvelope 解析并校验一个 .sig 文件的内容（结构合法，不验证文件内容）。
//
// 返回的 Envelope 已 Normalize；v1 与 v2 均可接受。
func ParseEnvelope(data []byte) (*Envelope, *Algorithm, []byte, []byte, error) {
	if len(data) == 0 {
		return nil, nil, nil, nil, errors.New("签名文件为空")
	}
	if len(data) > 2<<20 {
		return nil, nil, nil, nil, errors.New("签名文件过大")
	}
	var env Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("签名文件不是合法 JSON: %w", err)
	}
	env.Normalize()
	legacy := env.Format == LegacyEnvelopeFormat
	if !legacy && env.Format != EnvelopeFormat {
		return nil, nil, nil, nil, fmt.Errorf("不支持的签名文件格式: %q", env.Format)
	}
	if env.Mode != ModeHash && env.Mode != ModeFile && env.Mode != ModeExternal {
		return nil, nil, nil, nil, fmt.Errorf("不支持的签名模式: %q（支持 hash / file / external）", env.Mode)
	}
	if env.Prehash != PrehashLegacy && env.Prehash != PrehashStandard {
		return nil, nil, nil, nil, fmt.Errorf("不支持的 prehash 模式: %q（支持 legacy / standard）", env.Prehash)
	}
	alg, ok := Lookup(env.Algorithm)
	if !ok {
		return nil, nil, nil, nil, fmt.Errorf("不支持的签名算法: %q", env.Algorithm)
	}
	if env.FileSize < 0 {
		return nil, nil, nil, nil, errors.New("签名文件中的文件大小非法")
	}
	hashName, err := NormalizeHashAlg(env.HashAlg)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("签名文件中的摘要算法非法: %v", err)
	}
	env.HashAlg = hashName
	hashSize, _ := HashSize(hashName)
	digestHex := env.ContentDigest()
	if len(digestHex) != hashSize*2 {
		return nil, nil, nil, nil, fmt.Errorf("内容摘要长度与 %s 不匹配", hashName)
	}
	if _, err := hex.DecodeString(digestHex); err != nil {
		return nil, nil, nil, nil, errors.New("内容摘要不是合法十六进制")
	}
	pub, err := base64.StdEncoding.DecodeString(env.PublicKey)
	if err != nil || len(pub) == 0 {
		return nil, nil, nil, nil, errors.New("签名文件中的公钥不是合法 base64")
	}
	if err := alg.ValidatePublicKey(pub); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("签名文件中的公钥无效: %w", err)
	}
	sig, err := base64.StdEncoding.DecodeString(env.Signature)
	if err != nil || len(sig) == 0 {
		return nil, nil, nil, nil, errors.New("签名文件中的签名不是合法 base64")
	}
	if alg.SignatureBytes > 0 && len(sig) != alg.SignatureBytes {
		return nil, nil, nil, nil, fmt.Errorf("签名长度不符合 %s: got %d want %d", alg.ID, len(sig), alg.SignatureBytes)
	}
	if !legacy {
		if env.KeyFingerprint == "" {
			return nil, nil, nil, nil, errors.New("签名文件缺少公钥指纹")
		}
		if env.KeyFingerprint != Fingerprint(pub) {
			return nil, nil, nil, nil, errors.New("签名文件中的公钥指纹与公钥不匹配")
		}
		if env.IssuedAt <= 0 || env.ExpiresAt < 0 || (env.ExpiresAt > 0 && env.ExpiresAt <= env.IssuedAt) {
			return nil, nil, nil, nil, errors.New("签名文件中的签发/过期时间非法")
		}
		if len(env.Nonce) != 32 {
			return nil, nil, nil, nil, errors.New("签名文件中的 nonce 非法（需 16 字节十六进制）")
		}
		if _, err := hex.DecodeString(env.Nonce); err != nil {
			return nil, nil, nil, nil, errors.New("签名文件中的 nonce 不是十六进制")
		}
		if env.ImageMatchMode != "" && env.ImageMatchMode != ImageModeWeak && env.ImageMatchMode != ImageModeHybrid {
			return nil, nil, nil, nil, fmt.Errorf("不支持的图片签名模式: %q", env.ImageMatchMode)
		}
		if env.VisualAlg != "" || env.VisualDigest != "" || env.VisualData != "" || env.ImageMatchMode != "" {
			if env.ImageMatchMode != ImageModeWeak && env.ImageMatchMode != ImageModeHybrid {
				return nil, nil, nil, nil, errors.New("视觉签名缺少合法的 image_match_mode")
			}
			if env.VisualAlg != VisualAlgThumbNCC {
				return nil, nil, nil, nil, fmt.Errorf("不支持的视觉参考算法: %q", env.VisualAlg)
			}
			if _, _, _, verr := decodeVisualPayload(env.VisualData); verr != nil {
				return nil, nil, nil, nil, fmt.Errorf("签名文件中的视觉参考非法: %w", verr)
			}
			vraw, derr := base64.StdEncoding.DecodeString(env.VisualData)
			if derr != nil {
				return nil, nil, nil, nil, errors.New("签名文件中的视觉参考不是合法 base64")
			}
			vsum := sha256.Sum256(vraw)
			if env.VisualDigest != hex.EncodeToString(vsum[:]) {
				return nil, nil, nil, nil, errors.New("签名文件中的视觉参考摘要不匹配")
			}
		}
		if env.Mode == ModeFile {
			if env.MetadataSignature == "" {
				return nil, nil, nil, nil, errors.New("整文件签名缺少元数据签名")
			}
			msig, err := base64.StdEncoding.DecodeString(env.MetadataSignature)
			if err != nil || len(msig) == 0 {
				return nil, nil, nil, nil, errors.New("元数据签名不是合法 base64")
			}
			if alg.SignatureBytes > 0 && len(msig) != alg.SignatureBytes {
				return nil, nil, nil, nil, fmt.Errorf("元数据签名长度不符合 %s", alg.ID)
			}
		}
	}
	return &env, alg, pub, sig, nil
}

// RandomNonce 生成 16 字节随机 nonce（小写十六进制 32 字符）。
func RandomNonce() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// SignParams 是 v2 签名所需的全部内容与元数据。
type SignParams struct {
	Key             *KeyRecord
	Mode            string
	Prehash         string
	HashAlg         string
	FileName        string
	ContentType     string
	FileSize        int64
	Digest          string // hash 模式必填；file 模式可不填由 data 计算
	Data            []byte // file 模式必填（整文件模式需要完整文件字节）
	IssuedAt        int64
	ExpiresAt       int64
	Nonce           string
	SignerUID       int64
	SignerName      string
	SignGroupID     int64
	SignGroupName   string
	ExcludeFileName bool   // true：文件名不纳入签名范围
	ImageMatchMode  string // weak | hybrid（图片弱派生匹配）；空=强签名
	VisualAlg       string
	VisualDigest    string
	VisualData      string
}

// SignArtifact 生成 v2 信封：元数据清单 + 内容摘要 + 时间/nonce 全部纳入签名保护。
func SignArtifact(p SignParams) (*Envelope, error) {
	alg, pub, priv, err := keyMaterial(p.Key)
	if err != nil {
		return nil, err
	}
	mode := strings.ToLower(strings.TrimSpace(p.Mode))
	if mode != ModeHash && mode != ModeFile {
		return nil, fmt.Errorf("不支持的签名模式 %q（外部兼容模式请使用 SignExternal）", p.Mode)
	}
	pre, err := NormalizePrehash(p.Prehash)
	if err != nil {
		return nil, err
	}
	hashAlg, err := NormalizeHashAlg(p.HashAlg)
	if err != nil {
		return nil, err
	}
	if p.IssuedAt <= 0 || p.ExpiresAt < 0 || (p.ExpiresAt > 0 && p.ExpiresAt <= p.IssuedAt) {
		return nil, errors.New("签发时间或过期时间非法")
	}
	if len(p.Nonce) != 32 {
		return nil, errors.New("nonce 非法")
	}
	if _, err := hex.DecodeString(p.Nonce); err != nil {
		return nil, errors.New("nonce 不是十六进制")
	}
	if strings.TrimSpace(p.FileName) == "" {
		return nil, errors.New("缺少文件名元数据")
	}
	var fileNameSigned *bool
	if p.ExcludeFileName {
		f := false
		fileNameSigned = &f
	}
	envelope := &Envelope{
		Format:         EnvelopeFormat,
		Mode:           mode,
		Prehash:        pre,
		HashAlg:        hashAlg,
		Algorithm:      alg.ID,
		KeyID:          p.Key.KeyID,
		KeyFingerprint: Fingerprint(pub),
		PublicKey:      base64.StdEncoding.EncodeToString(pub),
		FileName:       p.FileName,
		ContentType:    NormalizeMediaType(p.ContentType),
		FileSize:       p.FileSize,
		IssuedAt:       p.IssuedAt,
		ExpiresAt:      p.ExpiresAt,
		Nonce:          strings.ToLower(p.Nonce),
		SignerUID:      p.SignerUID,
		SignerName:     p.SignerName,
		SignGroupID:    p.SignGroupID,
		SignGroupName:  p.SignGroupName,
		FileNameSigned: fileNameSigned,
		ImageMatchMode: strings.ToLower(strings.TrimSpace(p.ImageMatchMode)),
		VisualAlg:      strings.ToLower(strings.TrimSpace(p.VisualAlg)),
		VisualDigest:   strings.ToLower(strings.TrimSpace(p.VisualDigest)),
		VisualData:     strings.TrimSpace(p.VisualData),
	}
	if mode == ModeFile {
		if len(p.Data) == 0 {
			return nil, errors.New("整文件模式缺少文件内容")
		}
		if int64(len(p.Data)) != p.FileSize {
			return nil, errors.New("整文件模式文件大小不一致")
		}
		digest, size, err := HashBytesWithAlg(p.Data, hashAlg)
		if err != nil {
			return nil, err
		}
		if size != p.FileSize {
			return nil, errors.New("整文件模式文件大小不一致")
		}
		envelope.Digest = digest
		// 1) 整文件 raw pure 签名（标准 pure 模式可直接对文件字节校验）
		rawSig, err := alg.Sign(priv, p.Data)
		if err != nil {
			return nil, err
		}
		if len(rawSig) == 0 {
			return nil, errors.New("empty file signature")
		}
		envelope.Signature = base64.StdEncoding.EncodeToString(rawSig)
		// 2) 元数据清单签名（按 prehash 设置）
		metaSig, err := signManifest(alg.ID, priv, envelope.ManifestBytes(), pre, hashAlg)
		if err != nil {
			return nil, err
		}
		envelope.MetadataSignature = base64.StdEncoding.EncodeToString(metaSig)
		return envelope, nil
	}
	// hash 模式
	digestHex := strings.ToLower(strings.TrimSpace(p.Digest))
	hashSize, _ := HashSize(hashAlg)
	if len(digestHex) != hashSize*2 {
		return nil, fmt.Errorf("摘要长度与 %s 不匹配", hashAlg)
	}
	if _, err := hex.DecodeString(digestHex); err != nil {
		return nil, errors.New("摘要不是合法十六进制")
	}
	envelope.Digest = digestHex
	sig, err := signManifest(alg.ID, priv, envelope.ManifestBytes(), pre, hashAlg)
	if err != nil {
		return nil, err
	}
	if len(sig) == 0 {
		return nil, errors.New("empty signature")
	}
	envelope.Signature = base64.StdEncoding.EncodeToString(sig)
	return envelope, nil
}

// KeyMaterial 解码密钥记录中的公私钥（内部辅助）。
func keyMaterial(key *KeyRecord) (alg *Algorithm, pub, priv []byte, err error) {
	if key == nil {
		return nil, nil, nil, errors.New("nil key")
	}
	alg, ok := Lookup(key.Algorithm)
	if !ok {
		return nil, nil, nil, fmt.Errorf("不支持的签名算法: %q", key.Algorithm)
	}
	priv, err = base64.StdEncoding.DecodeString(key.PrivateKey)
	if err != nil || len(priv) == 0 {
		return nil, nil, nil, errors.New("private key storage is corrupt")
	}
	pub, err = base64.StdEncoding.DecodeString(key.PublicKey)
	if err != nil || len(pub) == 0 {
		return nil, nil, nil, errors.New("public key storage is corrupt")
	}
	return alg, pub, priv, nil
}

// SignDigest 兼容旧调用：使用 v2、sha256、legacy prehash、默认元数据生成 hash 信封。
func SignDigest(key *KeyRecord, fileName, sha256Hex string, size int64) (*Envelope, error) {
	now := time.Now().Unix()
	nonce, err := RandomNonce()
	if err != nil {
		return nil, err
	}
	return SignArtifact(SignParams{
		Key: key, Mode: ModeHash, Prehash: PrehashLegacy, HashAlg: HashSHA256,
		FileName: fileName, ContentType: "application/octet-stream", FileSize: size,
		Digest: sha256Hex, IssuedAt: now, ExpiresAt: now + 86400, Nonce: nonce,
	})
}

// SignData 兼容旧调用：计算 SHA-256 后生成 v2 hash 信封（默认元数据）。
func SignData(key *KeyRecord, fileName string, data []byte) (*Envelope, error) {
	hash, size := HashBytes(data)
	return SignDigest(key, fileName, hash, size)
}

// SignWholeFile 兼容旧调用：生成 v2 file 信封（默认元数据、legacy prehash）。
func SignWholeFile(key *KeyRecord, fileName string, data []byte) (*Envelope, error) {
	now := time.Now().Unix()
	nonce, err := RandomNonce()
	if err != nil {
		return nil, err
	}
	return SignArtifact(SignParams{
		Key: key, Mode: ModeFile, Prehash: PrehashLegacy, HashAlg: HashSHA256,
		FileName: fileName, ContentType: "application/octet-stream", FileSize: int64(len(data)),
		Data: data, IssuedAt: now, ExpiresAt: now + 86400, Nonce: nonce,
	})
}

// VerifyFlags 是 VerifyArtifact 的结果。
type VerifyFlags struct {
	Legacy        bool // 旧版 v1 信封：无时间戳/nonce/元数据保护
	ContentMatch  bool // 实际文件大小与摘要是否和信封一致
	MetadataMatch bool // 实际文件名/媒体类型是否与信封一致
	CryptoValid   bool // 签名校验是否通过（内容或元数据不匹配时通常不再计算）
}

// VerifyArtifact 验证信封与实际文件内容、文件名、媒体类型。
//
// hash 模式：data 可为 nil，只依赖 actualHash/actualSize；
// file 模式：必须传入完整文件 data。
func VerifyArtifact(env *Envelope, data []byte, actualHash string, actualSize int64, actualName, actualMediaType string) (VerifyFlags, error) {
	raw, merr := json.Marshal(env)
	if merr != nil {
		return VerifyFlags{}, merr
	}
	checked, alg, pub, sig, perr := ParseEnvelope(raw)
	if perr != nil {
		return VerifyFlags{}, perr
	}
	var res VerifyFlags
	actualHash = strings.ToLower(strings.TrimSpace(actualHash))
	actualName = strings.TrimSpace(actualName)
	actualMediaType = NormalizeMediaType(actualMediaType)

	if checked.Format == LegacyEnvelopeFormat {
		res.Legacy = true
		res.MetadataMatch = true // v1 未签元数据，不做元数据匹配要求
		if actualSize != checked.FileSize || actualHash != strings.ToLower(checked.SHA256) {
			return res, nil
		}
		res.ContentMatch = true
		if checked.Mode == ModeFile {
			if data == nil {
				return res, errors.New("整文件模式需要完整文件内容")
			}
			ok, err := alg.Verify(pub, data, sig)
			if err != nil {
				return res, err
			}
			res.CryptoValid = ok
			return res, nil
		}
		ok, err := alg.Verify(pub, DigestMessage(alg.ID, checked.SHA256, checked.FileSize), sig)
		if err != nil {
			return res, err
		}
		res.CryptoValid = ok
		return res, nil
	}

	// v2：文件名是否纳入签名范围由信封的 FileNameSigned 标志决定（默认纳入）；
	// 媒体类型始终纳入元数据校验。
	nameMatch := !checked.IsFileNameSigned() || actualName == checked.FileName
	res.MetadataMatch = nameMatch && actualMediaType == checked.ContentType
	if actualSize != checked.FileSize || actualHash != checked.Digest {
		return res, nil
	}
	res.ContentMatch = true
	if !res.MetadataMatch {
		return res, nil
	}
	if checked.Mode == ModeExternal {
		if data == nil {
			return res, errors.New("外部兼容模式需要完整文件内容")
		}
		ok, err := externalVerify(checked.Algorithm, pub, data, sig, checked.HashAlg)
		if err != nil {
			return res, err
		}
		res.CryptoValid = ok
		return res, nil
	}
	manifest := checked.ManifestBytes()
	if checked.Mode == ModeFile {
		if data == nil {
			return res, errors.New("整文件模式需要完整文件内容")
		}
		ok, err := alg.Verify(pub, data, sig)
		if err != nil {
			return res, err
		}
		if !ok {
			return res, nil
		}
		metaSig, err := base64.StdEncoding.DecodeString(checked.MetadataSignature)
		if err != nil || len(metaSig) == 0 {
			return res, errors.New("元数据签名无效")
		}
		ok2, err := verifyManifest(checked.Algorithm, pub, manifest, metaSig, checked.Prehash, checked.HashAlg)
		if err != nil {
			return res, err
		}
		res.CryptoValid = ok2
		return res, nil
	}
	ok, err := verifyManifest(checked.Algorithm, pub, manifest, sig, checked.Prehash, checked.HashAlg)
	if err != nil {
		return res, err
	}
	res.CryptoValid = ok
	return res, nil
}

// VerifyData 验证签名信封与完整文件内容；按信封元数据作为期望元数据，便于单元测试。
func VerifyData(env *Envelope, data []byte) (verified bool, contentMatch bool, err error) {
	raw, merr := json.Marshal(env)
	if merr != nil {
		return false, false, merr
	}
	checked, _, _, _, perr := ParseEnvelope(raw)
	if perr != nil {
		return false, false, perr
	}
	hash, size, err := HashBytesWithAlg(data, checked.EffectiveHashAlg())
	if err != nil {
		return false, false, err
	}
	res, err := VerifyArtifact(env, data, hash, size, checked.FileName, checked.ContentType)
	if err != nil {
		return false, false, err
	}
	return res.CryptoValid, res.ContentMatch && res.MetadataMatch, nil
}

// VerifyHash 验证 hash 模式信封（仅摘要+大小）；使用信封自身元数据作为期望值。
func VerifyHash(env *Envelope, actualHash string, actualSize int64) (verified bool, contentMatch bool, err error) {
	raw, merr := json.Marshal(env)
	if merr != nil {
		return false, false, merr
	}
	checked, _, _, _, perr := ParseEnvelope(raw)
	if perr != nil {
		return false, false, perr
	}
	if checked.Mode != ModeHash {
		return false, false, fmt.Errorf("签名模式不匹配：该签名是整文件模式（%s），不能按摘要模式验证", checked.Mode)
	}
	res, err := VerifyArtifact(env, nil, actualHash, actualSize, checked.FileName, checked.ContentType)
	if err != nil {
		return false, false, err
	}
	return res.CryptoValid, res.ContentMatch, nil
}

// VerifyWholeFile 验证整文件（file）模式信封；使用信封自身元数据作为期望值。
func VerifyWholeFile(env *Envelope, data []byte, actualHash string, actualSize int64) (verified bool, contentMatch bool, err error) {
	raw, merr := json.Marshal(env)
	if merr != nil {
		return false, false, merr
	}
	checked, _, _, _, perr := ParseEnvelope(raw)
	if perr != nil {
		return false, false, perr
	}
	if checked.Mode != ModeFile {
		return false, false, fmt.Errorf("签名模式不匹配：该签名是流式哈希模式（%s），不能按整文件模式验证", checked.Mode)
	}
	res, err := VerifyArtifact(env, data, actualHash, actualSize, checked.FileName, checked.ContentType)
	if err != nil {
		return false, false, err
	}
	return res.CryptoValid, res.ContentMatch, nil
}

// PublicKeyFileFromRecord 构造可导出的公钥文件内容。
func PublicKeyFileFromRecord(rec *KeyRecord) *PublicKeyFile {
	if rec == nil {
		return nil
	}
	pub, _ := base64.StdEncoding.DecodeString(rec.PublicKey)
	return &PublicKeyFile{
		Format:      PublicKeyFormat,
		KeyID:       rec.KeyID,
		Algorithm:   rec.Algorithm,
		Label:       rec.Label,
		PublicKey:   rec.PublicKey,
		Fingerprint: Fingerprint(pub),
		CreatedAt:   rec.CreatedAt,
	}
}
