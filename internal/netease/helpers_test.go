package netease

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	gmcipher "github.com/emmansun/gmsm/cipher"
	"github.com/emmansun/gmsm/sm4"
)

// decryptParams 是 encryptParams 的逆过程，假的登录服务器用它看请求内容。
func decryptParams(text string) ([]byte, error) {
	raw, err := hex.DecodeString(text)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || len(raw)%sm4.BlockSize != 0 {
		return nil, fmt.Errorf("密文长度 %d 不是块长的整数倍", len(raw))
	}
	key, _ := hex.DecodeString(ursSM4Key)
	block, err := sm4.NewCipher(key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(raw))
	gmcipher.NewECBDecrypter(block).CryptBlocks(plain, raw)
	n := int(plain[len(plain)-1])
	if n < 1 || n > sm4.BlockSize || !bytes.Equal(plain[len(plain)-n:], bytes.Repeat([]byte{byte(n)}, n)) {
		return nil, errors.New("PKCS#7 填充不对")
	}
	return plain[:len(plain)-n], nil
}

// objectKeys 按出现顺序列出一个 JSON 对象的顶层键。
func objectKeys(b []byte) ([]string, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if tok != json.Delim('{') {
		return nil, errors.New("不是 JSON 对象")
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		keys = append(keys, tok.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

// testRSAKey 是测试用的 1024 位密钥对（网易的公钥只能加密，测试里换成自己的才能解出密码）。
var testRSAKey = sync.OnceValues(func() (*rsa.PrivateKey, error) {
	return rsa.GenerateKey(rand.Reader, 1024)
})

func rsaKeyForTest(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := testRSAKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// fakeClock 是可控的时钟：Sleep 不真的等，只把时间往后拨。
type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	step  time.Duration // 每次读时间后自动前进多少，用来模拟“计算很慢”
	slept []time.Duration
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)}
}

func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.now
	f.now = f.now.Add(f.step)
	return t
}

func (f *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.slept = append(f.slept, d)
	f.now = f.now.Add(d)
	return nil
}

func (f *fakeClock) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

func (f *fakeClock) Sleeps() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Duration(nil), f.slept...)
}

// rewriteTransport 把发往任何主机的请求都转给测试服务器，原来的主机名放在 X-Test-Host 里。
// nextUrls 会访问 163.com、126.net 等任意网易主机，测试里不能真的出网。
type rewriteTransport struct {
	to *url.URL
	rt http.RoundTripper
}

const testHostHeader = "X-Test-Host"

func (r rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set(testHostHeader, req.URL.Host)
	req.URL.Scheme = r.to.Scheme
	req.URL.Host = r.to.Host
	req.Host = ""
	return r.rt.RoundTrip(req)
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
