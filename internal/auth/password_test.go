package auth

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"

	"arris/internal/apperr"
)

// 测试里用低成本参数（同 argon2-cffi 的 PasswordHasher(time_cost=1, memory_cost=1024, parallelism=1)），
// 只有 TestProductionParameters 用正式参数。
func cheapParams() Argon2Params {
	return Argon2Params{Time: 1, Memory: 1024, Threads: 1, SaltLen: 16, KeyLen: 32}
}

func newCheapPasswords() *Passwords { return NewPasswords(12, 2, cheapParams()) }

func idKey(password string, salt []byte, p Argon2Params) []byte {
	return argon2.IDKey([]byte(password), salt, p.Time, p.Memory, p.Threads, p.KeyLen)
}

// 以下哈希由 argon2-cffi 23.1.0 生成（PasswordHasher 默认参数，或 low_level.hash_secret 指定盐）。
const (
	// PasswordHasher().hash("plum-orbit-canyon-47")
	cffiProdHash = "$argon2id$v=19$m=65536,t=3,p=4$NnvHx557mOTSaO1svURSIw$MPTri9DgvKlCcMXb03V76xklkHd7548AmDqGoMr04Sc"
	// hash_secret(b"plum-orbit-canyon-47", b"0123456789abcdef", t=3, m=65536, p=4, hash_len=32, type=ID)
	cffiProdFixedSalt = "$argon2id$v=19$m=65536,t=3,p=4$MDEyMzQ1Njc4OWFiY2RlZg$OmDBbkwqlnZjFgWxJ6lzuaZTyyj3foA2LYaLha5L6oQ"
	// PasswordHasher(time_cost=1, memory_cost=1024, parallelism=1).hash("violet-harbor-lantern-82")
	cffiCheapHash = "$argon2id$v=19$m=1024,t=1,p=1$uX31ydAiTVF+hs4YAU6xjQ$LMB4FMpDNRczmssq1hGPwPpNDGvG6M0/iLx6/rva+/E"
	// hash_secret("密码-unicode-测试".encode(), b"saltsaltsaltsalt", t=1, m=1024, p=1, hash_len=32, type=ID)
	cffiCheapFixedSalt = "$argon2id$v=19$m=1024,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$X6Fni7IrTWd7nTpG8uXkpccW3AGWOxhZHROCqG3p9nA"
)

// 正式参数下：argon2-cffi 生成的哈希能校验，我们生成的哈希和 argon2-cffi 逐字节相同，且不会被判为需要重算。
func TestProductionParameters(t *testing.T) {
	ctx := context.Background()
	p := NewPasswords(12, 1, DefaultArgon2Params())
	if got := p.Params(); got != (Argon2Params{Time: 3, Memory: 65536, Threads: 4, SaltLen: 16, KeyLen: 32}) {
		t.Fatalf("默认参数 = %+v，应与 argon2-cffi 的 PasswordHasher() 相同", got)
	}

	for _, h := range []string{cffiProdHash, cffiProdFixedSalt} {
		ok, err := p.Verify(ctx, h, "plum-orbit-canyon-47")
		if err != nil || !ok {
			t.Fatalf("argon2-cffi 的哈希 %s 校验失败: %v, %v", h, ok, err)
		}
		if p.NeedsRehash(h) {
			t.Fatalf("参数相同的哈希不应需要重算: %s", h)
		}
	}
	if ok, _ := p.Verify(ctx, cffiProdHash, "plum-orbit-canyon-48"); ok {
		t.Fatal("错误的密码通过了校验")
	}

	h, err := decodePHC(cffiProdFixedSalt)
	if err != nil {
		t.Fatal(err)
	}
	params := DefaultArgon2Params()
	key := idKey("plum-orbit-canyon-47", h.salt, params)
	if got := encodePHC(phcHash{memory: params.Memory, time: params.Time, threads: params.Threads, salt: h.salt, key: key}); got != cffiProdFixedSalt {
		t.Fatalf("同样的盐和参数，编码结果与 argon2-cffi 不同:\n got %s\nwant %s", got, cffiProdFixedSalt)
	}

	fresh, err := p.Hash(ctx, "violet-harbor-lantern-82")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(fresh, "$argon2id$v=19$m=65536,t=3,p=4$") {
		t.Fatalf("新哈希的格式不对: %s", fresh)
	}
	if p.NeedsRehash(fresh) {
		t.Fatal("刚生成的哈希不应需要重算")
	}
	if !p.NeedsRehash(cffiCheapHash) {
		t.Fatal("低成本参数的哈希在正式参数下应需要重算")
	}
}

func TestCheapHashesAreCompatibleToo(t *testing.T) {
	ctx := context.Background()
	p := newCheapPasswords()
	if ok, err := p.Verify(ctx, cffiCheapHash, "violet-harbor-lantern-82"); err != nil || !ok {
		t.Fatalf("argon2-cffi 低成本哈希校验失败: %v, %v", ok, err)
	}
	if ok, err := p.Verify(ctx, cffiCheapFixedSalt, "密码-unicode-测试"); err != nil || !ok {
		t.Fatalf("中文密码的哈希校验失败（密码应按 UTF-8 计算）: %v, %v", ok, err)
	}
	h, err := decodePHC(cffiCheapFixedSalt)
	if err != nil {
		t.Fatal(err)
	}
	key := idKey("密码-unicode-测试", h.salt, cheapParams())
	if got := encodePHC(phcHash{memory: 1024, time: 1, threads: 1, salt: h.salt, key: key}); got != cffiCheapFixedSalt {
		t.Fatalf("编码结果与 argon2-cffi 不同:\n got %s\nwant %s", got, cffiCheapFixedSalt)
	}
	if p.NeedsRehash(cffiCheapHash) {
		t.Fatal("参数相同时不应需要重算")
	}
	if !p.NeedsRehash(cffiProdHash) {
		t.Fatal("参数不同时应需要重算")
	}
}

func TestHashAndVerify(t *testing.T) {
	ctx := context.Background()
	p := newCheapPasswords()
	h1, err := p.Hash(ctx, "violet-harbor-lantern-82")
	if err != nil {
		t.Fatal(err)
	}
	h2, _ := p.Hash(ctx, "violet-harbor-lantern-82")
	if h1 == h2 {
		t.Fatal("同一个密码两次哈希应因盐不同而不同")
	}
	if !strings.HasPrefix(h1, "$argon2id$v=19$m=1024,t=1,p=1$") {
		t.Fatalf("格式不对: %s", h1)
	}
	for _, c := range []struct {
		password string
		want     bool
	}{
		{"violet-harbor-lantern-82", true},
		{"violet-harbor-lantern-83", false},
		{"Violet-harbor-lantern-82", false},
		{"", false},
	} {
		if ok, err := p.Verify(ctx, h1, c.password); err != nil || ok != c.want {
			t.Errorf("Verify(%q) = %v, %v; want %v", c.password, ok, err, c.want)
		}
	}
}

func TestPHCDecodingFollowsTheReferenceRules(t *testing.T) {
	good := "$argon2id$v=19$m=1024,t=1,p=1$c2FsdHNhbHRzYWx0c2FsdA$X6Fni7IrTWd7nTpG8uXkpccW3AGWOxhZHROCqG3p9nA"
	if _, err := decodePHC(good); err != nil {
		t.Fatalf("合法的哈希解析失败: %v", err)
	}
	bad := map[string]string{
		"其他类型":        strings.Replace(good, "$argon2id$", "$argon2i$", 1),
		"没有版本号":       strings.Replace(good, "$v=19", "", 1),
		"旧版本":         strings.Replace(good, "v=19", "v=16", 1),
		"参数顺序不对":      strings.Replace(good, "m=1024,t=1,p=1", "t=1,m=1024,p=1", 1),
		"多出参数":        strings.Replace(good, "p=1$", "p=1,keyid=abc$", 1),
		"缺参数":         strings.Replace(good, ",p=1", "", 1),
		"前导零":         strings.Replace(good, "m=1024", "m=01024", 1),
		"负数":          strings.Replace(good, "t=1", "t=-1", 1),
		"空值":          strings.Replace(good, "t=1", "t=", 1),
		"轮数为零":        strings.Replace(good, "t=1", "t=0", 1),
		"内存小于 8p":     strings.Replace(good, "m=1024,t=1,p=1", "m=7,t=1,p=1", 1),
		"内存大得离谱":      strings.Replace(good, "m=1024", "m=4294967295", 1),
		"数值溢出":        strings.Replace(good, "m=1024", "m=99999999999", 1),
		"盐带填充":        strings.Replace(good, "c2FsdHNhbHRzYWx0c2FsdA$", "c2FsdHNhbHRzYWx0c2FsdA==$", 1),
		"盐里有换行":       strings.Replace(good, "c2FsdHNh", "c2Fsd\nHNh", 1),
		"盐用了 URL 字母表": "$argon2id$v=19$m=1024,t=1,p=1$uX31ydAiTVF-hs4YAU6xjQ$LMB4FMpDNRczmssq1hGPwPpNDGvG6M0/iLx6/rva+/E",
		"末位多余的位不为零":   strings.Replace(good, "c2FsdA$", "c2FsdB$", 1),
		"盐太短":         "$argon2id$v=19$m=1024,t=1,p=1$c2FsdA$X6Fni7IrTWd7nTpG8uXkpccW3AGWOxhZHROCqG3p9nA",
		"哈希为空":        strings.TrimSuffix(good, "X6Fni7IrTWd7nTpG8uXkpccW3AGWOxhZHROCqG3p9nA"),
		"结尾有多余字符":     good + "$",
		"结尾有空白":       good + " ",
		"空字符串":        "",
		"bcrypt":      "$2b$12$abcdefghijklmnopqrstuuK5bTBNpHk5FQ3RPOcJoHbjgYtXZ0Oym",
		"明文":          "plum-orbit-canyon-47",
		"并行度超出 uint8": strings.Replace(good, "m=1024,t=1,p=1", "m=4096,t=1,p=256", 1),
	}
	p := newCheapPasswords()
	for name, s := range bad {
		if _, err := decodePHC(s); err == nil {
			t.Errorf("%s: 应拒绝 %q", name, s)
		}
		// 无法解析的哈希：校验返回"不相符"而不是报错，且需要重算。
		if ok, err := p.Verify(context.Background(), s, "密码-unicode-测试"); ok || err != nil {
			t.Errorf("%s: Verify = %v, %v; want false, nil", name, ok, err)
		}
		if !p.NeedsRehash(s) {
			t.Errorf("%s: 无法解析的哈希应需要重算", name)
		}
	}
}

func TestDummyVerificationCostsTheSame(t *testing.T) {
	p := newCheapPasswords()
	h, err := decodePHC(p.dummy)
	if err != nil {
		t.Fatalf("占位哈希无法解析: %v", err)
	}
	params := p.Params()
	if h.memory != params.Memory || h.time != params.Time || h.threads != params.Threads ||
		len(h.salt) != int(params.SaltLen) || len(h.key) != int(params.KeyLen) {
		t.Fatalf("占位哈希的参数与正式哈希不同，耗时会暴露用户名是否存在: %+v", h)
	}
	if err := p.VerifyDummy(context.Background(), "anything"); err != nil {
		t.Fatal(err)
	}
	if NewPasswords(12, 1, cheapParams()).dummy == p.dummy {
		t.Fatal("每个实例的占位哈希应是随机的")
	}
}

// 同时计算的哈希数受限：名额占满时，新的计算要排队，排队时请求取消则放弃。
func TestHashConcurrencyIsLimited(t *testing.T) {
	p := NewPasswords(12, 2, cheapParams())
	p.slots <- struct{}{}
	p.slots <- struct{}{}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := p.Hash(ctx, "x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("名额占满时 Hash 应等待并随 ctx 超时, got %v", err)
	}
	if _, err := p.Verify(ctx, cffiCheapHash, "x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("名额占满时 Verify 应等待并随 ctx 超时, got %v", err)
	}
	if err := p.VerifyDummy(ctx, "x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("名额占满时 VerifyDummy 应等待并随 ctx 超时, got %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := p.Hash(context.Background(), "x")
		done <- err
	}()
	select {
	case <-done:
		t.Fatal("名额占满时 Hash 不应开始计算")
	case <-time.After(30 * time.Millisecond):
	}
	p.release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("名额释放后排队的 Hash 应继续")
	}
	if len(p.slots) != 1 {
		t.Fatalf("计算结束后应归还名额, 占用 %d", len(p.slots))
	}
	if NewPasswords(12, 0, cheapParams()).slots == nil || cap(NewPasswords(12, -3, cheapParams()).slots) != 1 {
		t.Fatal("并发数小于 1 时应按 1 处理")
	}
}

func TestPasswordPolicy(t *testing.T) {
	p := newCheapPasswords()
	cases := []struct {
		password, username, displayName string
		want                            string // 空表示接受
	}{
		{"short", "alice", "Alice", "密码至少 12 位"},
		{"plum-orbit", "alice", "Alice", "密码至少 12 位"},
		{strings.Repeat("Ab3-", 32) + "x", "alice", "Alice", "密码不能超过 128 位"},
		{"alice-is-great-2026", "alice", "Alice", "密码不能包含用户名"},
		{"ALICE-is-great-2026", "alice", "Alice", "密码不能包含用户名"},
		{"great-2026-Alice!", "ALICE", "Alice", "密码不能包含用户名"},
		{"password1234", "alice", "Alice", "密码太容易被猜到"},
		{"qwertyuiop123", "alice", "Alice", "密码太容易被猜到"},
		{"P@ssw0rd2026", "alice", "Alice", "密码太容易被猜到"},
		{"hunter2hunter2", "alice", "Alice", "密码太容易被猜到"},
		{"plum-orbit-canyon-47", "alice", "Alice", ""},
		{"violet-harbor-lantern-82", "alice", "Alice", ""},
		// 用户名不足 3 个字符时不查"包含用户名"，否则 ab 这样的用户名几乎什么密码都不能用。
		{"plum-orbit-canyon-47-ab", "ab", "AB", ""},
		// 显示名是额外的易猜词：同一个密码，显示名换成它就变弱了。
		{"zhangsanfeng2026", "laowu", "", ""},
		{"zhangsanfeng2026", "laowu", "zhangsanfeng", "密码太容易被猜到"},
		// 长度按字符计（11 个汉字是 33 个字节，仍然算太短）。
		{"春眠不觉晓处处闻啼鸟夜", "alice", "Alice", "密码至少 12 位"},
	}
	for _, c := range cases {
		err := p.CheckPolicy(c.password, c.username, c.displayName)
		if c.want == "" {
			if err != nil {
				t.Errorf("CheckPolicy(%q, %q) = %v, 应接受", c.password, c.username, err)
			}
			continue
		}
		e, ok := apperr.As(err)
		if !ok || e.Status != 400 || e.Code != "weak_password" || e.Message != c.want {
			t.Errorf("CheckPolicy(%q, %q) = %#v, want 400 weak_password %q", c.password, c.username, err, c.want)
		}
	}

	// 最小长度来自配置，提示跟着变。
	p16 := NewPasswords(16, 1, cheapParams())
	if e, _ := apperr.As(p16.CheckPolicy("plum-orbit-can", "alice", "")); e == nil || e.Message != "密码至少 16 位" {
		t.Fatalf("最小长度 16 时的提示 = %v", e)
	}
}

func TestTempPassword(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		pw := TempPassword()
		if len(pw) != 16 {
			t.Fatalf("临时密码长度 = %d, want 16", len(pw))
		}
		for _, r := range pw {
			if !strings.ContainsRune(tempAlphabet, r) {
				t.Fatalf("临时密码含有字母表以外的字符 %q: %s", r, pw)
			}
		}
		if seen[pw] {
			t.Fatalf("临时密码重复: %s", pw)
		}
		seen[pw] = true
	}
	// 去掉了容易认错的字符。
	for _, c := range "01lIoO" {
		if strings.ContainsRune(tempAlphabet, c) {
			t.Fatalf("字母表里不应有 %q", c)
		}
	}
}

func TestFirstRunes(t *testing.T) {
	if got := firstRunes("密码abc", 3); got != "密码a" {
		t.Fatalf("firstRunes = %q", got)
	}
	if got := firstRunes("abc", 10); got != "abc" {
		t.Fatalf("firstRunes = %q", got)
	}
	if got := firstRunes("", 3); got != "" {
		t.Fatalf("firstRunes = %q", got)
	}
}

// 库里的哈希解析不了时也照样算一遍（按占位哈希的参数），耗时上和"密码错误"分不出来。
func TestUnparseableHashStillCostsAVerification(t *testing.T) {
	p := newCheapPasswords()
	computed := 0
	p.computing = func() { computed++ }
	ok, err := p.Verify(context.Background(), "$2b$12$not-an-argon2-hash", "x")
	if err != nil || ok {
		t.Fatalf("Verify = %v, %v; want false, nil", ok, err)
	}
	if computed != 1 {
		t.Fatalf("解析不了的哈希算了 %d 次，want 1（不算就能凭耗时认出这样的账号）", computed)
	}
	if ok, _ := p.Verify(context.Background(), "", ""); ok {
		t.Fatal("空哈希不应通过")
	}
}

// 排队的已经太多时，TryVerify 不排、立刻返回 ErrBusy；Verify 照样排。
func TestTryVerifyGivesUpWhenTheQueueIsFull(t *testing.T) {
	p := NewPasswords(12, 1, cheapParams())
	hold := make(chan struct{})
	started := make(chan struct{}, 1)
	p.computing = func() {
		select {
		case started <- struct{}{}:
		default:
		}
		<-hold
	}
	results := make(chan error, QueuePerSlot+2)
	// 一个在算（卡在 computing 里），QueuePerSlot 个在排队。
	go func() { _, err := p.TryVerify(context.Background(), cffiCheapHash, "x"); results <- err }()
	<-started
	for i := 0; i < QueuePerSlot; i++ {
		go func() { _, err := p.TryVerify(context.Background(), cffiCheapHash, "x"); results <- err }()
	}
	for queued(p) < QueuePerSlot {
		runtime.Gosched()
	}
	if _, err := p.TryVerify(context.Background(), cffiCheapHash, "x"); !errors.Is(err, ErrBusy) {
		t.Fatalf("排满了还排：%v", err)
	}
	if err := p.TryVerifyDummy(context.Background(), "x"); !errors.Is(err, ErrBusy) {
		t.Fatalf("TryVerifyDummy 排满了还排：%v", err)
	}
	// 不限排队的 Verify 照样排上（已登录后的重新验证用它）。
	go func() { _, err := p.Verify(context.Background(), cffiCheapHash, "x"); results <- err }()
	for queued(p) < QueuePerSlot+1 {
		runtime.Gosched()
	}
	close(hold)
	for i := 0; i < QueuePerSlot+2; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
}
