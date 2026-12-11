package netease

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/bits"

	gmcipher "github.com/emmansun/gmsm/cipher"
	"github.com/emmansun/gmsm/sm4"
)

// 以下两个密钥是网易登录页脚本里的固定值，属于协议的一部分（参考实现里的值
// 也一样）。

// ursSM4Key 加密每个登录请求的参数（encParams）。
const ursSM4Key = "BC60B8B9E4FFEFFA219E5AD77F11F9E2"

// ursRSAPublicKey 加密密码：1024 位 RSA 公钥，base64 编码的 DER（SubjectPublicKeyInfo）。
const ursRSAPublicKey = "MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQC5gsH+AA4XWONB5TDcUd+xCz7ejOFHZKlcZDx+pF1i7Gsvi1vjyJoQhRtRSn950x498VUkx7rU" +
	"xg1/ScBVfrRxQOZ8xFBye3pjAzfb22+RCuYApSVpJ3OO3KsEuKExftz9oFBv3ejxPlYc5yq7YiBO8XlTnQN0Sa4R4qhPO3I2MQIDAQAB"

// encryptParams 把登录参数加密成请求体里 encParams 的值：SM4-ECB、PKCS#7 填充、小写十六进制。
func encryptParams(plain []byte) (string, error) {
	key, err := hex.DecodeString(ursSM4Key)
	if err != nil {
		return "", err
	}
	block, err := sm4.NewCipher(key)
	if err != nil {
		return "", err
	}
	padded := pkcs7Pad(plain, block.BlockSize())
	out := make([]byte, len(padded))
	gmcipher.NewECBEncrypter(block).CryptBlocks(out, padded)
	return hex.EncodeToString(out), nil
}

// pkcs7Pad 总要补：明文正好整块时再补一整块 0x10。
func pkcs7Pad(b []byte, size int) []byte {
	n := size - len(b)%size
	out := make([]byte, len(b), len(b)+n)
	copy(out, b)
	for range n {
		out = append(out, byte(n))
	}
	return out
}

// ursPublicKey 解出登录页的 RSA 公钥。
func ursPublicKey() (*rsa.PublicKey, error) {
	der, err := base64.StdEncoding.DecodeString(ursRSAPublicKey)
	if err != nil {
		return nil, err
	}
	pub, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, err
	}
	key, ok := pub.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("netease: 登录公钥不是 RSA 公钥")
	}
	return key, nil
}

// encryptPassword 用 RSA PKCS#1 v1.5 加密密码，结果 base64。
// Go 已把 PKCS#1 v1.5 加密标为不推荐使用，但网易登录页就是这么加密的，服务端只认这个。
func encryptPassword(pub *rsa.PublicKey, password string) (string, error) {
	ct, err := rsa.EncryptPKCS1v15(rand.Reader, pub, []byte(password))
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(ct), nil
}

// murmur3 是 MurmurHash3 x86 32 位，工作量证明的签名用它。
func murmur3(data []byte, seed uint32) uint32 {
	const c1, c2 = 0xcc9e2d51, 0x1b873593
	h := seed
	body := len(data) / 4 * 4
	for i := 0; i < body; i += 4 {
		k := binary.LittleEndian.Uint32(data[i:])
		k *= c1
		k = bits.RotateLeft32(k, 15)
		k *= c2
		h ^= k
		h = bits.RotateLeft32(h, 13)
		h = h*5 + 0xe6546b64
	}
	var k uint32
	switch len(data) - body {
	case 3:
		k ^= uint32(data[body+2]) << 16
		fallthrough
	case 2:
		k ^= uint32(data[body+1]) << 8
		fallthrough
	case 1:
		k ^= uint32(data[body])
		k *= c1
		k = bits.RotateLeft32(k, 15)
		k *= c2
		h ^= k
	}
	h ^= uint32(len(data))
	h ^= h >> 16
	h *= 0x85ebca6b
	h ^= h >> 13
	h *= 0xc2b2ae35
	h ^= h >> 16
	return h
}

const rtidAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// newRTID 生成登录页的 rtid：32 位 [0-9A-Za-z]。
// 登录页在 ini 时生成一次，之后同一次登录的每个请求（含验证码校验和重试）都带同一个。
func newRTID() string {
	out := make([]byte, 0, 32)
	var buf [48]byte
	for len(out) < cap(out) {
		rand.Read(buf[:]) // Go 1.24 起不会失败
		for _, b := range buf {
			// 248 = 62×4：丢掉余下的 8 个取值，每个字符等概率。
			if b < 248 && len(out) < cap(out) {
				out = append(out, rtidAlphabet[b%62])
			}
		}
	}
	return string(out)
}
