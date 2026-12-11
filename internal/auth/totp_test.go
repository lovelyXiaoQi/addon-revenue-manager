package auth

import (
	"encoding/base32"
	"regexp"
	"strings"
	"testing"
	"time"

	"arris/internal/secret"
)

// 以下数据由 pyotp 2.12 生成：pyotp.TOTP(refSecret).generate_otp(step) 与 provisioning_uri(...)。
const refSecret = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"

func TestTOTPCodesMatchPyOTP(t *testing.T) {
	want := map[int64]string{
		0:        "702218",
		1:        "503347",
		59:       "073264",
		56666666: "406058",
		57000000: "013015",
	}
	for step, code := range want {
		got, err := TOTPCode(refSecret, step)
		if err != nil || got != code {
			t.Errorf("TOTPCode(step %d) = %q, %v; want %q", step, got, err, code)
		}
	}
	// 小写、缺填充的密钥也能用（有的验证器导出的就是这样）。
	if got, _ := TOTPCode(strings.ToLower(refSecret[:26]), 1); got == "" {
		t.Fatal("小写或不足 8 位倍数的密钥应能解析")
	}
	if _, err := TOTPCode("not base32!", 1); err == nil {
		t.Fatal("不是 Base32 的密钥应报错")
	}
	if _, err := TOTPCode(refSecret, -1); err == nil {
		t.Fatal("负的时间步应报错")
	}
}

func TestTOTPURIMatchesPyOTP(t *testing.T) {
	cases := map[string]string{
		"alice":   "otpauth://totp/Arris:alice?secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP&issuer=Arris",
		"A.b-c_d": "otpauth://totp/Arris:A.b-c_d?secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP&issuer=Arris",
	}
	for name, want := range cases {
		if got := TOTPURI(refSecret, name); got != want {
			t.Errorf("TOTPURI(%q)\n got %s\nwant %s", name, got, want)
		}
	}
	// 用户名受规则限制不会出现这些字符；万一出现也要转义，不能破坏地址结构。
	if got := TOTPURI("ABC", "a b:c?&#/%"); got != "otpauth://totp/Arris:a%20b%3Ac%3F%26%23/%25?secret=ABC&issuer=Arris" {
		t.Errorf("特殊字符没有按 Python quote 的规则转义: %s", got)
	}
	if got := pyQuote("小", ""); got != "%E5%B0%8F" {
		t.Errorf("非 ASCII 字符应按 UTF-8 字节转义: %s", got)
	}
}

func TestNewTOTPSecret(t *testing.T) {
	s := NewTOTPSecret()
	if len(s) != 32 {
		t.Fatalf("密钥应为 32 个 Base32 字符, got %d", len(s))
	}
	raw, err := base32.StdEncoding.DecodeString(s)
	if err != nil || len(raw) != 20 {
		t.Fatalf("密钥应为 160 位: %v", err)
	}
	if NewTOTPSecret() == s {
		t.Fatal("密钥应是随机的")
	}
}

func codeAt(t *testing.T, secretB32 string, step int64) string {
	t.Helper()
	c, err := TOTPCode(secretB32, step)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMatchTOTPAcceptsOneStepOfDrift(t *testing.T) {
	now := time.Unix(1_800_000_015, 0)
	step := TOTPStep(now)
	if step != 60_000_000 {
		t.Fatalf("TOTPStep = %d", step)
	}
	for offset, wantOK := range map[int64]bool{-3: false, -2: false, -1: true, 0: true, 1: true, 2: false, 3: false} {
		got, ok := MatchTOTP(refSecret, codeAt(t, refSecret, step+offset), nil, now)
		if ok != wantOK {
			t.Errorf("偏差 %d 步: ok = %v, want %v", offset, ok, wantOK)
		}
		if ok && got != step+offset {
			t.Errorf("偏差 %d 步: 返回的时间步 = %d, want %d", offset, got, step+offset)
		}
	}
}

func TestMatchTOTPInputFormat(t *testing.T) {
	now := time.Unix(1_800_000_015, 0)
	code := codeAt(t, refSecret, TOTPStep(now))
	for _, input := range []string{code, " " + code + "\n", code[:3] + " " + code[3:], code[:3] + "　" + code[3:], "\t" + code} {
		if _, ok := MatchTOTP(refSecret, input, nil, now); !ok {
			t.Errorf("空白应被忽略: %q", input)
		}
	}
	fullWidth := strings.Map(func(r rune) rune { return r - '0' + '０' }, code)
	for _, input := range []string{"", code[:5], code + "0", "0" + code, code[:5] + "x", "12345", "abcdef", fullWidth, code[:3] + "-" + code[3:]} {
		if _, ok := MatchTOTP(refSecret, input, nil, now); ok {
			t.Errorf("应拒绝 %q", input)
		}
	}
	if _, ok := MatchTOTP("not base32!", "123456", nil, now); ok {
		t.Error("密钥损坏时应拒绝")
	}
}

func TestMatchTOTPRejectsReplay(t *testing.T) {
	now := time.Unix(1_800_000_015, 0)
	step := TOTPStep(now)
	last := step
	if _, ok := MatchTOTP(refSecret, codeAt(t, refSecret, step), &last, now); ok {
		t.Fatal("用过的时间步不能再用")
	}
	if _, ok := MatchTOTP(refSecret, codeAt(t, refSecret, step-1), &last, now); ok {
		t.Fatal("更早的时间步也不能用")
	}
	got, ok := MatchTOTP(refSecret, codeAt(t, refSecret, step+1), &last, now)
	if !ok || got != step+1 {
		t.Fatal("更晚的时间步可以用")
	}
	earlier := step - 2
	if _, ok := MatchTOTP(refSecret, codeAt(t, refSecret, step-1), &earlier, now); !ok {
		t.Fatal("上次用的时间步更早时，窗口内的验证码可以用")
	}
}

func TestRecoveryCodes(t *testing.T) {
	codes := NewRecoveryCodes()
	if len(codes) != 10 {
		t.Fatalf("应发 10 个恢复码, got %d", len(codes))
	}
	shape := regexp.MustCompile(`^[a-hj-km-np-z2-9]{5}-[a-hj-km-np-z2-9]{5}$`)
	seen := map[string]bool{}
	for _, c := range codes {
		if !shape.MatchString(c) {
			t.Fatalf("恢复码形状不对: %q", c)
		}
		if seen[c] {
			t.Fatalf("恢复码重复: %q", c)
		}
		seen[c] = true
	}
	for _, c := range "01ilo" {
		if strings.ContainsRune(recoveryAlphabet, c) {
			t.Fatalf("恢复码字母表里不应有 %q", c)
		}
	}

	box, err := secret.New("0123456789abcdef-test-key")
	if err != nil {
		t.Fatal(err)
	}
	code := codes[0]
	want := box.Digest(strings.ReplaceAll(code, "-", ""), "recovery")
	for _, input := range []string{code, strings.ToUpper(code), strings.ReplaceAll(code, "-", ""), " " + code[:5] + " " + code[6:] + " "} {
		got, ok := RecoveryDigest(box, input)
		if !ok || got != want {
			t.Errorf("RecoveryDigest(%q) = %q, %v; want %q", input, got, ok, want)
		}
	}
	for _, input := range []string{"", "abcde-fghj", "abcde-fghjkm", "123456"} {
		if _, ok := RecoveryDigest(box, input); ok {
			t.Errorf("RecoveryDigest(%q) 应拒绝", input)
		}
	}
	if n, ok := NormalizeRecoveryCode("ABCDE-FGHJK"); !ok || n != "abcdefghjk" {
		t.Fatalf("NormalizeRecoveryCode = %q, %v", n, ok)
	}
}
