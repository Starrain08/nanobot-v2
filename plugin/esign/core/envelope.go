package core

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	// EnvelopeFormat 是签名文件（.sig）的格式标识。
	EnvelopeFormat = "nanobot-filesign/v1"
	// PublicKeyFormat 是公钥文件的格式标识。
	PublicKeyFormat = "nanobot-filesign-public-key/v1"

	DigestDomain = "nanobot-filesign/v1"

	// ModeHash 是流式哈希模式：签名对象为「算法 ID + SHA-256 + 文件大小」规范化消息。
	ModeHash = "hash"
	// ModeFile 是整文件模式：直接把完整文件字节作为签名算法的消息。
	ModeFile = "file"
)

// Envelope 是自包含的分离式签名信封（可保存为 .sig 文件）。
//
// 签名对象不是原始文件字节，而是规范化后的摘要消息：
//
//	nanobot-filesign/v1
//	algorithm=<ID>
//	sha256=<文件SHA-256小写十六进制>
//	size=<文件字节数>
//
// 这样所有算法共享同一份文件摘要（大文件只需流式哈希一次），验证时也会重新
// 计算文件摘要并检查大小；任何字节、算法或大小变化都会导致验证失败。
type Envelope struct {
	Format    string `json:"format"`
	Mode      string `json:"mode,omitempty"` // hash（默认，兼容旧信封）| file
	Algorithm string `json:"algorithm"`
	KeyID     string `json:"key_id,omitempty"`
	PublicKey string `json:"public_key"` // base64(StdEncoding) 公钥原始字节
	FileName  string `json:"file_name,omitempty"`
	FileSize  int64  `json:"file_size"`
	SHA256    string `json:"sha256"`
	Signature string `json:"signature"` // base64(StdEncoding) 签名原始字节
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

// HashBytes 返回文件的 SHA-256（小写十六进制）和字节数。
func HashBytes(data []byte) (string, int64) {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), int64(len(data))
}

// DigestMessage 构造被签名的规范化摘要消息。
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
//
// 同一签名内容在任何机器人实例上都会得到同一个编号，便于外部 .sig 文件导入后
// 使用相同编号；签名算法（除确定性 Ed25519 外）每次签名不同，不会撞号。
func SigIDFromSignature(sig []byte) string {
	sum := sha256.Sum256(sig)
	return "S" + strings.ToUpper(hex.EncodeToString(sum[:6]))
}

// NormalizeKeyID 规范化用户输入的密钥编号。
func NormalizeKeyID(id string) string {
	return strings.ToUpper(strings.TrimSpace(id))
}

// NormalizeSigID 规范化用户输入的签名编号。
func NormalizeSigID(id string) string {
	return strings.ToUpper(strings.TrimSpace(id))
}

// EffectiveMode 返回签名的有效模式：旧信封没有 mode 字段时按 hash 处理。
func (e *Envelope) EffectiveMode() string {
	if e == nil {
		return ModeHash
	}
	if strings.ToLower(strings.TrimSpace(e.Mode)) == ModeFile {
		return ModeFile
	}
	return ModeHash
}

// Normalize 规范化信封中的大小写与空格（不改变签名原文）。
func (e *Envelope) Normalize() {
	e.Format = strings.TrimSpace(e.Format)
	e.Mode = strings.ToLower(strings.TrimSpace(e.Mode))
	if e.Mode == "" {
		e.Mode = ModeHash // 旧版信封没有 mode 字段，按哈希模式处理
	}
	e.Algorithm = strings.ToLower(strings.TrimSpace(e.Algorithm))
	e.KeyID = strings.ToUpper(strings.TrimSpace(e.KeyID))
	e.FileName = strings.TrimSpace(e.FileName)
	e.SHA256 = strings.ToLower(strings.TrimSpace(e.SHA256))
	e.PublicKey = strings.TrimSpace(e.PublicKey)
	e.Signature = strings.TrimSpace(e.Signature)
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
	if env.Format != EnvelopeFormat {
		return nil, nil, nil, nil, fmt.Errorf("不支持的签名文件格式: %q", env.Format)
	}
	if env.Mode != ModeHash && env.Mode != ModeFile {
		return nil, nil, nil, nil, fmt.Errorf("不支持的签名模式: %q（支持 hash 流式哈希 / file 整文件）", env.Mode)
	}
	alg, ok := Lookup(env.Algorithm)
	if !ok {
		return nil, nil, nil, nil, fmt.Errorf("不支持的签名算法: %q", env.Algorithm)
	}
	if env.FileSize < 0 {
		return nil, nil, nil, nil, errors.New("签名文件中的文件大小非法")
	}
	if len(env.SHA256) != sha256.Size*2 {
		return nil, nil, nil, nil, errors.New("签名文件中的 SHA-256 长度非法")
	}
	if _, err := hex.DecodeString(env.SHA256); err != nil {
		return nil, nil, nil, nil, errors.New("签名文件中的 SHA-256 不是十六进制")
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
	return &env, alg, pub, sig, nil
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

// SignDigest 用流式哈希摘要（文件 SHA-256 + 大小）生成 hash 模式信封。
func SignDigest(key *KeyRecord, fileName, sha256Hex string, size int64) (*Envelope, error) {
	alg, pub, priv, err := keyMaterial(key)
	if err != nil {
		return nil, err
	}
	sha256Hex = strings.ToLower(strings.TrimSpace(sha256Hex))
	if len(sha256Hex) != sha256.Size*2 {
		return nil, errors.New("invalid sha256 digest")
	}
	if _, err := hex.DecodeString(sha256Hex); err != nil {
		return nil, errors.New("invalid sha256 digest")
	}
	if size < 0 {
		return nil, errors.New("invalid file size")
	}
	sig, err := alg.Sign(priv, DigestMessage(alg.ID, sha256Hex, size))
	if err != nil {
		return nil, err
	}
	if len(sig) == 0 {
		return nil, errors.New("empty signature")
	}
	return &Envelope{
		Format:    EnvelopeFormat,
		Mode:      ModeHash,
		Algorithm: alg.ID,
		KeyID:     key.KeyID,
		PublicKey: base64.StdEncoding.EncodeToString(pub),
		FileName:  fileName,
		FileSize:  size,
		SHA256:    sha256Hex,
		Signature: base64.StdEncoding.EncodeToString(sig),
	}, nil
}

// SignData 兼容旧调用：计算文件 SHA-256 后生成 hash 模式信封。
func SignData(key *KeyRecord, fileName string, data []byte) (*Envelope, error) {
	hash, size := HashBytes(data)
	return SignDigest(key, fileName, hash, size)
}

// SignWholeFile 用整文件模式生成信封：直接把整个文件字节交给签名算法签名。
//
// 对 RSA/ECDSA 来说其内部仍会按标准对消息做哈希；对 Ed25519/ML-DSA/SLH-DSA
// 则是 pure 模式直接签完整文件消息。整文件模式需要调用方提供完整 data。
func SignWholeFile(key *KeyRecord, fileName string, data []byte) (*Envelope, error) {
	alg, pub, priv, err := keyMaterial(key)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("empty file")
	}
	hash, size := HashBytes(data)
	sig, err := alg.Sign(priv, data)
	if err != nil {
		return nil, err
	}
	if len(sig) == 0 {
		return nil, errors.New("empty signature")
	}
	return &Envelope{
		Format:    EnvelopeFormat,
		Mode:      ModeFile,
		Algorithm: alg.ID,
		KeyID:     key.KeyID,
		PublicKey: base64.StdEncoding.EncodeToString(pub),
		FileName:  fileName,
		FileSize:  size,
		SHA256:    hash,
		Signature: base64.StdEncoding.EncodeToString(sig),
	}, nil
}

// VerifyHash 验证 hash（流式哈希）模式信封；只依赖摘要和大小，不需要完整文件。
func VerifyHash(env *Envelope, actualHash string, actualSize int64) (verified bool, contentMatch bool, err error) {
	raw, merr := json.Marshal(env)
	if merr != nil {
		return false, false, merr
	}
	checked, alg, pub, sig, perr := ParseEnvelope(raw)
	if perr != nil {
		return false, false, perr
	}
	if checked.Mode != ModeHash {
		return false, false, fmt.Errorf("签名模式不匹配：该签名是整文件模式（%s），不能按摘要模式验证", checked.Mode)
	}
	actualHash = strings.ToLower(strings.TrimSpace(actualHash))
	if actualSize != checked.FileSize || actualHash != checked.SHA256 {
		return false, false, nil
	}
	ok, verr := alg.Verify(pub, DigestMessage(alg.ID, checked.SHA256, checked.FileSize), sig)
	if verr != nil {
		return false, true, verr
	}
	return ok, true, nil
}

// VerifyWholeFile 验证整文件（file）模式信封；必须提供完整文件内容和其摘要/大小。
// 先比较摘要与大小快速拒绝篡改，再用完整文件字节执行签名算法验证。
func VerifyWholeFile(env *Envelope, data []byte, actualHash string, actualSize int64) (verified bool, contentMatch bool, err error) {
	raw, merr := json.Marshal(env)
	if merr != nil {
		return false, false, merr
	}
	checked, alg, pub, sig, perr := ParseEnvelope(raw)
	if perr != nil {
		return false, false, perr
	}
	if checked.Mode != ModeFile {
		return false, false, fmt.Errorf("签名模式不匹配：该签名是流式哈希模式（%s），不能按整文件模式验证", checked.Mode)
	}
	actualHash = strings.ToLower(strings.TrimSpace(actualHash))
	if actualSize != checked.FileSize || actualHash != checked.SHA256 || int64(len(data)) != checked.FileSize {
		return false, false, nil
	}
	ok, verr := alg.Verify(pub, data, sig)
	if verr != nil {
		return false, true, verr
	}
	return ok, true, nil
}

// VerifyData 验证签名信封与完整文件内容；按信封 mode 自动选择 hash/file 验证路径。
func VerifyData(env *Envelope, data []byte) (verified bool, contentMatch bool, err error) {
	actualHash, actualSize := HashBytes(data)
	raw, merr := json.Marshal(env)
	if merr != nil {
		return false, false, merr
	}
	checked, _, _, _, perr := ParseEnvelope(raw)
	if perr != nil {
		return false, false, perr
	}
	if checked.Mode == ModeFile {
		return VerifyWholeFile(env, data, actualHash, actualSize)
	}
	return VerifyHash(env, actualHash, actualSize)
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
