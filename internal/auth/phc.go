package auth

import (
	"encoding/base64"
	"errors"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// argon2id 的 PHC 字符串：$argon2id$v=19$m=65536,t=3,p=4$<盐>$<哈希>。
// 这是 argon2 参考实现和 argon2-cffi 共用的格式；盐和哈希是标准字母表、不带填充的 Base64。
const phcPrefix = "$argon2id$"

// 解析库里读出的哈希时的上限。哈希只由本程序写入，这些上限只为防止损坏的数据
// 让一次验证占掉几 GB 内存或很长时间；正常参数（m=65536,t=3,p=4）远低于它们。
const (
	maxMemoryKiB = 1 << 20 // 1 GiB
	maxTime      = 64
	maxThreads   = 64
	minSaltLen   = 8 // argon2 参考实现的下限
	maxSaltLen   = 64
	minKeyLen    = 4 // argon2 参考实现的下限
	maxKeyLen    = 128
)

var errBadPHC = errors.New("不是可识别的 argon2id 哈希")

// phcHash 是解析后的一条 argon2id 哈希。
type phcHash struct {
	memory  uint32
	time    uint32
	threads uint8
	salt    []byte
	key     []byte
}

// b64 是 PHC 规定的 Base64：标准字母表、无填充，最后一个字符多出的位必须为 0（与参考实现一致）。
var b64 = base64.RawStdEncoding.Strict()

func encodePHC(h phcHash) string {
	var sb strings.Builder
	sb.WriteString(phcPrefix)
	sb.WriteString("v=")
	sb.WriteString(strconv.Itoa(argon2.Version))
	sb.WriteString("$m=")
	sb.WriteString(strconv.FormatUint(uint64(h.memory), 10))
	sb.WriteString(",t=")
	sb.WriteString(strconv.FormatUint(uint64(h.time), 10))
	sb.WriteString(",p=")
	sb.WriteString(strconv.FormatUint(uint64(h.threads), 10))
	sb.WriteByte('$')
	sb.WriteString(b64.EncodeToString(h.salt))
	sb.WriteByte('$')
	sb.WriteString(b64.EncodeToString(h.key))
	return sb.String()
}

// decodePHC 按参考实现的规则解析：类型必须是 argon2id，版本必须是 19（Go 的实现只有这一版），
// 参数必须是 m、t、p 三项且按这个顺序，十进制不带前导零，不能有多余字符。
func decodePHC(s string) (phcHash, error) {
	var h phcHash
	rest, ok := strings.CutPrefix(s, phcPrefix)
	if !ok {
		return h, errBadPHC
	}
	parts := strings.Split(rest, "$")
	if len(parts) != 4 || parts[0] != "v="+strconv.Itoa(argon2.Version) {
		return h, errBadPHC
	}
	params := strings.Split(parts[1], ",")
	if len(params) != 3 {
		return h, errBadPHC
	}
	m, okM := phcParam(params[0], "m=")
	t, okT := phcParam(params[1], "t=")
	p, okP := phcParam(params[2], "p=")
	if !okM || !okT || !okP {
		return h, errBadPHC
	}
	if t < 1 || t > maxTime || p < 1 || p > maxThreads || m < 8*p || m > maxMemoryKiB {
		return h, errBadPHC
	}
	salt, err := phcDecodeB64(parts[2])
	if err != nil || len(salt) < minSaltLen || len(salt) > maxSaltLen {
		return h, errBadPHC
	}
	key, err := phcDecodeB64(parts[3])
	if err != nil || len(key) < minKeyLen || len(key) > maxKeyLen {
		return h, errBadPHC
	}
	return phcHash{memory: uint32(m), time: uint32(t), threads: uint8(p), salt: salt, key: key}, nil
}

// phcParam 解析 "m=65536" 这样的一项。
func phcParam(item, name string) (uint64, bool) {
	digits, ok := strings.CutPrefix(item, name)
	if !ok || digits == "" || len(digits) > 10 {
		return 0, false
	}
	if digits[0] == '0' && len(digits) > 1 {
		return 0, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(digits, 10, 32)
	return v, err == nil
}

// phcDecodeB64 只接受 Base64 字母表里的字符。Go 的解码器会悄悄跳过换行，参考实现不会，这里要和后者一致。
func phcDecodeB64(s string) ([]byte, error) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/') {
			return nil, errBadPHC
		}
	}
	return b64.DecodeString(s)
}
