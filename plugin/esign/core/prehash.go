package core

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"errors"
	"fmt"
	"hash"
	"strings"

	circlEd25519 "github.com/cloudflare/circl/sign/ed25519"
	"github.com/cloudflare/circl/sign/slhdsa"
	pqc "gosuda.org/pqc"
	"gosuda.org/pqc/sign/mldsa"
)

const (
	PrehashLegacy   = "legacy"   // 兼容：pure 算法直接签 v2 规范化元数据消息（旧版逻辑）
	PrehashStandard = "standard" // 标准 prehash：HashML-DSA / HashSLH-DSA / Ed25519ph / 标准 ECDSA-RSA

	// PrehashContext 是标准 prehash 使用的固定上下文，用于域分隔。
	PrehashContext = "nanobot-filesign-v2"

	HashSHA256 = "sha256"
	HashSHA384 = "sha384"
	HashSHA512 = "sha512"
)

// NormalizeHashAlg 接受 sha256/sha384/sha512 以及 SHA-256/SHA-384/SHA-512 等写法。
func NormalizeHashAlg(s string) (string, error) {
	n := strings.ToLower(strings.TrimSpace(s))
	n = strings.ReplaceAll(n, "-", "")
	n = strings.ReplaceAll(n, "_", "")
	switch n {
	case "sha256", "256":
		return HashSHA256, nil
	case "sha384", "384":
		return HashSHA384, nil
	case "sha512", "512":
		return HashSHA512, nil
	default:
		return "", fmt.Errorf("不支持的摘要算法 %q（可选 SHA-256 / SHA-384 / SHA-512）", s)
	}
}

// NormalizePrehash 接受 legacy/兼容 与 standard/标准。
func NormalizePrehash(s string) (string, error) {
	n := strings.ToLower(strings.TrimSpace(s))
	switch n {
	case "", "legacy", "兼容", "pure":
		return PrehashLegacy, nil
	case "standard", "std", "标准", "prehash", "hashml-dsa", "hashslh-dsa":
		return PrehashStandard, nil
	default:
		return "", fmt.Errorf("不支持的 prehash 模式 %q（可选 标准 / 兼容）", s)
	}
}

// HashSize 返回摘要算法的字节长度。
func HashSize(hashAlg string) (int, error) {
	norm, err := NormalizeHashAlg(hashAlg)
	if err != nil {
		return 0, err
	}
	switch norm {
	case HashSHA256:
		return sha256.Size, nil
	case HashSHA384:
		return sha512.Size384, nil
	default:
		return sha512.Size, nil
	}
}

// NewHash 返回对应摘要的 hash.Hash。
func NewHash(hashAlg string) (hash.Hash, error) {
	norm, err := NormalizeHashAlg(hashAlg)
	if err != nil {
		return nil, err
	}
	switch norm {
	case HashSHA256:
		return sha256.New(), nil
	case HashSHA384:
		return sha512.New384(), nil
	default:
		return sha512.New(), nil
	}
}

func cryptoHashOf(hashAlg string) (crypto.Hash, error) {
	norm, err := NormalizeHashAlg(hashAlg)
	if err != nil {
		return 0, err
	}
	switch norm {
	case HashSHA256:
		return crypto.SHA256, nil
	case HashSHA384:
		return crypto.SHA384, nil
	default:
		return crypto.SHA512, nil
	}
}

func sumWithHash(hashAlg string, data []byte) ([]byte, error) {
	h, err := NewHash(hashAlg)
	if err != nil {
		return nil, err
	}
	_, _ = h.Write(data)
	return h.Sum(nil), nil
}

func circlSLHID(algID string) (slhdsa.ID, bool) {
	switch algID {
	case "slh-dsa-sha2-128s":
		return slhdsa.SHA2_128s, true
	case "slh-dsa-sha2-128f":
		return slhdsa.SHA2_128f, true
	default:
		return 0, false
	}
}

// signManifest 对规范化元数据消息签名：legacy 用 pure 签名算法，standard 用各算法标准 prehash。
func signManifest(algID string, priv, manifest []byte, prehash, hashAlg string) ([]byte, error) {
	alg, ok := Lookup(algID)
	if !ok {
		return nil, fmt.Errorf("不支持的签名算法 %q", algID)
	}
	pre, err := NormalizePrehash(prehash)
	if err != nil {
		return nil, err
	}
	if pre == PrehashLegacy {
		return alg.Sign(priv, manifest)
	}
	// standard prehash
	hname, err := NormalizeHashAlg(hashAlg)
	if err != nil {
		return nil, err
	}
	switch {
	case algID == "ed25519":
		// RFC 8032 Ed25519ph：标准固定使用 SHA-512（内部处理），带固定 context。
		if len(priv) != circlEd25519.PrivateKeySize {
			return nil, fmt.Errorf("ed25519 private key length = %d", len(priv))
		}
		sig := circlEd25519.SignPh(circlEd25519.PrivateKey(priv), manifest, PrehashContext)
		if len(sig) == 0 {
			return nil, errors.New("ed25519ph signing failed")
		}
		return sig, nil
	case strings.HasPrefix(algID, "ml-dsa-"):
		params, ok := map[string]mldsa.Parameters{
			"ml-dsa-44": mldsa.MLDSA44(),
			"ml-dsa-65": mldsa.MLDSA65(),
			"ml-dsa-87": mldsa.MLDSA87(),
		}[algID]
		if !ok {
			return nil, fmt.Errorf("不支持的 ML-DSA 参数集 %q", algID)
		}
		sk, err := mldsa.NewPrivateKeyFromExpanded(params, priv)
		if err != nil {
			return nil, fmt.Errorf("加载 ML-DSA 私钥失败: %w", err)
		}
		defer sk.Destroy()
		ch, err := cryptoHashOf(hname)
		if err != nil {
			return nil, err
		}
		opts := &pqc.SignOptions{Context: PrehashContext, Hash: ch}
		sig, err := sk.SignMessage(rand.Reader, manifest, opts)
		if err != nil {
			return nil, fmt.Errorf("HashML-DSA 签名失败: %w", err)
		}
		return sig, nil
	case strings.HasPrefix(algID, "slh-dsa-"):
		sid, ok := circlSLHID(algID)
		if !ok {
			return nil, fmt.Errorf("不支持的 SLH-DSA 参数集 %q", algID)
		}
		ch, err := cryptoHashOf(hname)
		if err != nil {
			return nil, err
		}
		ph, err := slhdsa.NewPreHashWithHash(ch)
		if err != nil {
			return nil, fmt.Errorf("HashSLH-DSA prehash 初始化失败: %w", err)
		}
		if _, err := ph.Write(manifest); err != nil {
			return nil, err
		}
		msg, err := ph.BuildMessage()
		if err != nil {
			return nil, fmt.Errorf("HashSLH-DSA prehash 失败: %w", err)
		}
		sk := slhdsa.PrivateKey{ID: sid}
		if err := sk.UnmarshalBinary(priv); err != nil {
			return nil, fmt.Errorf("加载 SLH-DSA 私钥失败: %w", err)
		}
		sig, err := slhdsa.SignRandomized(&sk, rand.Reader, msg, []byte(PrehashContext))
		if err != nil {
			return nil, fmt.Errorf("HashSLH-DSA 签名失败: %w", err)
		}
		return sig, nil
	case strings.HasPrefix(algID, "ecdsa-"):
		keyAny, err := x509.ParsePKCS8PrivateKey(priv)
		if err != nil {
			return nil, err
		}
		k, ok := keyAny.(*ecdsa.PrivateKey)
		if !ok {
			return nil, errors.New("private key is not ECDSA")
		}
		digest, err := sumWithHash(hname, manifest)
		if err != nil {
			return nil, err
		}
		return ecdsa.SignASN1(rand.Reader, k, digest)
	case strings.HasPrefix(algID, "rsa-pss-"):
		keyAny, err := x509.ParsePKCS8PrivateKey(priv)
		if err != nil {
			return nil, err
		}
		k, ok := keyAny.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("private key is not RSA")
		}
		ch, err := cryptoHashOf(hname)
		if err != nil {
			return nil, err
		}
		digest, err := sumWithHash(hname, manifest)
		if err != nil {
			return nil, err
		}
		return rsa.SignPSS(rand.Reader, k, ch, digest, &rsa.PSSOptions{
			SaltLength: rsa.PSSSaltLengthEqualsHash,
			Hash:       ch,
		})
	default:
		return nil, fmt.Errorf("算法 %s 不支持标准 prehash 模式", algID)
	}
}

// verifyManifest 验证规范化元数据消息的签名，prehash 逻辑与 signManifest 对称。
func verifyManifest(algID string, pub, manifest, sig []byte, prehash, hashAlg string) (bool, error) {
	alg, ok := Lookup(algID)
	if !ok {
		return false, fmt.Errorf("不支持的签名算法 %q", algID)
	}
	pre, err := NormalizePrehash(prehash)
	if err != nil {
		return false, err
	}
	if pre == PrehashLegacy {
		return alg.Verify(pub, manifest, sig)
	}
	hname, err := NormalizeHashAlg(hashAlg)
	if err != nil {
		return false, err
	}
	switch {
	case algID == "ed25519":
		if len(pub) != circlEd25519.PublicKeySize {
			return false, fmt.Errorf("ed25519 public key length = %d", len(pub))
		}
		return circlEd25519.VerifyPh(circlEd25519.PublicKey(pub), manifest, sig, PrehashContext), nil
	case strings.HasPrefix(algID, "ml-dsa-"):
		params, ok := map[string]mldsa.Parameters{
			"ml-dsa-44": mldsa.MLDSA44(),
			"ml-dsa-65": mldsa.MLDSA65(),
			"ml-dsa-87": mldsa.MLDSA87(),
		}[algID]
		if !ok {
			return false, fmt.Errorf("不支持的 ML-DSA 参数集 %q", algID)
		}
		pk, err := mldsa.NewPublicKey(params, pub)
		if err != nil {
			return false, fmt.Errorf("加载 ML-DSA 公钥失败: %w", err)
		}
		ch, err := cryptoHashOf(hname)
		if err != nil {
			return false, err
		}
		opts := &pqc.SignOptions{Context: PrehashContext, Hash: ch}
		if err := mldsa.Verify(pk, manifest, sig, opts); err != nil {
			return false, nil
		}
		return true, nil
	case strings.HasPrefix(algID, "slh-dsa-"):
		sid, ok := circlSLHID(algID)
		if !ok {
			return false, fmt.Errorf("不支持的 SLH-DSA 参数集 %q", algID)
		}
		ch, err := cryptoHashOf(hname)
		if err != nil {
			return false, err
		}
		ph, err := slhdsa.NewPreHashWithHash(ch)
		if err != nil {
			return false, err
		}
		if _, err := ph.Write(manifest); err != nil {
			return false, err
		}
		msg, err := ph.BuildMessage()
		if err != nil {
			return false, err
		}
		pk := slhdsa.PublicKey{ID: sid}
		if err := pk.UnmarshalBinary(pub); err != nil {
			return false, fmt.Errorf("加载 SLH-DSA 公钥失败: %w", err)
		}
		return slhdsa.Verify(&pk, msg, sig, []byte(PrehashContext)), nil
	case strings.HasPrefix(algID, "ecdsa-"):
		keyAny, err := x509.ParsePKIXPublicKey(pub)
		if err != nil {
			return false, err
		}
		k, ok := keyAny.(*ecdsa.PublicKey)
		if !ok {
			return false, errors.New("public key is not ECDSA")
		}
		digest, err := sumWithHash(hname, manifest)
		if err != nil {
			return false, err
		}
		return ecdsa.VerifyASN1(k, digest, sig), nil
	case strings.HasPrefix(algID, "rsa-pss-"):
		keyAny, err := x509.ParsePKIXPublicKey(pub)
		if err != nil {
			return false, err
		}
		k, ok := keyAny.(*rsa.PublicKey)
		if !ok {
			return false, errors.New("public key is not RSA")
		}
		ch, err := cryptoHashOf(hname)
		if err != nil {
			return false, err
		}
		digest, err := sumWithHash(hname, manifest)
		if err != nil {
			return false, err
		}
		return rsa.VerifyPSS(k, ch, digest, sig, &rsa.PSSOptions{
			SaltLength: rsa.PSSSaltLengthEqualsHash,
			Hash:       ch,
		}) == nil, nil
	default:
		return false, fmt.Errorf("算法 %s 不支持标准 prehash 模式", algID)
	}
}
