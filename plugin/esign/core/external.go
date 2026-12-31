package core

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"

	"gosuda.org/pqc/sign/mldsa"
	pqcslh "gosuda.org/pqc/sign/slhdsa"
	"gosuda.org/pqc/x509key"
)

// SignExternal 生成外部兼容签名：
//   - Ed25519 / ML-DSA / SLH-DSA 使用标准 pure 模式直接对原始文件字节签名；
//   - ECDSA / RSA-PSS 使用所选 SHA-256/384/512 对原始文件字节做标准哈希签名；
//   - Signature 是标准 detached 签名字节（Base64 存在信封内部记录中）；
//   - 不生成插件专用元数据签名，外部验证器只需要原始文件、原始签名字节、标准公钥。
//
// 元数据/时间/nonce 仍保存在机器人服务端记录中，供本插件验签时做策略检查；
// 但外部验证器只验证原始文件签名，不验证这些插件元数据。
func SignExternal(key *KeyRecord, fileName, contentType, hashAlg string, data []byte, issuedAt, expiresAt int64, nonce string) (*Envelope, error) {
	alg, pub, priv, err := keyMaterial(key)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("empty file")
	}
	hname, err := NormalizeHashAlg(hashAlg)
	if err != nil {
		return nil, err
	}
	if issuedAt <= 0 || expiresAt < 0 || (expiresAt > 0 && expiresAt <= issuedAt) {
		return nil, errors.New("签发时间或过期时间非法")
	}
	if len(nonce) != 32 {
		return nil, errors.New("nonce 非法")
	}
	if strings.TrimSpace(fileName) == "" {
		return nil, errors.New("缺少文件名元数据")
	}
	sig, err := externalSign(alg.ID, priv, data, hname)
	if err != nil {
		return nil, err
	}
	if len(sig) == 0 {
		return nil, errors.New("empty external signature")
	}
	digest, size, err := HashBytesWithAlg(data, hname)
	if err != nil {
		return nil, err
	}
	return &Envelope{
		Format:         EnvelopeFormat,
		Mode:           ModeExternal,
		Prehash:        PrehashLegacy,
		HashAlg:        hname,
		Algorithm:      alg.ID,
		KeyID:          key.KeyID,
		KeyFingerprint: Fingerprint(pub),
		PublicKey:      base64.StdEncoding.EncodeToString(pub),
		FileName:       fileName,
		ContentType:    NormalizeMediaType(contentType),
		FileSize:       size,
		Digest:         digest,
		Signature:      base64.StdEncoding.EncodeToString(sig),
		IssuedAt:       issuedAt,
		ExpiresAt:      expiresAt,
		Nonce:          strings.ToLower(nonce),
	}, nil
}

func externalSign(algID string, priv, data []byte, hashAlg string) ([]byte, error) {
	alg, ok := Lookup(algID)
	if !ok {
		return nil, fmt.Errorf("不支持的签名算法 %q", algID)
	}
	switch {
	case algID == "ed25519":
		if len(priv) != ed25519.PrivateKeySize {
			return nil, fmt.Errorf("ed25519 private key length = %d", len(priv))
		}
		return ed25519.Sign(ed25519.PrivateKey(priv), data), nil
	case strings.HasPrefix(algID, "ml-dsa-"), strings.HasPrefix(algID, "slh-dsa-"):
		return alg.Sign(priv, data)
	case strings.HasPrefix(algID, "ecdsa-"):
		keyAny, err := x509.ParsePKCS8PrivateKey(priv)
		if err != nil {
			return nil, err
		}
		k, ok := keyAny.(*ecdsa.PrivateKey)
		if !ok {
			return nil, errors.New("private key is not ECDSA")
		}
		digest, err := sumWithHash(hashAlg, data)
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
		ch, err := cryptoHashOf(hashAlg)
		if err != nil {
			return nil, err
		}
		digest, err := sumWithHash(hashAlg, data)
		if err != nil {
			return nil, err
		}
		return rsa.SignPSS(rand.Reader, k, ch, digest, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: ch})
	default:
		return nil, fmt.Errorf("算法 %s 不支持外部兼容签名", algID)
	}
}

func externalVerify(algID string, pub, data, sig []byte, hashAlg string) (bool, error) {
	alg, ok := Lookup(algID)
	if !ok {
		return false, fmt.Errorf("不支持的签名算法 %q", algID)
	}
	switch {
	case algID == "ed25519":
		if len(pub) != ed25519.PublicKeySize {
			return false, fmt.Errorf("ed25519 public key length = %d", len(pub))
		}
		return ed25519.Verify(ed25519.PublicKey(pub), data, sig), nil
	case strings.HasPrefix(algID, "ml-dsa-"), strings.HasPrefix(algID, "slh-dsa-"):
		return alg.Verify(pub, data, sig)
	case strings.HasPrefix(algID, "ecdsa-"):
		keyAny, err := x509.ParsePKIXPublicKey(pub)
		if err != nil {
			return false, err
		}
		k, ok := keyAny.(*ecdsa.PublicKey)
		if !ok {
			return false, errors.New("public key is not ECDSA")
		}
		digest, err := sumWithHash(hashAlg, data)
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
		ch, err := cryptoHashOf(hashAlg)
		if err != nil {
			return false, err
		}
		digest, err := sumWithHash(hashAlg, data)
		if err != nil {
			return false, err
		}
		return rsa.VerifyPSS(k, ch, digest, sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash, Hash: ch}) == nil, nil
	default:
		return false, fmt.Errorf("算法 %s 不支持外部兼容验签", algID)
	}
}

// MarshalPublicKeyPEM 导出标准 SubjectPublicKeyInfo PEM（PUBLIC KEY）公钥，
// 可被 OpenSSL、Go crypto/x509、gosuda x509key 等外部工具读取。
func MarshalPublicKeyPEM(algID string, pub []byte) ([]byte, error) {
	alg, ok := Lookup(algID)
	if !ok {
		return nil, fmt.Errorf("不支持的签名算法 %q", algID)
	}
	switch {
	case strings.HasPrefix(algID, "ml-dsa-"):
		params, ok := map[string]mldsa.Parameters{
			"ml-dsa-44": mldsa.MLDSA44(), "ml-dsa-65": mldsa.MLDSA65(), "ml-dsa-87": mldsa.MLDSA87(),
		}[algID]
		if !ok {
			return nil, errors.New("不支持的 ML-DSA 参数")
		}
		pk, err := mldsa.NewPublicKey(params, pub)
		if err != nil {
			return nil, err
		}
		return x509key.MarshalPublicKeyPEM(pk)
	case strings.HasPrefix(algID, "slh-dsa-"):
		var params pqcslh.Parameters
		switch algID {
		case "slh-dsa-sha2-128s":
			params = pqcslh.SLHDSASHA2_128s()
		case "slh-dsa-sha2-128f":
			params = pqcslh.SLHDSASHA2_128f()
		default:
			return nil, errors.New("不支持的 SLH-DSA 参数")
		}
		pk, err := pqcslh.NewPublicKey(params, pub)
		if err != nil {
			return nil, err
		}
		return x509key.MarshalPublicKeyPEM(pk)
	default:
		// Ed25519 / ECDSA / RSA：Go 标准库可生成 PKIX DER，再包 PEM PUBLIC KEY。
		var der []byte
		var err error
		if alg.ID == "ed25519" {
			if len(pub) != ed25519.PublicKeySize {
				return nil, fmt.Errorf("ed25519 public key length = %d", len(pub))
			}
			der, err = x509.MarshalPKIXPublicKey(ed25519.PublicKey(pub))
		} else {
			// ECDSA / RSA 公钥存储的是 PKIX DER 字节。
			der = pub
		}
		if err != nil {
			return nil, err
		}
		return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
	}
}
