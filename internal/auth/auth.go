// Package auth 是登录相关的基础件：密码哈希与强度检查、服务端会话、登录防爆破、两步验证（TOTP 与恢复码）、
// CSRF 令牌。这里只管"怎么算、怎么存"；谁能登录、谁能管理谁由 internal/iam 决定。
//
// 库里的存法：密码是 argon2id 的 PHC 字符串（argon2-cffi 的格式），会话表只存令牌的 SHA-256，两步验证密钥用
// internal/secret 加密，恢复码只存带密钥的摘要。这些格式定了就不改：库里已有的数据要一直认得。
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"strings"
)

// NewToken 返回 32 字节随机数的 URL 安全 Base64（43 个字符、无填充），
// 同 Python secrets.token_urlsafe(32) 的形状。会话令牌和 CSRF 令牌都用它。
func NewToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // crypto/rand 出错时直接终止程序，不会返回错误
	return base64.RawURLEncoding.EncodeToString(b)
}

// 个人访问令牌（给命令行和 AI 工具用，谁能建、能做什么见 internal/iam 的 tokens.go）的写法：AccessTokenPrefix 加 32 字节
// 随机数的 base32（小写、无填充，52 个字符）。前缀让人一眼认出、也方便代码仓库的机密扫描认出来；只用小写字母和 2–7，
// 复制、念出来都不会混。库里存的是 HashToken 的结果，同会话令牌。
const (
	AccessTokenPrefix = "arris_pat_"
	// AccessTokenShown 是随机部分里留作显示的前几位（库里的 prefix）：认得出是哪一个，猜不出别的。
	AccessTokenShown = 8
	accessTokenBody  = 52
)

var accessTokenEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// NewAccessToken 返回一个新的个人访问令牌和它随机部分的前 AccessTokenShown 位。
func NewAccessToken() (token, shown string) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	body := accessTokenEncoding.EncodeToString(b)
	return AccessTokenPrefix + body, body[:AccessTokenShown]
}

// WellFormedAccessToken 判断 s 是不是个人访问令牌的写法（前缀、长度、字符都对）。不对的不必查库。
func WellFormedAccessToken(s string) bool {
	body, ok := strings.CutPrefix(s, AccessTokenPrefix)
	if !ok || len(body) != accessTokenBody {
		return false
	}
	for i := 0; i < len(body); i++ {
		if c := body[i]; !(c >= 'a' && c <= 'z' || c >= '2' && c <= '7') {
			return false
		}
	}
	return true
}

// CSRFEqual 用常数时间比较请求头里带来的 CSRF 令牌和会话里保存的令牌。
// 会话里的令牌为空（不应发生）时一律不通过，免得空请求头碰巧"相等"。
func CSRFEqual(sent, expected string) bool {
	if expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(sent), []byte(expected)) == 1
}

// randomString 从 alphabet 里均匀地取 n 个字符。按字节拒绝采样，避免取模带来的偏差。
func randomString(alphabet string, n int) string {
	limit := 256 - 256%len(alphabet)
	out := make([]byte, 0, n)
	buf := make([]byte, 2*n)
	for len(out) < n {
		_, _ = rand.Read(buf)
		for _, b := range buf {
			if int(b) >= limit {
				continue
			}
			out = append(out, alphabet[int(b)%len(alphabet)])
			if len(out) == n {
				break
			}
		}
	}
	return string(out)
}
