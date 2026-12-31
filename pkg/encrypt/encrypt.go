package encrypt

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
)

const (
	Prefix = "v1:"
	EnvKey = "EG_PII_KEY"
)

var errKeyMissing = fmt.Errorf("PII 密钥未配置（Nacos piiKey 或环境变量 %s）", EnvKey)

// ErrDecrypt 加密字段解密失败的哨兵错误，供上层 errors.Is 区分"数据损坏"与其他错误。
var ErrDecrypt = errors.New("encrypt: decrypt failed")

var (
	mu        sync.RWMutex
	globalKey []byte
)

// SetKey 设置全局加密密钥（从 Nacos 配置注入）。空值清除，回退到环境变量。
func SetKey(k string) {
	mu.Lock()
	defer mu.Unlock()
	if k == "" {
		globalKey = nil
		return
	}
	h := sha256.Sum256([]byte(k))
	globalKey = h[:]
}

func Encrypt(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	key, err := loadKey()
	if err != nil {
		return "", err
	}
	return encryptWithKey(plain, key)
}

func encryptWithKey(plain string, key []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return Prefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt 解密带 v1: 前缀的密文。非密文（无前缀）返回错误，
// 明文兼容逻辑由调用方（EncryptedString.Scan）判断前缀处理。
func Decrypt(s string) (string, error) {
	if !strings.HasPrefix(s, Prefix) {
		return "", errors.New("encrypt: missing v1: prefix")
	}
	key, err := loadKey()
	if err != nil {
		return "", err
	}
	return decryptWithKey(s, key)
}

func decryptWithKey(s string, key []byte) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, Prefix))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("invalid ciphertext")
	}
	nonce, sealed := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, sealed, nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func loadKey() ([]byte, error) {
	mu.RLock()
	gk := globalKey
	mu.RUnlock()
	if len(gk) == 32 {
		return gk, nil
	}
	k := os.Getenv(EnvKey)
	if k == "" {
		return nil, errKeyMissing
	}
	h := sha256.Sum256([]byte(k))
	return h[:], nil
}

// ValidateKey 启动时校验加密密钥已配置，避免运行时写路径静默失败。
func ValidateKey() error {
	_, err := loadKey()
	return err
}

// Rotate rewrites a value using an explicitly provided old and new key. It does
// not change the process-global runtime key. Values authenticated by the new
// key are already migrated; plaintext is encrypted as well. Any malformed or
// unauthenticated v1 ciphertext is an error, never treated as plaintext.
func Rotate(value, oldSecret, newSecret string) (result string, changed bool, err error) {
	if strings.TrimSpace(oldSecret) == "" || len(strings.TrimSpace(newSecret)) < 32 || oldSecret == newSecret {
		return "", false, errors.New("invalid old/new PII rotation keys")
	}
	if value == "" {
		return value, false, nil
	}
	oldKey := sha256.Sum256([]byte(oldSecret))
	newKey := sha256.Sum256([]byte(newSecret))
	plain := value
	if strings.HasPrefix(value, Prefix) {
		if _, err := decryptWithKey(value, newKey[:]); err == nil {
			return value, false, nil
		}
		var decryptErr error
		plain, decryptErr = decryptWithKey(value, oldKey[:])
		if decryptErr != nil {
			return "", false, ErrDecrypt
		}
	}
	result, err = encryptWithKey(plain, newKey[:])
	return result, err == nil, err
}
