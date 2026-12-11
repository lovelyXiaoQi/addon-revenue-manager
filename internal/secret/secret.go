// Package secret 负责把敏感数据（两步验证密钥、网易密码、网易 Cookie）加密后再落库。
//
// 每种用途从主密钥派生出各自的子密钥，并把用途同时作为认证数据，
// 所以一种用途的密文拿去当另一种用途解密会失败。
//
// 密文格式（子密钥 = HMAC-SHA256(主密钥, "arris/"+用途)，AES-256-GCM，"v1:" + URL 安全的 Base64）定了就不改：
// 库里已有的密文要一直解得开。
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"arris/internal/fileacl"
)

const tokenPrefix = "v1:"

// ErrDecrypt 表示密文被篡改、用途不符，或主密钥已经换过。
var ErrDecrypt = errors.New("无法解密：密文已损坏，或服务器密钥与加密时不同")

type Box struct {
	material []byte
}

// New 用给定的密钥材料创建 Box。材料至少 16 个字符，太短的多半是填错了。
func New(material string) (*Box, error) {
	material = strings.TrimSpace(material)
	if len(material) < 16 {
		return nil, errors.New("服务器密钥太短（至少 16 个字符），可用 openssl rand -base64 48 生成")
	}
	return &Box{material: []byte(material)}, nil
}

// 以前的 LoadOrCreate（没有密钥就生成一把）去掉了：库里已经有用旧密钥加密的数据时，悄悄生成的新密钥会让它们全部
// 解不开。要不要生成由调用方看过库里的数据之后决定（cmd/arris 的 keycheck.go），所以这里只分别提供 Load 和 Generate。

// 密钥从哪来（Load 的第二个返回值）。
const (
	FromEnv  = "env"  // 环境变量 ARRIS_SECRET_KEY
	FromFile = "file" // 数据目录里的 secret.key
)

// Load 优先用环境变量里的密钥，没有就读 keyFile。两样都没有时返回 nil, "", nil（不生成）。
func Load(envKey, keyFile string) (*Box, string, error) {
	if strings.TrimSpace(envKey) != "" {
		box, err := New(envKey)
		return box, FromEnv, err
	}
	data, err := os.ReadFile(keyFile)
	if err == nil {
		box, err := New(string(data))
		return box, FromFile, err
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("读取密钥文件: %w", err)
	}
	return nil, "", nil
}

// Ephemeral 返回一把只活在这个进程里的随机密钥（不保存）。给不加密、不解密任何东西的命令行操作用：
// 库里已经有密文、手上却没有服务器密钥时，不能替它们生成并保存一把新的——那样 serve 就会以为找到了密钥。
func Ephemeral() *Box {
	raw := make([]byte, 48)
	_, _ = rand.Read(raw)
	return &Box{material: []byte(base64.RawURLEncoding.EncodeToString(raw))}
}

// Generate 生成一把新密钥存进 keyFile（权限 0600；文件已存在时报错，不覆盖）。Windows 上权限位不起作用：写进密钥之前先设
// 只给当前用户和 SYSTEM 的访问控制（fileacl）。设不上（例如 FAT32、exFAT 的盘）照样生成，调用方用 fileacl.Loose 查出来再提醒。
func Generate(keyFile string) (*Box, error) {
	raw := make([]byte, 48)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	key := base64.RawURLEncoding.EncodeToString(raw)
	if err := os.MkdirAll(filepath.Dir(keyFile), 0o700); err != nil {
		return nil, err
	}
	// O_EXCL：两个进程同时首次启动时，后到的那个报错而不是各写各的密钥。
	f, err := os.OpenFile(keyFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("创建密钥文件: %w", err)
	}
	_ = fileacl.Restrict(keyFile, false)
	if _, err := f.WriteString(key); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return New(key)
}

func (b *Box) key(purpose string) []byte {
	mac := hmac.New(sha256.New, b.material)
	mac.Write([]byte("arris/" + purpose))
	return mac.Sum(nil)
}

func (b *Box) aead(purpose string) (cipher.AEAD, error) {
	block, err := aes.NewCipher(b.key(purpose))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Encrypt 返回可以直接存进文本列的密文。
func (b *Box) Encrypt(plaintext []byte, purpose string) (string, error) {
	aead, err := b.aead(purpose)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, plaintext, []byte(purpose))
	return tokenPrefix + base64.URLEncoding.EncodeToString(sealed), nil
}

// Decrypt 还原 Encrypt 的结果；purpose 必须和加密时一致。
func (b *Box) Decrypt(token, purpose string) ([]byte, error) {
	body, ok := strings.CutPrefix(token, tokenPrefix)
	if !ok {
		return nil, ErrDecrypt
	}
	// 带不带末尾的 = 都接受。
	sealed, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(body, "="))
	if err != nil {
		return nil, ErrDecrypt
	}
	aead, err := b.aead(purpose)
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, ErrDecrypt
	}
	nonce, ciphertext := sealed[:aead.NonceSize()], sealed[aead.NonceSize():]
	plaintext, err := aead.Open(nil, nonce, ciphertext, []byte(purpose))
	if err != nil {
		return nil, ErrDecrypt
	}
	return plaintext, nil
}

// EncryptString / DecryptString 是文本数据的便捷写法。
func (b *Box) EncryptString(plaintext, purpose string) (string, error) {
	return b.Encrypt([]byte(plaintext), purpose)
}

func (b *Box) DecryptString(token, purpose string) (string, error) {
	plaintext, err := b.Decrypt(token, purpose)
	return string(plaintext), err
}

// Digest 返回带密钥的摘要（十六进制），用来存"只需要比对、不需要还原"的值，例如恢复码。
// 数据库泄露时，没有服务器密钥就无法离线穷举这些值。
func (b *Box) Digest(value, purpose string) string {
	mac := hmac.New(sha256.New, b.key(purpose))
	mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil))
}
