package secret

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"arris/internal/fileacl"
)

func newBox(t *testing.T, key string) *Box {
	t.Helper()
	b, err := New(key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRoundTrip(t *testing.T) {
	b := newBox(t, "0123456789abcdef-test-key")
	token, err := b.EncryptString("网易密码 p@ss", "netease-password")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(token, "p@ss") {
		t.Fatal("密文里出现了明文")
	}
	got, err := b.DecryptString(token, "netease-password")
	if err != nil {
		t.Fatal(err)
	}
	if got != "网易密码 p@ss" {
		t.Fatalf("got %q", got)
	}
}

func TestSamePlaintextEncryptsDifferently(t *testing.T) {
	b := newBox(t, "0123456789abcdef-test-key")
	a1, _ := b.EncryptString("x", "p")
	a2, _ := b.EncryptString("x", "p")
	if a1 == a2 {
		t.Fatal("两次加密结果相同，随机数没有生效")
	}
}

func TestDecryptRejectsWrongPurposeKeyAndTampering(t *testing.T) {
	b := newBox(t, "0123456789abcdef-test-key")
	token, _ := b.EncryptString("secret", "totp")

	if _, err := b.Decrypt(token, "netease-password"); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("换用途解密应失败, err = %v", err)
	}
	other := newBox(t, "another-key-0123456789abcdef")
	if _, err := other.Decrypt(token, "totp"); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("换密钥解密应失败, err = %v", err)
	}
	tampered := token[:len(token)-2] + "AA"
	if _, err := b.Decrypt(tampered, "totp"); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("篡改后解密应失败, err = %v", err)
	}
	for _, bad := range []string{"", "v1:", "v1:!!!", "plain text", "v2:" + token[3:]} {
		if _, err := b.Decrypt(bad, "totp"); !errors.Is(err, ErrDecrypt) {
			t.Fatalf("Decrypt(%q) 应失败, err = %v", bad, err)
		}
	}
}

// 对照向量由 Node 按同样的算法独立算出（主密钥是下面这串测试用的字符），钉住密文格式：库里已有的密文要一直能原样解开。
func TestCiphertextFormatIsFixed(t *testing.T) {
	b := newBox(t, "legacy-root-key-for-tests-0123456789") // 向量是用这串算的，不能改

	got, err := b.DecryptString("v1:AAECAwQFBgcICQoLvXYOlQ1PctvFE2wgfFi2WnjItSFbczXhqHZi6zIor4w=", "totp")
	if err != nil || got != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("对照的 totp 密文解密: %q, %v", got, err)
	}
	got, err = b.DecryptString("v1:Dw4NDAsKCQgHBgUEGMrZZLrm7lC63uz8i1xwXiM3b7FGbMFrQfHayH7Y14_q", "netease-password")
	if err != nil || got != "网易密码 p@ss" {
		t.Fatalf("对照的 netease-password 密文解密: %q, %v", got, err)
	}
	if d := b.Digest("abcde-fghij", "recovery"); d != "96518abab8686f1ad626fe1cce9be89b1da1c9ebc58145c7ae7da7361f83bde9" {
		t.Fatalf("恢复码摘要与对照的不一致: %s", d)
	}
}

func TestNewRejectsShortKey(t *testing.T) {
	if _, err := New("short"); err == nil {
		t.Fatal("太短的密钥应被拒绝")
	}
}

func TestLoadAndGenerate(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "sub", "secret.key")

	// 没有环境变量也没有文件：Load 什么都不给，也不生成（要不要生成由调用方看过库里的数据再定）。
	box, from, err := Load("", keyFile)
	if box != nil || from != "" || err != nil {
		t.Fatalf("没有密钥时：%v %q %v", box, from, err)
	}
	if _, err := os.Stat(keyFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load 不该生成密钥文件: %v", err)
	}

	// Generate 生成并保存；再生成一次不覆盖已有的。
	b1, err := Generate(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	token, _ := b1.EncryptString("data", "p")
	if _, err := Generate(keyFile); err == nil {
		t.Fatal("密钥文件已经存在时 Generate 应报错，不能覆盖")
	}

	// Load 读到同一个密钥。
	b2, from, err := Load("", keyFile)
	if err != nil || from != FromFile {
		t.Fatalf("%q %v", from, err)
	}
	if got, err := b2.DecryptString(token, "p"); err != nil || got != "data" {
		t.Fatalf("重新加载后解密失败: %q, %v", got, err)
	}

	// 环境变量优先于文件。
	b3, from, err := Load("env-key-0123456789abcdef", keyFile)
	if err != nil || from != FromEnv {
		t.Fatalf("%q %v", from, err)
	}
	if _, err := b3.Decrypt(token, "p"); !errors.Is(err, ErrDecrypt) {
		t.Fatal("环境变量里的密钥应优先，文件密钥加密的数据不该能解开")
	}

	// 只活在进程里的密钥：每次都不同，不写文件。
	e1, e2 := Ephemeral(), Ephemeral()
	if _, err := e1.Decrypt(token, "p"); !errors.Is(err, ErrDecrypt) {
		t.Fatal("临时密钥不该解得开")
	}
	t2, _ := e1.EncryptString("x", "p")
	if _, err := e2.Decrypt(t2, "p"); !errors.Is(err, ErrDecrypt) {
		t.Fatal("两把临时密钥应不同")
	}
}

// 生成的密钥文件只有当前用户能访问：Unix 上是 0600，Windows 上是只给当前用户和 SYSTEM、不继承的访问控制。
func TestGenerateRestricted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.key")
	if _, err := Generate(path); err != nil {
		t.Fatal(err)
	}
	if loose, err := fileacl.Loose(path); err != nil || loose {
		t.Fatalf("生成的密钥文件 Loose = %v, %v，应为 false", loose, err)
	}
}
