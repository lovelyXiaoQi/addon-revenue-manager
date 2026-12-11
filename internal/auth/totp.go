package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base32"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/hotp"

	"arris/internal/secret"
)

const (
	// TOTPIssuer 是 TOTPURI 用的发行方名称（产品代号）。平台新绑定时用团队名称（internal/brand），见 TOTPURIWithIssuer。
	TOTPIssuer = "Arris"
	// TOTPPeriod 是时间步长（秒）。与常见验证器应用一致：6 位数字、HMAC-SHA1、30 秒。
	TOTPPeriod = 30

	// TOTPSecretPurpose 是两步验证密钥在 secret.Box 里的用途名。定了就不能改：库里已有的密文按它解。
	TOTPSecretPurpose = "totp"
	// RecoveryPurpose 是恢复码摘要的用途名。同样定了就不能改：库里已有的摘要按它比对。
	RecoveryPurpose = "recovery"

	// RecoveryCodeCount 是一次发放的恢复码个数。
	RecoveryCodeCount = 10
)

// 恢复码只用小写字母和数字，去掉了 0/o、1/l/i 这些容易认错的字符。
const recoveryAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// NewTOTPSecret 生成 160 位的随机密钥（32 个 Base32 字符），同 pyotp.random_base32()。
func NewTOTPSecret() string {
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	return base32.StdEncoding.EncodeToString(b)
}

// TOTPURI 返回验证器应用扫码用的 otpauth:// 地址，格式与 pyotp 生成的完全相同：
// otpauth://totp/Arris:用户名?secret=...&issuer=Arris（默认的算法、位数、步长不写出来）。
func TOTPURI(secretB32, accountName string) string {
	return TOTPURIWithIssuer(secretB32, accountName, TOTPIssuer)
}

// TOTPURIWithIssuer 同 TOTPURI，发行方是 issuer（验证器应用里显示的名称，平台用团队名称）：
// otpauth://totp/发行方:用户名?secret=...&issuer=发行方，按 UTF-8 转义。标签里的"发行方:用户名"靠冒号分开（验证器应用先解码
// 再按第一个冒号拆），所以标签里发行方自带的半角冒号换成全角的「：」；issuer 参数照原样。
func TOTPURIWithIssuer(secretB32, accountName, issuer string) string {
	label := strings.ReplaceAll(issuer, ":", "：")
	return "otpauth://totp/" + pyQuote(label, "/") + ":" + pyQuote(accountName, "/") +
		"?secret=" + pyQuote(secretB32, "") + "&issuer=" + pyQuote(issuer, "")
}

// pyQuote 按 Python urllib.parse.quote 的规则转义：字母、数字和 _.-~ 以及 safe 里的字符原样保留，
// 其余按 UTF-8 字节写成 %XX。空格也写成 %20（不用 urlencode 的 +）。
func pyQuote(s, safe string) string {
	const hexDigits = "0123456789ABCDEF"
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
			c == '_' || c == '.' || c == '-' || c == '~' || strings.IndexByte(safe, c) >= 0 {
			sb.WriteByte(c)
			continue
		}
		sb.WriteByte('%')
		sb.WriteByte(hexDigits[c>>4])
		sb.WriteByte(hexDigits[c&0xf])
	}
	return sb.String()
}

// TOTPStep 返回 t 所在的时间步。
func TOTPStep(t time.Time) int64 { return t.Unix() / TOTPPeriod }

var errNegativeStep = errors.New("时间步不能为负")

// TOTPCode 返回密钥在某个时间步上的 6 位验证码。密钥不是合法的 Base32 时返回错误。
func TOTPCode(secretB32 string, step int64) (string, error) {
	if step < 0 {
		return "", errNegativeStep
	}
	return hotp.GenerateCodeCustom(secretB32, uint64(step), hotp.ValidateOpts{
		Digits:    otp.DigitsSix,
		Algorithm: otp.AlgorithmSHA1,
	})
}

// MatchTOTP 校验验证码，返回匹配上的时间步。
//
// 去掉空白后必须正好是 6 位数字。前后各容许一个时间步的时钟偏差。
// 不大于 lastStep 的时间步已经用过，不再接受，所以一个验证码在有效期内也不能重放；
// 调用方应把返回的时间步存回 totp_last_step。lastStep 为 nil 表示还没用过任何验证码。
func MatchTOTP(secretB32, code string, lastStep *int64, now time.Time) (int64, bool) {
	code, ok := totpDigits(code)
	if !ok {
		return 0, false
	}
	current := TOTPStep(now)
	for _, step := range [...]int64{current - 1, current, current + 1} {
		if lastStep != nil && step <= *lastStep {
			continue
		}
		want, err := TOTPCode(secretB32, step)
		if err != nil {
			return 0, false
		}
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

// TOTPReused 判断 code 是不是最后一次被接受的那一组（时间步 lastStep），并且那一步还在可接受的范围里（当前时间步
// 前后各一个）：刚登录、刚确认过身份，屏幕上还显示着的那一组。只有和它完全相同才算，别的错码照常是错码，
// 借这个分支试不了码。在 MatchTOTP 不通过之后调用；lastStep 为 nil（没用过任何动态验证码）时为假。
func TOTPReused(secretB32, code string, lastStep *int64, now time.Time) bool {
	code, ok := totpDigits(code)
	if !ok || lastStep == nil {
		return false
	}
	current := TOTPStep(now)
	if *lastStep < current-1 || *lastStep > current+1 {
		return false
	}
	want, err := TOTPCode(secretB32, *lastStep)
	return err == nil && subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1
}

// totpDigits 去掉空白；结果必须正好是 6 位数字。
func totpDigits(code string) (string, bool) {
	code = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, code)
	if len(code) != 6 {
		return "", false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return "", false
		}
	}
	return code, true
}

// NewRecoveryCodes 生成一组恢复码，形如 abcde-fghjk。
func NewRecoveryCodes() []string {
	codes := make([]string, RecoveryCodeCount)
	for i := range codes {
		raw := randomString(recoveryAlphabet, 10)
		codes[i] = raw[:5] + "-" + raw[5:]
	}
	return codes
}

// NormalizeRecoveryCode 把用户输入的恢复码规整成存摘要时用的形式：转小写，去掉字母数字以外的字符
// （所以大小写、短横线、空格都无所谓），结果必须正好 10 个字符。
func NormalizeRecoveryCode(code string) (string, bool) {
	var sb strings.Builder
	for _, r := range strings.ToLower(code) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			sb.WriteRune(r)
		}
	}
	if sb.Len() != 10 {
		return "", false
	}
	return sb.String(), true
}

// RecoveryDigest 返回恢复码在库里的存法：规整后的带密钥摘要（secret.Box 的 Digest）。
// 输入不像恢复码时返回 false。
func RecoveryDigest(box *secret.Box, code string) (string, bool) {
	normalized, ok := NormalizeRecoveryCode(code)
	if !ok {
		return "", false
	}
	return box.Digest(normalized, RecoveryPurpose), true
}
