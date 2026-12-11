package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/trustelem/zxcvbn"
	"golang.org/x/crypto/argon2"

	"arris/internal/apperr"
)

// Argon2Params 是 argon2id 的成本参数。
type Argon2Params struct {
	Time    uint32 // 迭代轮数 t
	Memory  uint32 // 内存 m，单位 KiB
	Threads uint8  // 并行度 p
	SaltLen uint32 // 盐的字节数
	KeyLen  uint32 // 哈希的字节数
}

// DefaultArgon2Params 与 argon2-cffi 的 PasswordHasher() 默认值完全相同（RFC 9106 低内存档：
// t=3、64 MiB、p=4，16 字节盐，32 字节哈希）。改了它，库里已有的哈希在下次登录成功时按新参数重算（NeedsRehash）。
func DefaultArgon2Params() Argon2Params {
	return Argon2Params{Time: 3, Memory: 64 * 1024, Threads: 4, SaltLen: 16, KeyLen: 32}
}

// MaxPasswordLength 是新密码的最大长度（按字符计）。
const MaxPasswordLength = 128

// 临时密码去掉了容易认错的 0/O、1/l/I 等字符，方便当面念给对方。
const tempAlphabet = "abcdefghjkmnpqrstuvwxyzABCDEFGHJKMNPQRSTUVWXYZ23456789"

// TempPasswordLength 是临时密码的长度。
const TempPasswordLength = 16

// zxcvbn 对很长的输入会变慢；判断强弱看前 64 个字符足够了。
const policyCheckRunes = 64

// QueuePerSlot 是每一种排队（陌生设备的登录、已识别设备的登录、已登录之后的重新验证和算新哈希，各算各的）的上限：
// 每个计算名额后面最多排这么多个。
// 默认 2 个名额时每种最多排 16 个；按一次哈希 0.1–0.2 秒算，排在最后的也只等一两秒。再多就不排了，直接回答"稍后再试"：
// 让请求挂着等只会越积越多（连接、内存），一波并发登录也就不能让服务排上几分钟的哈希。
const QueuePerSlot = 8

// ErrBusy 表示排队等算密码哈希的请求已经太多，这一次没有排。
var ErrBusy = errors.New("auth: 等待计算密码哈希的请求太多")

// queue 是一种排队：正在排队（还没拿到计算名额）的个数，和上限（0 = 不设上限）。
//
// 几种排队各算各的：已识别设备的请求再多也占不了陌生设备的队（复查时 4 个标记 × 5 个并发，别人用陌生设备登录全是
// "正忙"），反过来也一样。它们共用计算名额（slots），名额才是真正的内存上限。
type queue struct {
	waiting atomic.Int64
	max     int64
}

// Passwords 计算和校验密码哈希，并检查新密码的强度。
//
// 每次哈希要占 Memory 那么多内存（默认 64 MiB），小服务器经不起一波并发登录，
// 所以同时只允许 concurrency 个哈希在算，其余的排队等：
//
//   - 陌生设备的登录（TryVerify、TryVerifyDummy）、已识别设备的登录（TryVerifyKnown）、已登录之后的重新验证（Verify）
//     和算新密码的哈希（Hash）各排各的队，各有上限，排满了就不排（ErrBusy）；
//   - 调用方另外按账号限制同时在算的（iam 的 HashGate，同一个账号最多 2 个），一个账号占不满别人的队。
type Passwords struct {
	// MinLength 是新密码的最小长度（按字符计）。
	MinLength int

	params   Argon2Params
	slots    chan struct{}
	stranger queue // 陌生设备的登录
	known    queue // 已识别设备的登录
	internal queue // 重新验证、算新哈希
	// dummy 是一条参数相同、但不对应任何密码的哈希。用户名不存在、库里的哈希解析不了时拿它做一次真实成本的校验，
	// 让这些情况和"密码错误"在耗时上分不出来。
	dummy     string
	dummyHash phcHash
	// computing 只给本包的测试用：拿到名额、开始计算之前调用。
	computing func()
}

// NewPasswords 创建密码工具。concurrency 小于 1 时按 1 处理。
func NewPasswords(minLength, concurrency int, params Argon2Params) *Passwords {
	if concurrency < 1 {
		concurrency = 1
	}
	salt := make([]byte, params.SaltLen)
	key := make([]byte, params.KeyLen)
	_, _ = rand.Read(salt)
	_, _ = rand.Read(key)
	dummy := phcHash{memory: params.Memory, time: params.Time, threads: params.Threads, salt: salt, key: key}
	p := &Passwords{
		MinLength: minLength,
		params:    params,
		slots:     make(chan struct{}, concurrency),
		dummy:     encodePHC(dummy),
		dummyHash: dummy,
	}
	p.stranger.max = int64(QueuePerSlot * concurrency)
	p.known.max = int64(QueuePerSlot * concurrency)
	p.internal.max = int64(QueuePerSlot * concurrency)
	return p
}

// Params 返回新哈希使用的参数。
func (p *Passwords) Params() Argon2Params { return p.params }

// acquire 拿一个计算名额。q 设了上限、排着的已经有那么多个时不排，返回 ErrBusy。
func (p *Passwords) acquire(ctx context.Context, q *queue) error {
	select {
	case p.slots <- struct{}{}:
		return nil
	default:
	}
	if n := q.waiting.Add(1); q.max > 0 && n > q.max {
		q.waiting.Add(-1)
		return ErrBusy
	}
	defer q.waiting.Add(-1)
	select {
	case p.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Passwords) release() { <-p.slots }

// Hash 返回 password 的 PHC 字符串。排队的太多时返回 ErrBusy；排队时 ctx 被取消返回它的错误。
func (p *Passwords) Hash(ctx context.Context, password string) (string, error) {
	salt := make([]byte, p.params.SaltLen)
	_, _ = rand.Read(salt)
	if err := p.acquire(ctx, &p.internal); err != nil {
		return "", err
	}
	defer p.release()
	if p.computing != nil {
		p.computing()
	}
	key := argon2.IDKey([]byte(password), salt, p.params.Time, p.params.Memory, p.params.Threads, p.params.KeyLen)
	return encodePHC(phcHash{memory: p.params.Memory, time: p.params.Time, threads: p.params.Threads, salt: salt, key: key}), nil
}

// check 在拿到名额之后计算。哈希无法解析时视为不相符，但照样按 dummy 的参数算一遍：
// 不然这样的账号回答得特别快，凭耗时就能把它认出来。
func (p *Passwords) check(encoded, password string) bool {
	if p.computing != nil {
		p.computing()
	}
	h, err := decodePHC(encoded)
	valid := err == nil
	if !valid {
		h = p.dummyHash
	}
	key := argon2.IDKey([]byte(password), h.salt, h.time, h.memory, h.threads, uint32(len(h.key)))
	return valid && subtle.ConstantTimeCompare(key, h.key) == 1
}

// Verify 判断 password 是否与哈希 encoded 相符，按哈希里记录的参数计算，所以旧参数生成的哈希也能校验。
// 已登录之后的重新验证用它：排队的太多时返回 ErrBusy；排队时 ctx 被取消返回它的错误。
func (p *Passwords) Verify(ctx context.Context, encoded, password string) (bool, error) {
	return p.verifyIn(ctx, &p.internal, encoded, password)
}

// TryVerify 同 Verify，用于陌生设备的登录：这一种排队的已经太多（每个名额后面 QueuePerSlot 个）时不排，返回 ErrBusy。
func (p *Passwords) TryVerify(ctx context.Context, encoded, password string) (bool, error) {
	return p.verifyIn(ctx, &p.stranger, encoded, password)
}

// TryVerifyKnown 同 TryVerify，用于已识别设备的登录，排自己的队（不占陌生设备的，也不被陌生设备占）。
func (p *Passwords) TryVerifyKnown(ctx context.Context, encoded, password string) (bool, error) {
	return p.verifyIn(ctx, &p.known, encoded, password)
}

func (p *Passwords) verifyIn(ctx context.Context, q *queue, encoded, password string) (bool, error) {
	if err := p.acquire(ctx, q); err != nil {
		return false, err
	}
	defer p.release()
	return p.check(encoded, password), nil
}

// VerifyDummy 做一次和真实校验成本相同、结果必然失败的校验，用于用户名不存在的登录。
func (p *Passwords) VerifyDummy(ctx context.Context, password string) error {
	_, err := p.Verify(ctx, p.dummy, password)
	return err
}

// TryVerifyDummy 同 VerifyDummy，排队的太多时返回 ErrBusy。
func (p *Passwords) TryVerifyDummy(ctx context.Context, password string) error {
	_, err := p.TryVerify(ctx, p.dummy, password)
	return err
}

// NeedsRehash 判断哈希是否不是用当前参数生成的（类型、版本、m、t、p、盐长、哈希长有任何不同），
// 与 argon2-cffi 的 check_needs_rehash 相同。无法解析的哈希也算需要重算。
func (p *Passwords) NeedsRehash(encoded string) bool {
	h, err := decodePHC(encoded)
	if err != nil {
		return true
	}
	return h.memory != p.params.Memory || h.time != p.params.Time || h.threads != p.params.Threads ||
		uint32(len(h.salt)) != p.params.SaltLen || uint32(len(h.key)) != p.params.KeyLen
}

// CheckPolicy 检查新密码能否接受；不能接受时返回 400 weak_password，说明可以直接给用户看。
// 长度按字符计。用户名不足 3 个字符时不做"包含用户名"的检查（太短的子串会误伤）。
// 强度用 zxcvbn 评分，至少 3 分；用户名、显示名和 arris 作为额外的易猜词。
func (p *Passwords) CheckPolicy(password, username, displayName string) error {
	n := utf8.RuneCountInString(password)
	if n < p.MinLength {
		return weakPassword(fmt.Sprintf("密码至少 %d 位", p.MinLength))
	}
	if n > MaxPasswordLength {
		return weakPassword(fmt.Sprintf("密码不能超过 %d 位", MaxPasswordLength))
	}
	if utf8.RuneCountInString(username) >= 3 && strings.Contains(strings.ToLower(password), strings.ToLower(username)) {
		return weakPassword("密码不能包含用户名")
	}
	if zxcvbn.PasswordStrength(firstRunes(password, policyCheckRunes), []string{username, displayName, "arris"}).Score < MinPasswordScore {
		return weakPassword("密码太容易被猜到")
	}
	return nil
}

// MinPasswordScore 是新密码至少要达到的 zxcvbn 评分（0–4）。
const MinPasswordScore = 3

func weakPassword(message string) error {
	return apperr.BadRequest("weak_password", message)
}

func firstRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// TempPassword 生成一个临时密码（16 个字符，约 92 位熵）。临时密码不过强度检查，
// 账号首次登录后必须改掉。
func TempPassword() string {
	return randomString(tempAlphabet, TempPasswordLength)
}
