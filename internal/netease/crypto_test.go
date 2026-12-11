package netease

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/hex"
	"regexp"
	"strings"
	"testing"

	"github.com/emmansun/gmsm/sm4"
)

func TestSM4IsTheNationalStandardCipher(t *testing.T) {
	// GB/T 32907 的示例：密钥 = 明文 = 0123456789abcdeffedcba9876543210。
	key, _ := hex.DecodeString("0123456789abcdeffedcba9876543210")
	block, err := sm4.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]byte, 16)
	block.Encrypt(out, key)
	if got := hex.EncodeToString(out); got != "681edf34d206965e86b3e94f536e4246" {
		t.Fatalf("got %s", got)
	}
}

func TestEncryptParamsFormat(t *testing.T) {
	lowerHex := regexp.MustCompile(`^[0-9a-f]+$`)
	for _, plain := range []string{
		"",
		`{"pd":"x19_developer","un":"测试"}`,
		"0123456789abcdef",                 // 正好一整块
		"0123456789abcdef0123456789abcdef", // 正好两整块
		"0123456789abcde",                  // 差一个字节
	} {
		got, err := encryptParams([]byte(plain))
		if err != nil {
			t.Fatal(err)
		}
		if !lowerHex.MatchString(got) {
			t.Fatalf("%q: 不是小写十六进制：%s", plain, got)
		}
		// 总要填充：明文正好整块时多出一整块 0x10。
		wantBlocks := len(plain)/16 + 1
		if len(got) != wantBlocks*32 {
			t.Fatalf("%q: 密文 %d 个十六进制字符，应为 %d", plain, len(got), wantBlocks*32)
		}
		back, err := decryptParams(got)
		if err != nil || string(back) != plain {
			t.Fatalf("%q: 解密得到 %q, %v", plain, back, err)
		}
	}
	// 确认整块明文的最后一块确实是 16 个 0x10。
	got, _ := encryptParams([]byte("0123456789abcdef"))
	raw, _ := hex.DecodeString(got)
	key, _ := hex.DecodeString(ursSM4Key)
	block, _ := sm4.NewCipher(key)
	last := make([]byte, 16)
	block.Decrypt(last, raw[16:])
	if strings.Repeat("\x10", 16) != string(last) {
		t.Fatalf("最后一块 %x", last)
	}
}

func TestMurmur3KnownAnswers(t *testing.T) {
	cases := []struct {
		data string
		seed uint32
		want uint32
	}{
		{"", 0, 0},
		{"", 1, 0x514E28B7},
		{"abc", 0, 0xB3DD93FA},
		{"Hello, world!", 0x9747B28C, 0x24884CBA},
		// 下面几条覆盖尾部 1/2/3 字节的分支（常见的公开向量，已用另一份独立实现核对）
		{"a", 0x9747B28C, 0x7FA09EA6},
		{"aa", 0x9747B28C, 0x5D211726},
		{"aaa", 0x9747B28C, 0x283E0130},
		{"aaaa", 0x9747B28C, 0x5A97808A},
	}
	for _, c := range cases {
		if got := murmur3([]byte(c.data), c.seed); got != c.want {
			t.Errorf("murmur3(%q, %#x) = %#x, want %#x", c.data, c.seed, got, c.want)
		}
	}
}

func TestEncryptPasswordRoundTrip(t *testing.T) {
	key := rsaKeyForTest(t)
	const password = "pw-测试-123456"
	a, err := encryptPassword(&key.PublicKey, password)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := encryptPassword(&key.PublicKey, password)
	if a == b {
		t.Fatal("PKCS#1 v1.5 每次应带不同的随机填充")
	}
	for _, ct := range []string{a, b} {
		raw, err := base64.StdEncoding.DecodeString(ct)
		if err != nil || len(raw) != 128 {
			t.Fatalf("密文 %d 字节, %v", len(raw), err)
		}
		plain, err := rsa.DecryptPKCS1v15(rand.Reader, key, raw)
		if err != nil || string(plain) != password {
			t.Fatalf("解密得到 %q, %v", plain, err)
		}
	}
	if _, err := encryptPassword(&key.PublicKey, strings.Repeat("x", 118)); err == nil {
		t.Fatal("超过 117 字节应报错")
	}
}

func TestNeteasePublicKeyMatchesTheOtherImplementations(t *testing.T) {
	key, err := ursPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	// mcdev_income 直接给的模数和指数；两份写法应是同一把钥匙。
	const modulus = "b982c1fe000e1758e341e530dc51dfb10b3ede8ce14764a95c643c7ea45d62ec" +
		"6b2f8b5be3c89a10851b514a7f79d31e3df15524c7bad4c60d7f49c0557eb471" +
		"40e67cc450727b7a630337dbdb6f910ae600a5256927738edcab04b8a1317edc" +
		"fda0506fdde8f13e561ce72abb62204ef179539d037449ae11e2a84f3b723631"
	if got := key.N.Text(16); got != modulus {
		t.Fatalf("模数不一致：%s", got)
	}
	if key.E != 0x010001 || key.N.BitLen() != 1024 {
		t.Fatalf("E=%d bits=%d", key.E, key.N.BitLen())
	}
	if _, err := encryptPassword(key, "pw"); err != nil {
		t.Fatal(err)
	}
}

func TestRTID(t *testing.T) {
	shape := regexp.MustCompile(`^[0-9A-Za-z]{32}$`)
	seen := map[string]bool{}
	for range 50 {
		id := newRTID()
		if !shape.MatchString(id) {
			t.Fatalf("rtid 格式不对：%q", id)
		}
		if seen[id] {
			t.Fatal("rtid 重复")
		}
		seen[id] = true
	}
}
