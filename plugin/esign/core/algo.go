// Package core 实现文件/图片签名校验的算法适配、签名信封与密钥/签名持久化。
//
// 它不依赖 ZeroBot 或 control，便于独立单元测试；插件壳在上一级 esign 包。
package core

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/cloudflare/circl/sign/schemes"
)

// Algorithm 是一个可选择的非对称/后量子签名算法。
type Algorithm struct {
	ID      string // 指令里使用的规范 ID
	Display string // 展示名
	Family  string // 经典非对称 / 后量子
	Note    string // 算法说明
	// 预期密钥/签名长度（字节）；为 0 表示该算法签名为变长（如 ASN.1 ECDSA）。
	PublicKeyBytes int
	SignatureBytes int

	KeyGen            func() (pub, priv []byte, err error)
	Sign              func(priv, msg []byte) (sig []byte, err error)
	Verify            func(pub, msg, sig []byte) (bool, error)
	ValidatePublicKey func(pub []byte) error
}

var (
	algorithmOrder []*Algorithm
	algorithms     = map[string]*Algorithm{}
)

func register(a *Algorithm) {
	if a == nil || a.ID == "" {
		panic("esign: invalid algorithm registration")
	}
	id := strings.ToLower(a.ID)
	a.ID = id
	if _, exists := algorithms[id]; exists {
		panic("esign: duplicate algorithm " + id)
	}
	algorithms[id] = a
	algorithmOrder = append(algorithmOrder, a)
}

// Lookup 按 ID 查算法（大小写不敏感，下划线和空格可按连字符理解）。
func Lookup(id string) (*Algorithm, bool) {
	norm := strings.ToLower(strings.TrimSpace(id))
	norm = strings.ReplaceAll(norm, "_", "-")
	norm = strings.ReplaceAll(norm, " ", "-")
	a, ok := algorithms[norm]
	return a, ok
}

// ListAlgorithms 返回稳定顺序的全部算法：先经典非对称，再后量子。
func ListAlgorithms() []*Algorithm {
	out := make([]*Algorithm, len(algorithmOrder))
	copy(out, algorithmOrder)
	return out
}

func protectErr(err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("crypto panic: %v", r)
	}
}

func protectBoolErr(ok *bool, err *error) {
	if r := recover(); r != nil {
		*ok = false
		*err = fmt.Errorf("crypto panic: %v", r)
	}
}

// ---------- 经典非对称：Ed25519 / ECDSA / RSA-PSS ----------

func registerEd25519() {
	register(&Algorithm{
		ID:             "ed25519",
		Display:        "Ed25519",
		Family:         "经典非对称",
		Note:           "Edwards25519 曲线签名（RFC 8032）",
		PublicKeyBytes: ed25519.PublicKeySize,
		SignatureBytes: ed25519.SignatureSize,
		KeyGen: func() (pub, priv []byte, err error) {
			defer protectErr(&err)
			_, sk, gerr := ed25519.GenerateKey(rand.Reader)
			if gerr != nil {
				return nil, nil, gerr
			}
			return append([]byte(nil), sk.Public().(ed25519.PublicKey)...), append([]byte(nil), sk...), nil
		},
		Sign: func(priv, msg []byte) (sig []byte, err error) {
			defer protectErr(&err)
			if len(priv) != ed25519.PrivateKeySize {
				return nil, fmt.Errorf("ed25519 private key length = %d", len(priv))
			}
			return ed25519.Sign(ed25519.PrivateKey(priv), msg), nil
		},
		Verify: func(pub, msg, sig []byte) (ok bool, err error) {
			defer protectBoolErr(&ok, &err)
			if len(pub) != ed25519.PublicKeySize {
				return false, fmt.Errorf("ed25519 public key length = %d", len(pub))
			}
			return ed25519.Verify(ed25519.PublicKey(pub), msg, sig), nil
		},
		ValidatePublicKey: func(pub []byte) error {
			if len(pub) != ed25519.PublicKeySize {
				return fmt.Errorf("ed25519 public key length = %d, want %d", len(pub), ed25519.PublicKeySize)
			}
			return nil
		},
	})
}

func hashSHA256(data []byte) []byte {
	s := sha256.Sum256(data)
	return s[:]
}

func hashSHA384(data []byte) []byte {
	s := sha512.Sum384(data)
	return s[:]
}

func registerECDSA(id, display, note string, curve elliptic.Curve, hashFn func([]byte) []byte, pubBytes, sigBytes int) {
	register(&Algorithm{
		ID:             id,
		Display:        display,
		Family:         "经典非对称",
		Note:           note,
		PublicKeyBytes: pubBytes,
		SignatureBytes: sigBytes,
		KeyGen: func() (pub, priv []byte, err error) {
			defer protectErr(&err)
			k, gerr := ecdsa.GenerateKey(curve, rand.Reader)
			if gerr != nil {
				return nil, nil, gerr
			}
			pk, perr := x509.MarshalPKCS8PrivateKey(k)
			if perr != nil {
				return nil, nil, perr
			}
			pu, uerr := x509.MarshalPKIXPublicKey(&k.PublicKey)
			if uerr != nil {
				return nil, nil, uerr
			}
			return pu, pk, nil
		},
		Sign: func(priv, msg []byte) (sig []byte, err error) {
			defer protectErr(&err)
			keyAny, perr := x509.ParsePKCS8PrivateKey(priv)
			if perr != nil {
				return nil, perr
			}
			k, ok := keyAny.(*ecdsa.PrivateKey)
			if !ok {
				return nil, errors.New("private key is not ECDSA")
			}
			return ecdsa.SignASN1(rand.Reader, k, hashFn(msg))
		},
		Verify: func(pub, msg, sig []byte) (ok bool, err error) {
			defer protectBoolErr(&ok, &err)
			keyAny, perr := x509.ParsePKIXPublicKey(pub)
			if perr != nil {
				return false, perr
			}
			k, isECDSA := keyAny.(*ecdsa.PublicKey)
			if !isECDSA {
				return false, errors.New("public key is not ECDSA")
			}
			return ecdsa.VerifyASN1(k, hashFn(msg), sig), nil
		},
		ValidatePublicKey: func(pub []byte) error {
			keyAny, err := x509.ParsePKIXPublicKey(pub)
			if err != nil {
				return err
			}
			k, ok := keyAny.(*ecdsa.PublicKey)
			if !ok {
				return errors.New("public key is not ECDSA")
			}
			if k.Curve != curve {
				return fmt.Errorf("ECDSA curve mismatch: got %s want %s", k.Curve.Params().Name, curve.Params().Name)
			}
			return nil
		},
	})
}

func registerRSAPSS(id, display string, bits int, pubBytes, sigBytes int) {
	register(&Algorithm{
		ID:             id,
		Display:        display,
		Family:         "经典非对称",
		Note:           fmt.Sprintf("RSA-PSS（SHA-256，%d 位模数）", bits),
		PublicKeyBytes: pubBytes,
		SignatureBytes: sigBytes,
		KeyGen: func() (pub, priv []byte, err error) {
			defer protectErr(&err)
			k, gerr := rsa.GenerateKey(rand.Reader, bits)
			if gerr != nil {
				return nil, nil, gerr
			}
			pk, perr := x509.MarshalPKCS8PrivateKey(k)
			if perr != nil {
				return nil, nil, perr
			}
			pu, uerr := x509.MarshalPKIXPublicKey(&k.PublicKey)
			if uerr != nil {
				return nil, nil, uerr
			}
			return pu, pk, nil
		},
		Sign: func(priv, msg []byte) (sig []byte, err error) {
			defer protectErr(&err)
			keyAny, perr := x509.ParsePKCS8PrivateKey(priv)
			if perr != nil {
				return nil, perr
			}
			k, ok := keyAny.(*rsa.PrivateKey)
			if !ok {
				return nil, errors.New("private key is not RSA")
			}
			digest := sha256.Sum256(msg)
			return rsa.SignPSS(rand.Reader, k, crypto.SHA256, digest[:], &rsa.PSSOptions{
				SaltLength: rsa.PSSSaltLengthEqualsHash,
				Hash:       crypto.SHA256,
			})
		},
		Verify: func(pub, msg, sig []byte) (ok bool, err error) {
			defer protectBoolErr(&ok, &err)
			keyAny, perr := x509.ParsePKIXPublicKey(pub)
			if perr != nil {
				return false, perr
			}
			k, isRSA := keyAny.(*rsa.PublicKey)
			if !isRSA {
				return false, errors.New("public key is not RSA")
			}
			digest := sha256.Sum256(msg)
			return rsa.VerifyPSS(k, crypto.SHA256, digest[:], sig, &rsa.PSSOptions{
				SaltLength: rsa.PSSSaltLengthEqualsHash,
				Hash:       crypto.SHA256,
			}) == nil, nil
		},
		ValidatePublicKey: func(pub []byte) error {
			keyAny, err := x509.ParsePKIXPublicKey(pub)
			if err != nil {
				return err
			}
			k, ok := keyAny.(*rsa.PublicKey)
			if !ok {
				return errors.New("public key is not RSA")
			}
			if k.N.BitLen() != bits {
				return fmt.Errorf("RSA modulus bits = %d, want %d", k.N.BitLen(), bits)
			}
			return nil
		},
	})
}

// ---------- 后量子：CIRCL 提供的 ML-DSA（FIPS 204）与 SLH-DSA（FIPS 205） ----------

func registerCircl(id, display, note, schemeName string) {
	scheme := schemes.ByName(schemeName)
	if scheme == nil {
		panic("esign: CIRCL scheme not found: " + schemeName)
	}
	register(&Algorithm{
		ID:             id,
		Display:        display,
		Family:         "后量子",
		Note:           note,
		PublicKeyBytes: scheme.PublicKeySize(),
		SignatureBytes: scheme.SignatureSize(),
		KeyGen: func() (pub, priv []byte, err error) {
			defer protectErr(&err)
			pk, sk, gerr := scheme.GenerateKey()
			if gerr != nil {
				return nil, nil, gerr
			}
			pub, err = pk.MarshalBinary()
			if err != nil {
				return nil, nil, err
			}
			priv, err = sk.MarshalBinary()
			if err != nil {
				return nil, nil, err
			}
			return pub, priv, nil
		},
		Sign: func(priv, msg []byte) (sig []byte, err error) {
			defer protectErr(&err)
			sk, perr := scheme.UnmarshalBinaryPrivateKey(priv)
			if perr != nil {
				return nil, perr
			}
			sig = scheme.Sign(sk, msg, nil)
			if len(sig) == 0 {
				return nil, errors.New("signer returned empty signature")
			}
			return sig, nil
		},
		Verify: func(pub, msg, sig []byte) (ok bool, err error) {
			defer protectBoolErr(&ok, &err)
			pk, perr := scheme.UnmarshalBinaryPublicKey(pub)
			if perr != nil {
				return false, perr
			}
			return scheme.Verify(pk, msg, sig, nil), nil
		},
		ValidatePublicKey: func(pub []byte) error {
			if len(pub) != scheme.PublicKeySize() {
				return fmt.Errorf("%s public key length = %d, want %d", scheme.Name(), len(pub), scheme.PublicKeySize())
			}
			_, err := scheme.UnmarshalBinaryPublicKey(pub)
			return err
		},
	})
}

// 额外暴露 CIRCL 支持的签名方案名列表（仅测试/诊断用）。
func CirclSchemeNames() []string {
	all := schemes.All()
	out := make([]string, 0, len(all))
	for _, s := range all {
		out = append(out, s.Name())
	}
	sort.Strings(out)
	return out
}

func init() {
	registerEd25519()
	registerECDSA("ecdsa-p256", "ECDSA P-256", "NIST P-256 椭圆曲线 + SHA-256（ASN.1 DER 签名）", elliptic.P256(), hashSHA256, 91, 0)
	registerECDSA("ecdsa-p384", "ECDSA P-384", "NIST P-384 椭圆曲线 + SHA-384（ASN.1 DER 签名）", elliptic.P384(), hashSHA384, 120, 0)
	registerRSAPSS("rsa-pss-2048", "RSA-PSS 2048", 2048, 294, 256)
	registerRSAPSS("rsa-pss-3072", "RSA-PSS 3072", 3072, 422, 384)

	registerCircl("ml-dsa-44", "ML-DSA-44", "格密码签名（NIST FIPS 204，安全级别 2）", "ML-DSA-44")
	registerCircl("ml-dsa-65", "ML-DSA-65", "格密码签名（NIST FIPS 204，安全级别 3）", "ML-DSA-65")
	registerCircl("ml-dsa-87", "ML-DSA-87", "格密码签名（NIST FIPS 204，安全级别 5）", "ML-DSA-87")
	registerCircl("slh-dsa-sha2-128s", "SLH-DSA-SHA2-128s", "哈希签名（NIST FIPS 205，签名小但较慢）", "SLH-DSA-SHA2-128s")
	registerCircl("slh-dsa-sha2-128f", "SLH-DSA-SHA2-128f", "哈希签名（NIST FIPS 205，签名快但较大）", "SLH-DSA-SHA2-128f")
}
