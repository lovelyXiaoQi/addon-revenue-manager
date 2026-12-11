package accounts

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"arris/internal/netease"
)

// 挑战是由哪个操作发起的（Challenge.Origin）。
const (
	ChallengeLogin   = "login"   // Login：管理员给了邮箱和密码
	ChallengeRelogin = "relogin" // Relogin：用保存的邮箱和密码
)

// Challenge 是登录途中网易要人工过的一道验证码。界面拿 Kind 和 CaptchaID 打开验证码页（netease.CaptchaFrame），
// 用户过了之后把易盾给的 validate 连同 ID 交给 AnswerChallenge。
type Challenge struct {
	ID        string `json:"id"`         // 平台生成的随机标识，回答时带回
	Kind      string `json:"kind"`       // slide / click / smart
	CaptchaID string `json:"captcha_id"` // 易盾验证码 id（32 位小写十六进制）
	AccountID int64  `json:"account_id"` // 在登录哪个账号
	Origin    string `json:"origin"`     // ChallengeLogin 或 ChallengeRelogin
	ExpiresAt int64  `json:"expires_at"` // Unix 秒；过了就要重新发起登录
}

// pendingLogin 是一次等人过验证码的登录，只放在内存里。
type pendingLogin struct {
	// 网易把"验证通过"记在这次登录的 Cookie 和 rtid 上，必须用同一个流程继续。它里面有密码。
	flow      *netease.LoginFlow
	accountID int64
	userID    int64
	origin    string
	email     string
	password  string // 只有 Login 且要保存密码时才留着，登录成功后加密入库
	save      bool
	clears    int  // 发起时账号的 clears；完成时变了，说明中途清除过凭据
	byConfirm bool // 凭 SameAccount 放行的（pinBeforeSwap）：存下时填 SwapReport
	kind      string
	captchaID string
	expiresAt time.Time
}

func (p *pendingLogin) challenge(id string) *Challenge {
	return &Challenge{
		ID: id, Kind: p.kind, CaptchaID: p.captchaID, AccountID: p.accountID, Origin: p.origin, ExpiresAt: p.expiresAt.Unix(),
	}
}

// Login 用管理员给的邮箱和密码登录账号 id（userID 是操作人，验证码挑战绑定在他身上）。
//
// 返回非 nil 的 *Challenge 表示网易要人工过验证码，之后调 AnswerChallenge；(nil, nil) 表示已经登录好：
// 会话和邮箱存下，savePassword 为真时连密码一起加密保存，为假时清掉原来保存的密码（免得留着一个可能已经过时的密码
// 去自动重新登录），随后取一次账号信息确认、更新昵称。登录带上已存会话里的设备 Cookie（只在邮箱与已存的相同时），
// 让网易认出是同一台设备。网易拒绝时什么都不改：原来能用的凭据保持原样。
//
// 错误：404 not_found；400 invalid_input（邮箱 3–100 个字符且是一行、密码 1–128 个字符）；
// 400 netease_login_failed（*LoginFailedError，文案是网易的说明；也包括"登录成功但开发者平台仍提示未登录"）；
// 409 netease_identity_mismatch（不是这个账号记下的网易身份）；409 netease_identity_unverified（见 LoginWith）。
func (m *Manager) Login(ctx context.Context, id int64, email, password string, savePassword bool, userID int64) (*Challenge, error) {
	return m.LoginWith(ctx, id, email, password, savePassword, userID, SwapOptions{})
}

// LoginWith 同 Login，带换凭据的附加条件。账号已有作品而网易身份还没记下的，登录之前先用原来的会话把身份记下（之后新
// 登录的身份要和它一样）；原来的会话核对不了时拒绝（409 netease_identity_unverified，什么都不改），除非
// opts.SameAccount——管理员确认是同一个网易账号，这时接受新登录、记下它的身份；登录完成（可能在之后的 AnswerChallenge 里）
// 时填 ctx 里的 SwapReport，调用方按它写审计。
func (m *Manager) LoginWith(ctx context.Context, id int64, email, password string, savePassword bool, userID int64,
	opts SwapOptions) (*Challenge, error) {
	ctx = Foreground(ctx) // 登录、换凭据都是人在界面上做的（见 queue.go）
	email, err := cleanEmail(email)
	if err != nil {
		return nil, err
	}
	if err := checkPassword(password); err != nil {
		return nil, err
	}
	st, tok, row, err := m.begin(ctx, id)
	if err != nil {
		return nil, err
	}
	defer st.unlock(tok)
	_, byConfirm, err := m.pinBeforeSwap(ctx, st, row, opts.SameAccount)
	if err != nil {
		return nil, err
	}
	var device *netease.Session
	if row.cookiesEnc.Valid && strings.EqualFold(row.email, email) {
		device, _ = m.openSession(row.cookiesEnc.String) // 解不开就当新设备
	}
	p := &pendingLogin{accountID: id, userID: userID, origin: ChallengeLogin, email: email, save: savePassword, clears: st.clears,
		byConfirm: byConfirm}
	if savePassword {
		p.password = password
	}
	if err := m.throttle(ctx, st); err != nil {
		return nil, err
	}
	p.flow = m.Client.NewLogin(email, password, device)
	sess, lerr := p.flow.Start(ctx)
	return m.finishLogin(ctx, st, p, sess, lerr)
}

// Relogin 用保存的邮箱和密码马上重新登录（界面上的「重新登录」）。不受自动重新登录冷却期的限制；
// 失败时把原因记进 last_error（状态不动：原来的会话可能还能用），并让自动重新登录进入冷却。
// 返回值同 Login；成功时只换会话，邮箱和密码不变。
//
// 错误：404 not_found；400 netease_no_password（没保存密码，没去找网易）；400 netease_login_failed（网易拒绝，
// *LoginFailedError）；400 netease_credentials_unreadable（保存的密码解不开，多半是换了服务器密钥）。
func (m *Manager) Relogin(ctx context.Context, id int64, userID int64) (*Challenge, error) {
	ctx = Foreground(ctx)
	st, tok, row, err := m.begin(ctx, id)
	if err != nil {
		return nil, err
	}
	defer st.unlock(tok)
	if !row.passwordEnc.Valid || row.email == "" {
		return nil, errNoPassword()
	}
	password, err := m.Box.DecryptString(row.passwordEnc.String, PurposePassword)
	if err != nil {
		return nil, errPasswordUnreadable()
	}
	var device *netease.Session
	if row.cookiesEnc.Valid {
		device, _ = m.openSession(row.cookiesEnc.String)
	}
	p := &pendingLogin{accountID: id, userID: userID, origin: ChallengeRelogin, email: row.email, clears: st.clears}
	if err := m.throttle(ctx, st); err != nil {
		return nil, err
	}
	p.flow = m.Client.NewLogin(row.email, password, device)
	sess, lerr := p.flow.Start(ctx)
	return m.finishLogin(ctx, st, p, sess, lerr)
}

// AnswerChallenge 交上用户过验证码后易盾给的 validate，接着那次登录。可能成功（返回 nil, nil），也可能还要再过一道
// （答错了，或网易换了一种验证码）——这时返回新的 *Challenge（新的 ID），同一个登录流程继续用。
// 每个挑战只能回答一次，回答后不论结果都作废；validate 格式不对时不作废。挑战不存在、已过期、不是 userID 发起的，
// 都返回 404 netease_challenge_expired（别人的挑战不会因此作废）。
// 回答之前想知道挑战属于哪个账号、由什么操作发起（写审计用），调 LookupChallenge。
//
// 错误：400 invalid_input（validate 为空、超过 4096 个字符或不是一行）；404 netease_challenge_expired；
// 400 netease_login_failed（*LoginFailedError）；409 netease_credentials_changed（等验证期间凭据被修改或清除了）。
func (m *Manager) AnswerChallenge(ctx context.Context, challengeID, validate string, userID int64) (*Challenge, error) {
	validate = strings.TrimSpace(validate)
	switch {
	case validate == "":
		return nil, invalidInput("未完成安全验证")
	case len(validate) > maxValidateLen || hasControl(validate):
		return nil, invalidInput("安全验证结果格式不对")
	}
	p := m.takeChallenge(challengeID, userID)
	if p == nil {
		return nil, errChallengeExpired()
	}
	ctx = Foreground(ctx)
	st, tok, _, err := m.begin(ctx, p.accountID)
	if err != nil {
		return nil, err
	}
	defer st.unlock(tok)
	if err := m.throttle(ctx, st); err != nil {
		return nil, err
	}
	sess, lerr := p.flow.Answer(ctx, validate)
	return m.finishLogin(ctx, st, p, sess, lerr)
}

// LookupChallenge 返回 userID 发起的、还没过期的挑战，不作废它；没有时第二个返回值为 false。
func (m *Manager) LookupChallenge(challengeID string, userID int64) (*Challenge, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(m.now())
	p, ok := m.challenges[challengeID]
	if !ok || p.userID != userID {
		return nil, false
	}
	return p.challenge(challengeID), true
}

// finishLogin 处理一步登录（Start 或 Answer）的结果。持有账号的锁时调用。
func (m *Manager) finishLogin(ctx context.Context, st *accountState, p *pendingLogin, sess *netease.Session, lerr error) (*Challenge, error) {
	if lerr == nil {
		return nil, m.completeLogin(ctx, st, p, sess)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var ce *netease.CaptchaRequiredError
	if errors.As(lerr, &ce) {
		return m.park(p, ce), nil
	}
	f := describeLoginError(lerr)
	if p.origin == ChallengeRelogin {
		// 保存的密码没登上：自动重新登录也先别试了（免得一个错的密码被反复提交）。
		m.backOff(st)
		if err := m.noteError(context.WithoutCancel(ctx), p.accountID, "重新登录失败："+f.message, codeLoginFailed); err != nil {
			return nil, err
		}
	}
	return nil, errLoginFailed(f.message, f.ret)
}

// completeLogin 存下登录成功得到的会话（Login 发起的连邮箱、密码一起），然后确认一次。账号记过网易身份的，先核对再存：
// 不是同一个（或网易没给身份）就拒绝、什么都不存（errIdentityMismatch）。凭 SameAccount 放行、存下时身份仍没记下的，确认之后
// 填 ctx 里的 SwapReport（确认失败也填：凭据已经换了）。
func (m *Manager) completeLogin(ctx context.Context, st *accountState, p *pendingLogin, sess *netease.Session) error {
	if st.clears != p.clears {
		return errCredentialsChanged()
	}
	wctx := context.WithoutCancel(ctx)
	recorded, err := m.identityOf(ctx, p.accountID)
	if err != nil {
		return err
	}
	if recorded != "" {
		if err := m.throttle(ctx, st); err != nil {
			return err
		}
		info, err := m.Client.UserInfo(ctx, sess)
		switch {
		case err != nil && ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, netease.ErrNotLoggedIn):
			return errLoginFailed("网易登录成功，开发者平台仍提示未登录", 0)
		case err != nil:
			return errNeteasePrefixed("核对网易身份失败：", err)
		}
		if err := checkIdentity(recorded, info.UserID); err != nil {
			return err
		}
		// 核对的正是记下的身份：暂停的取数恢复。
		if err := m.unblockIdentity(wctx, p.accountID); err != nil {
			return err
		}
	}
	sealed, err := m.sealSession(sess)
	if err != nil {
		return err
	}
	now := m.now().Unix()
	if p.origin == ChallengeLogin {
		var password sql.NullString
		if p.save {
			enc, err := m.Box.EncryptString(p.password, PurposePassword)
			if err != nil {
				return err
			}
			password = sql.NullString{String: enc, Valid: true}
		}
		_, err = m.DB.ExecContext(wctx,
			`UPDATE netease_accounts SET email = ?, password_enc = ?, cookies_enc = ?, session_state = 'ok',
			        last_login_at = ?, last_error = NULL, last_error_code = NULL, last_error_at = NULL, updated_at = ?
			 WHERE id = ?`, p.email, password, sealed, now, now, p.accountID)
		if err != nil {
			return err
		}
	} else {
		// 只换会话。等验证码期间邮箱被换掉、密码被清掉了，这次用旧凭据登上的就不算数。
		res, err := m.DB.ExecContext(wctx,
			`UPDATE netease_accounts SET cookies_enc = ?, session_state = 'ok', last_login_at = ?, last_error = NULL, last_error_code = NULL, last_error_at = NULL
			 WHERE id = ? AND email = ? AND password_enc IS NOT NULL`, sealed, now, p.accountID, p.email)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return errCredentialsChanged()
		}
	}
	sess.ResetChanged()
	resetBackoff(st)
	err = m.confirmLogin(ctx, st, p.accountID, sess)
	if p.byConfirm && recorded == "" {
		m.reportSameAccount(ctx, p.accountID)
	}
	return err
}

// confirmLogin 登录成功后马上取一次账号信息（浏览器登录后也是这样）：确认开发者平台认这次登录，顺带拿到昵称。
// 只有网易说未登录才算登录失败。网络之类的问题不记：登录本身已经成功了，账号的 error 状态只由 Check、KeepAlive 判定。
func (m *Manager) confirmLogin(ctx context.Context, st *accountState, id int64, sess *netease.Session) error {
	var nickname, identity, payType string
	callErr, err := m.attempt(ctx, st, id, sess, func(s *netease.Session) error {
		info, err := m.Client.UserInfo(ctx, s)
		if err == nil {
			nickname, identity, payType = info.Nickname, info.UserID, info.PayType
		}
		return err
	})
	wctx := context.WithoutCancel(ctx)
	switch {
	case err != nil:
		if ctx.Err() != nil {
			return nil // 登录已经存好，只是确认被取消了
		}
		return err
	case callErr == nil:
		return m.markOK(wctx, id, &nickname, &identity, &payType)
	case errors.Is(callErr, netease.ErrNotLoggedIn):
		msg := "网易登录成功，开发者平台仍提示未登录"
		if err := m.markExpired(wctx, id, msg, codeLoginFailed); err != nil {
			return err
		}
		return errLoginFailed(msg, 0)
	default:
		return nil // 昵称等下一次检查时再取
	}
}

// ───────────────────────── 验证码挑战（只在内存里）─────────────────────────

// park 把等验证码的登录留在内存里，返回给界面的挑战。每个用户同时只有一个：发起新的就作废他原来的；
// 总数到上限时先挤掉最早过期的。
func (m *Manager) park(p *pendingLogin, ce *netease.CaptchaRequiredError) *Challenge {
	now := m.now()
	p.kind, p.captchaID, p.expiresAt = ce.Kind, ce.CaptchaID, now.Add(challengeTTL)
	id := rand.Text()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.challenges == nil {
		m.challenges = make(map[string]*pendingLogin)
	}
	m.pruneLocked(now)
	for k, q := range m.challenges {
		if q.userID == p.userID {
			m.forgetLocked(k)
		}
	}
	for len(m.challenges) >= maxChallenges {
		oldest := ""
		for k, q := range m.challenges {
			if oldest == "" || q.expiresAt.Before(m.challenges[oldest].expiresAt) {
				oldest = k
			}
		}
		m.forgetLocked(oldest)
	}
	m.challenges[id] = p
	return p.challenge(id)
}

// forgetLocked 作废一个挑战：从表里删掉，并放开它拿着的密码和登录流程（流程里也有密码），让它们尽快被回收。
func (m *Manager) forgetLocked(id string) {
	if p, ok := m.challenges[id]; ok {
		p.password, p.flow = "", nil
		delete(m.challenges, id)
	}
}

// takeChallenge 取出并作废 userID 的一个没过期的挑战；不是他的不动。
func (m *Manager) takeChallenge(id string, userID int64) *pendingLogin {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked(m.now())
	p, ok := m.challenges[id]
	if !ok || p.userID != userID {
		return nil
	}
	delete(m.challenges, id)
	return p
}

// PruneChallenges 清掉过期的验证码挑战，返回清掉了几个。过期的挑战拿着管理员输入的网易密码：以前只在有人再发起、
// 回答挑战或者保活（10 分钟一次）时才顺带清掉，最多在内存里多留十几分钟；serve 每分钟调一次它。
func (m *Manager) PruneChallenges() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pruneLocked(m.now())
}

func (m *Manager) pruneChallenges() { m.PruneChallenges() }

// pruneLocked 删掉过期的挑战：它们拿着密码，不能一直留着。
func (m *Manager) pruneLocked(now time.Time) int {
	n := 0
	for k, p := range m.challenges {
		if !now.Before(p.expiresAt) {
			m.forgetLocked(k)
			n++
		}
	}
	return n
}

func (m *Manager) dropChallenges(accountID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, p := range m.challenges {
		if p.accountID == accountID {
			m.forgetLocked(k)
		}
	}
}

// ───────────────────────── 导入 Cookie、清除凭据 ─────────────────────────

// ImportCookie 用管理员从浏览器复制来的 Cookie 登录账号 id。认的写法见 netease.SessionFromCookieHeader
// （请求头的值、带 "Cookie:" 前缀、多行 Set-Cookie、只有 NTES_SESS 的值）。先调一次账号信息确认它有效，
// 有效才保存（状态 ok，更新昵称、登录时间和确认时间），无效什么都不改。原来会话里的设备 Cookie 会并进来，
// 下次用密码登录时网易还能认出是同一台设备。保存的邮箱和密码不动。
//
// 网易身份（users/me 的 user_id）：账号还没记过就记下；记过而这次不一样（或网易没给）就拒绝、什么都不改。账号已有作品
// 而身份还没记下的，先用原来的会话记下（见 ImportCookieWith）。
//
// 错误：404 not_found；400 bad_cookie（解析不了）；400 netease_cookie_invalid（网易说未登录）；
// 409 netease_identity_mismatch（不是这个账号记下的网易身份）；409 netease_identity_unverified（见 ImportCookieWith）；
// 502 netease_error（连不上网易等，没法确认）。
func (m *Manager) ImportCookie(ctx context.Context, id int64, raw string) (*Account, error) {
	return m.ImportCookieWith(ctx, id, raw, SwapOptions{})
}

// ImportCookieWith 同 ImportCookie，带换凭据的附加条件：账号已有作品而网易身份还没记下的，先用原来的会话把身份记下，
// 粘贴的 Cookie 要和它一样；原来的会话核对不了时拒绝（409 netease_identity_unverified，什么都不改），除非
// opts.SameAccount——管理员确认是同一个网易账号，这时接受、记下这个 Cookie 的身份，并填 ctx 里的 SwapReport（调用方按它
// 写审计）。
func (m *Manager) ImportCookieWith(ctx context.Context, id int64, raw string, opts SwapOptions) (*Account, error) {
	sess, err := netease.SessionFromCookieHeader(raw)
	if err != nil {
		return nil, errBadCookie(err.Error())
	}
	ctx = Foreground(ctx)
	st, tok, row, err := m.begin(ctx, id)
	if err != nil {
		return nil, err
	}
	defer st.unlock(tok)
	recorded, byConfirm, err := m.pinBeforeSwap(ctx, st, row, opts.SameAccount)
	if err != nil {
		return nil, err
	}
	if err := m.throttle(ctx, st); err != nil {
		return nil, err
	}
	info, err := m.Client.UserInfo(ctx, sess)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, netease.ErrNotLoggedIn):
		return nil, errCookieInvalid()
	default:
		return nil, errNeteasePrefixed("校验 Cookie 失败：", err)
	}
	if err := checkIdentity(recorded, info.UserID); err != nil {
		return nil, err
	}
	if row.cookiesEnc.Valid {
		if prev, err := m.openSession(row.cookiesEnc.String); err == nil {
			if merged, err := withDeviceCookies(sess, prev); err == nil {
				sess = merged
			}
		}
	}
	sealed, err := m.sealSession(sess)
	if err != nil {
		return nil, err
	}
	now := m.now().Unix()
	_, err = m.DB.ExecContext(context.WithoutCancel(ctx),
		`UPDATE netease_accounts SET cookies_enc = ?, session_state = 'ok', nickname = COALESCE(NULLIF(?, ''), nickname),
		        pay_type = COALESCE(NULLIF(?, ''), pay_type), netease_user_id = COALESCE(netease_user_id, NULLIF(?, '')),
		        identity_mismatch_at = CASE WHEN netease_user_id = NULLIF(?, '') THEN NULL ELSE identity_mismatch_at END,
		        last_login_at = ?, last_ok_at = ?, last_error = NULL, last_error_code = NULL, last_error_at = NULL, updated_at = ?
		 WHERE id = ?`, sealed, info.Nickname, info.PayType, info.UserID, info.UserID, now, now, now, id)
	if err != nil {
		return nil, err
	}
	resetBackoff(st)
	if byConfirm {
		m.reportSameAccount(ctx, id)
	}
	return m.Get(ctx, id)
}

// withDeviceCookies 把 prev 里的设备 Cookie（见 netease.Session.Persistent）并进粘贴来的会话 s；
// s 里已经有同名 Cookie 的不并，免得同名的两个值一起发出去。
// 会话的 JSON 格式见 netease.Session.MarshalJSON：{"cookies":[{name,value,domain,path,expires,secure}]}。
func withDeviceCookies(s, prev *netease.Session) (*netease.Session, error) {
	pasted, err := cookieList(s)
	if err != nil {
		return nil, err
	}
	device, err := cookieList(prev.Persistent())
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool, len(pasted))
	merged := make([]json.RawMessage, 0, len(pasted)+len(device))
	for _, c := range pasted {
		names[c.name] = true
		merged = append(merged, c.raw)
	}
	for _, c := range device {
		if !names[c.name] {
			merged = append(merged, c.raw)
		}
	}
	data, err := json.Marshal(struct {
		Cookies []json.RawMessage `json:"cookies"`
	}{merged})
	if err != nil {
		return nil, err
	}
	out := &netease.Session{}
	if err := out.UnmarshalJSON(data); err != nil {
		return nil, err
	}
	return out, nil
}

type rawCookie struct {
	name string
	raw  json.RawMessage
}

func cookieList(s *netease.Session) ([]rawCookie, error) {
	data, err := s.MarshalJSON()
	if err != nil {
		return nil, err
	}
	var jar struct {
		Cookies []json.RawMessage `json:"cookies"`
	}
	if err := json.Unmarshal(data, &jar); err != nil {
		return nil, err
	}
	out := make([]rawCookie, 0, len(jar.Cookies))
	for _, raw := range jar.Cookies {
		var c struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, err
		}
		out = append(out, rawCookie{name: c.Name, raw: raw})
	}
	return out, nil
}

// ClearCredentials 清除账号的邮箱、密码和会话（密文一并清空），状态回到 none；昵称和历史时间保留。
// 这个账号等验证码的登录一并作废。之后要重新登录或导入 Cookie 才能再用。错误：404 not_found。
func (m *Manager) ClearCredentials(ctx context.Context, id int64) (*Account, error) {
	ctx = Foreground(ctx) // 不调网易，只是别排在一串后台请求后面
	st, tok, _, err := m.begin(ctx, id)
	if err != nil {
		return nil, err
	}
	defer st.unlock(tok)
	_, err = m.DB.ExecContext(ctx,
		`UPDATE netease_accounts SET email = NULL, password_enc = NULL, cookies_enc = NULL, session_state = 'none',
		        last_error = NULL, last_error_code = NULL, last_error_at = NULL, updated_at = ?
		 WHERE id = ?`, m.now().Unix(), id)
	if err != nil {
		return nil, err
	}
	st.clears++
	resetBackoff(st)
	m.dropChallenges(id)
	return m.Get(ctx, id)
}
