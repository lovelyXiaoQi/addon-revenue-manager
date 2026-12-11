package iam

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"arris/internal/apperr"
	"arris/internal/auth"
	"arris/internal/brand"
	"arris/internal/db"
)

// 重新验证（改密码、设置和更换身份验证器、停用双因素身份认证、重新生成恢复码、身份确认）：
//
//   - 密码按账号单独计数（auth.ScopeReauth，上限 Throttle.MaxReauth）：门外的人撞密码把用户名锁了，已登录的人照样能
//     改密码；已登录的会话也不能借这些接口绕过登录的限次去试密码。
//   - 动态验证码、恢复码按账号另外计数（auth.ScopeFactor，上限 Throttle.MaxFactor），只有它自己验证成功才清零；
//     密码对了不清它，"输错几次动态验证码、再做一次只要密码的操作"清不掉第二因素的计数。
//   - 算哈希之前就在写事务里占名额（进行中的也算），并发的一批请求里能被校验的不会比上限多；同一个账号同时在算的
//     哈希（含改密码时算新密码的哈希）和登录共用一把闸门（HashGate），最多 auth.MaxHashesPerAccount 个。
//   - 密码的名额只在操作真的做成时记成功：密码对了、第二因素错了，或者别的原因没做成，名额撤销（不计失败，也不清零）。
//   - 密码、动态验证码、恢复码输错都写审计 auth.reauth_failed（详情是哪个操作、错的是哪一样）。

// 重新验证的操作，写进 auth.reauth_failed 的详情（op）。
const (
	opPasswordChange = "password_change"
	opTOTPSetup      = "totp_setup"
	opTOTPEnable     = "totp_enable"
	opTOTPDisable    = "totp_disable"
	opRecoveryCodes  = "recovery_codes"
	opStepUp         = "reauth"
)

// reasonPassword 是 auth.reauth_failed 的详情里"错的是密码"（第二因素错的记 totp 或 recovery）。
const reasonPassword = "password"

// reauth 是一次进行中的重新验证：密码的名额，和它在账号哈希闸门里的位置。
type reauth struct {
	p     *Principal
	op    string
	tk    *auth.Ticket
	g     *settleGuard
	leave func()
}

// close 在 defer 里调用：让出哈希闸门里的位置（多调用无害），没结算的名额撤销。
func (r *reauth) close() {
	r.leave()
	r.g.release()
}

func (s *Service) reauthAttempt(p *Principal, scope string) auth.Attempt {
	uid := p.UserID
	return auth.Attempt{Scope: scope, UserKey: s.userKey(p.Username), UserID: &uid, IP: p.Client.IP}
}

// detached 是不随请求取消、有期限的上下文：已经发生的失败要记下来，请求断了也一样。
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}

// beginReauth 检查重新验证的次数（needFactor 时第二因素的也看：第二因素被锁时不再替人验密码；两个都满时回答要等更久的
// 那个），code 正是刚用过的那一组动态验证码时直接回答 400 totp_code_reused（不算哈希、不计数），占进这个账号的
// 哈希闸门，占一个密码的名额，再校验密码（事务外）。密码不对时记失败、写审计、返回 400 invalid_password；对了返回
// 进行中的重新验证，调用方 defer r.close()，在自己的事务里做完剩下的检查后结算（r.g.done 记下事务有没有提交）。
// 被锁时返回 429 too_many_attempts，同一个账号在算的太多时 503 busy。
func (s *Service) beginReauth(ctx context.Context, p *Principal, password, code, op string, needFactor bool) (*reauth, error) {
	att := s.reauthAttempt(p, auth.ScopeReauth)
	atts := []auth.Attempt{att}
	if needFactor {
		atts = append(atts, s.reauthAttempt(p, auth.ScopeFactor))
	}
	if err := s.precheck(ctx, atts...); err != nil {
		return nil, err
	}
	if needFactor && code != "" {
		// 事务里还会再认一次（verifyFactor）；这里先认出来，免得为一次注定不接受的提交算哈希。
		reused, err := s.codeReused(ctx, s.DB, p.UserID, code)
		if err != nil {
			return nil, err
		}
		if reused {
			return nil, errTOTPCodeReused()
		}
	}
	leave, ok := s.HashGate.Enter(accountGate(p.UserID))
	if !ok {
		return nil, errBusy()
	}
	tk, err := s.reserveIn(ctx, att)
	if err != nil {
		leave()
		return nil, err
	}
	r := &reauth{p: p, op: op, tk: tk, g: s.guard(ctx, tk), leave: leave}
	var hash string
	err = s.DB.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id = ?`, p.UserID).Scan(&hash)
	var good bool
	if err == nil {
		good, err = s.Passwords.Verify(ctx, hash, password)
	}
	if err != nil {
		r.close()
		if errors.Is(err, auth.ErrBusy) {
			return nil, errBusy()
		}
		return nil, err
	}
	if !good {
		dctx, cancel := detached(ctx)
		defer cancel()
		committed, err := s.txCommitted(dctx, func(tx *sql.Tx) (error, error) {
			return nil, s.reauthFailed(dctx, tx, p, tk, op, reasonPassword)
		})
		r.g.done = committed
		r.close()
		if err != nil {
			return nil, err
		}
		return nil, errInvalidPassword()
	}
	return r, nil
}

// reauthFailed 把一个重新验证的名额（密码的或第二因素的）记成失败，写 auth.reauth_failed（详情：操作 op、错的是
// reason：password / totp / recovery）；这一次让它刚好被锁时再写 auth.reauth_locked 或 auth.factor_locked。
func (s *Service) reauthFailed(ctx context.Context, tx *sql.Tx, p *Principal, tk *auth.Ticket, op, reason string) error {
	reached, err := s.Throttle.Fail(ctx, tx, tk)
	if err != nil {
		return err
	}
	var detail fields
	detail.add("op", op)
	detail.add("reason", reason)
	if err := s.recordBy(ctx, tx, p, "auth.reauth_failed", "", detail); err != nil {
		return err
	}
	return s.recordLocks(ctx, tx, tk.Attempt, reached, &userRow{ID: p.UserID, Username: p.Username}, p.Client.IP, p)
}

// verifyFactor 在事务里校验动态验证码或恢复码：第二因素自己占一个名额（ScopeFactor），错了记它的失败、写审计，
// 密码的名额撤销（密码是对的，这次不算密码输错），返回 fail（调用方提交事务，把失败记录留下）；对了记它的成功
// （第二因素的计数清零）。是刚用过的那一组动态验证码时两个名额都撤销、返回 400 totp_code_reused（不算输错）。
// 第二因素被锁时撤销密码的名额、返回 429（密码那一路也满了时取要等更久的那个）。
func (s *Service) verifyFactor(ctx context.Context, tx *sql.Tx, r *reauth, code string) (fail, err error) {
	ftk, blk, err := s.Throttle.Reserve(ctx, tx, s.reauthAttempt(r.p, auth.ScopeFactor))
	if err != nil {
		return nil, err
	}
	if blk != nil {
		if err := s.Throttle.Release(ctx, tx, r.tk); err != nil {
			return nil, err
		}
		pb, err := s.Throttle.Check(ctx, tx, s.reauthAttempt(r.p, auth.ScopeReauth))
		if err != nil {
			return nil, err
		}
		return errTooManyAttempts(longer(blk, pb).RetryAfter), nil
	}
	factor, err := s.checkSecondFactor(ctx, tx, r.p.UserID, code)
	if err != nil {
		return nil, err
	}
	if factor == factorReused {
		for _, tk := range []*auth.Ticket{ftk, r.tk} {
			if err := s.Throttle.Release(ctx, tx, tk); err != nil {
				return nil, err
			}
		}
		return errTOTPCodeReused(), nil
	}
	if factor == "" {
		if err := s.Throttle.Release(ctx, tx, r.tk); err != nil {
			return nil, err
		}
		kind := secondFactorKind(code)
		if err := s.reauthFailed(ctx, tx, r.p, ftk, r.op, kind); err != nil {
			return nil, err
		}
		if kind == factorRecovery {
			return errInvalidRecovery(), nil
		}
		return errInvalidTOTP(), nil
	}
	_, err = s.Throttle.Succeed(ctx, tx, ftk)
	return nil, err
}

// liveOrRelease 确认会话还在；不在时撤销密码的名额（这不是一次失败的验证）并返回 401。
func (s *Service) liveOrRelease(ctx context.Context, tx *sql.Tx, p *Principal, tk *auth.Ticket) (fail, err error) {
	if err := s.requireLiveSession(ctx, tx, p); err != nil {
		if rerr := s.Throttle.Release(ctx, tx, tk); rerr != nil {
			return nil, rerr
		}
		return err, nil
	}
	return nil, nil
}

// totpEnabledNow 按库里现在的值判断账号是否启用了双因素身份认证（请求开始时加载的 Principal 可能已经过时）。
func totpEnabledNow(ctx context.Context, q db.Querier, userID int64) (bool, error) {
	var on bool
	err := q.QueryRowContext(ctx, `SELECT totp_secret_enc IS NOT NULL FROM users WHERE id = ?`, userID).Scan(&on)
	return on, err
}

// codeReused 判断 code 是不是账号 userID 最后一次被接受的那一组动态验证码（见 auth.TOTPReused）。
func (s *Service) codeReused(ctx context.Context, q db.Querier, userID int64, code string) (bool, error) {
	var enc sql.NullString
	var last sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT totp_secret_enc, totp_last_step FROM users WHERE id = ?`, userID).Scan(&enc, &last)
	if err != nil || !enc.Valid || !last.Valid {
		return false, err
	}
	secretB32, err := s.Box.DecryptString(enc.String, auth.TOTPSecretPurpose)
	if err != nil {
		return false, err
	}
	return auth.TOTPReused(secretB32, code, ptrInt(last), s.Now()), nil
}

// longer 返回两个限次里要等更久的那个（可以有 nil）。
func longer(a, b *auth.Block) *auth.Block {
	if a == nil || (b != nil && b.RetryAfter > a.RetryAfter) {
		return b
	}
	return a
}

// hashNew 算新密码的哈希；排队的太多时回答 503 busy。
func (s *Service) hashNew(ctx context.Context, password string) (string, error) {
	hash, err := s.Passwords.Hash(ctx, password)
	if errors.Is(err, auth.ErrBusy) {
		return "", errBusy()
	}
	return hash, err
}

// hashNewFor 是管理员替别人算新密码的哈希（新建账号的临时密码、重置密码）：先占进操作人自己的账号哈希闸门
// （和他的登录、重新验证同一格，同时最多 auth.MaxHashesPerAccount 个，多的 503 busy），一个管理员连发新建账号的
// 请求占不满全站的哈希队列。
func (s *Service) hashNewFor(ctx context.Context, actor *Principal, password string) (string, error) {
	leave, ok := s.HashGate.Enter(accountGate(actor.UserID))
	if !ok {
		return "", errBusy()
	}
	defer leave()
	return s.hashNew(ctx, password)
}

// ChangePasswordInput 是改密码的请求。Code 是动态验证码或恢复码，账号启用了双因素身份认证时必填。
type ChangePasswordInput struct {
	CurrentPassword string
	NewPassword     string
	Code            string
}

// ChangePassword 修改自己的密码。受限会话（还没改初始密码、还没设置双因素身份认证）也能用。
// 新密码先检查（和当前一样、强度不够的直接拒，不做任何验证，也不碰限次），再验证当前密码；启用了双因素身份认证的账号
// 还要动态验证码或恢复码。成功后该账号的全部会话（包括当前这个）都作废，并新发一个会话（沿用当前会话的绝对过期时间，
// 不能靠反复改密码续期；没确认过身份）：HTTP 层要换 Cookie，前端换 CSRF 令牌；这个账号发出的"已识别设备"标记也
// 全部作废（下次登录时重新发），访问令牌全部吊销（auth.tokens_revoked_all）。
//
// 错误：400 invalid_input；400 weak_password（与当前密码相同，或不满足强度要求）；400 second_factor_required（启用了
// 双因素身份认证、没带动态验证码）；400 totp_code_reused（刚用过的那一组动态验证码，不计失败）；
// 429 too_many_attempts；503 busy；400 invalid_password（计失败）；
// 400 invalid_totp、invalid_recovery_code（计第二因素的失败）；401 not_authenticated（校验期间会话已被吊销或过期）。
func (s *Service) ChangePassword(ctx context.Context, p *Principal, in ChangePasswordInput) (*LoginResult, error) {
	if err := checkInput(in.CurrentPassword, maxPasswordInput, "当前密码"); err != nil {
		return nil, err
	}
	if err := checkInput(in.NewPassword, maxPasswordInput, "新密码"); err != nil {
		return nil, err
	}
	if runeLen(in.Code) > maxCodeInput {
		return nil, invalidInput("动态验证码或恢复码不能超过 32 个字符")
	}
	if in.NewPassword == in.CurrentPassword {
		return nil, errSamePassword()
	}
	if err := s.Passwords.CheckPolicy(in.NewPassword, p.Username, p.DisplayName); err != nil {
		return nil, err
	}
	if p.TOTPEnabled && in.Code == "" {
		return nil, errSecondFactorRequired()
	}
	r, err := s.beginReauth(ctx, p, in.CurrentPassword, in.Code, opPasswordChange, p.TOTPEnabled)
	if err != nil {
		return nil, err
	}
	defer r.close()
	hash, err := s.hashNew(ctx, in.NewPassword)
	if err != nil {
		return nil, err
	}
	r.leave()
	var result *LoginResult
	committed, err := s.txCommitted(ctx, func(tx *sql.Tx) (error, error) {
		if fail, err := s.liveOrRelease(ctx, tx, p, r.tk); fail != nil || err != nil {
			return fail, err
		}
		on, err := totpEnabledNow(ctx, tx, p.UserID)
		if err != nil {
			return nil, err
		}
		if on {
			if in.Code == "" {
				if err := s.Throttle.Release(ctx, tx, r.tk); err != nil {
					return nil, err
				}
				return errSecondFactorRequired(), nil
			}
			if fail, err := s.verifyFactor(ctx, tx, r, in.Code); fail != nil || err != nil {
				return fail, err
			}
		}
		if err := setPassword(ctx, tx, p.UserID, hash, false, s.Now().Unix()); err != nil {
			return nil, err
		}
		if _, err := s.Devices.RevokeAll(ctx, tx, p.UserID); err != nil {
			return nil, err
		}
		if err := s.revokeAllTokens(ctx, tx, p, p.UserID, p.Username, RevokePasswordChanged); err != nil {
			return nil, err
		}
		// 改密码让这个账号的所有会话失效（包括当前这个），再发一个新的。
		sess, err := s.reissueSession(ctx, tx, p)
		if err != nil {
			return nil, err
		}
		if _, err := s.Throttle.Succeed(ctx, tx, r.tk); err != nil {
			return nil, err
		}
		if err := s.recordBy(ctx, tx, p, "auth.password_changed", "", nil); err != nil {
			return nil, err
		}
		me, err := s.loadMe(ctx, tx, p.UserID, sess.CSRFToken)
		if err != nil {
			return nil, err
		}
		result = &LoginResult{Session: sess, Me: me}
		return nil, nil
	})
	r.g.done = committed
	if err != nil {
		return nil, err
	}
	return result, nil
}

// reissueSession 作废账号的全部会话（包括当前这个），给这个浏览器新发一个：身份的凭据换了（改密码、设置了双因素身份
// 认证），旧的会话令牌不再认，免得事先被偷走的令牌跟着升级。新会话沿用当前会话的绝对过期时间（不能靠它续期），
// 也没确认过身份（确认过的状态不带过去）。
func (s *Service) reissueSession(ctx context.Context, tx *sql.Tx, p *Principal) (*auth.IssuedSession, error) {
	cur, err := s.Sessions.Get(ctx, tx, p.SessionID)
	if err != nil {
		return nil, err
	}
	if cur == nil {
		// 已经过期（或被吊销）的会话不能换出一个新的来。
		return nil, errSessionExpired()
	}
	if _, err := s.Sessions.RevokeAll(ctx, tx, p.UserID); err != nil {
		return nil, err
	}
	return s.Sessions.CreateUntil(ctx, tx, p.UserID, p.Client.IP, p.Client.UserAgent, cur.ExpiresAt)
}

// setPassword 换密码哈希，并设置是否必须在下次登录后修改。
func setPassword(ctx context.Context, q db.Querier, userID int64, hash string, mustChange bool, now int64) error {
	_, err := q.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, must_change_password = ?, password_changed_at = ?, updated_at = ?
		 WHERE id = ?`, hash, mustChange, now, now, userID)
	return err
}

// clearTOTP 停用双因素身份认证：密钥、待确认的密钥、上次时间步清空，恢复码全部删除。
func clearTOTP(ctx context.Context, q db.Querier, userID, now int64) error {
	_, err := q.ExecContext(ctx,
		`UPDATE users SET totp_secret_enc = NULL, totp_pending_secret_enc = NULL, totp_pending_session_id = NULL,
		                  totp_pending_expires_at = NULL, totp_last_step = NULL, updated_at = ?
		 WHERE id = ?`, now, userID)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `DELETE FROM user_recovery_codes WHERE user_id = ?`, userID)
	return err
}

// TOTPPendingTTL 是待确认的密钥的有效期：扫码、输入动态验证码用不了这么久；过了要重新生成二维码。
const TOTPPendingTTL = 10 * time.Minute

// TOTPSetup 是开始设置身份验证器应用时返回的内容。密钥只在这里出现，库里存的是加密后的。
type TOTPSetup struct {
	Secret     string `json:"secret"`      // Base32，给不能扫码的用户手动输入
	OTPAuthURI string `json:"otpauth_uri"` // 扫码用的 otpauth:// 地址
	ExpiresAt  int64  `json:"expires_at"`  // 要在这之前确认（Unix 秒）
}

// TOTPSetupInput 是开始设置的请求。Code 只在已经启用了双因素身份认证（更换身份验证器）时需要：现在身份验证器上的
// 动态验证码或一个恢复码。
type TOTPSetupInput struct {
	Password string
	Code     string
}

// TOTPSetup 开始设置（或更换）身份验证器应用：重新验证密码（更换时再加现在的动态验证码或恢复码），生成新密钥存为
// "待确认"，返回密钥和二维码内容。待确认的密钥 10 分钟内有效，并且只能在发起它的这个会话里确认。
// 在 TOTPEnable 确认之前，原来的双因素身份认证照常有效。不写审计（输错的写 auth.reauth_failed）。
// 还没改初始密码的会话不能设置（403 password_change_required）；还没设置双因素身份认证的受限会话可以。
//
// 错误：403 password_change_required；400 invalid_input；400 second_factor_required（更换时没带动态验证码）；
// 400 totp_code_reused（更换时带的是刚用过的那一组，不计失败）；429 too_many_attempts；503 busy；
// 400 invalid_password、invalid_totp、invalid_recovery_code（都计失败）；401 not_authenticated。
func (s *Service) TOTPSetup(ctx context.Context, p *Principal, in TOTPSetupInput) (*TOTPSetup, error) {
	if p.MustChangePassword {
		return nil, errPasswordChangeRequired()
	}
	if err := checkInput(in.Password, maxPasswordInput, "密码"); err != nil {
		return nil, err
	}
	rebind := p.TOTPEnabled
	if rebind {
		if in.Code == "" {
			return nil, errSecondFactorRequired()
		}
		if err := checkInput(in.Code, maxCodeInput, "动态验证码或恢复码"); err != nil {
			return nil, err
		}
	}
	// 验证器应用里的发行方是团队名称（没设过时是「组件管理平台」），在验证密码之前读：读不出来时什么都还没发生。只影响这一次
	// 新绑定，已经绑定的验证器里显示的不变。
	issuer, err := brand.DisplayName(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	r, err := s.beginReauth(ctx, p, in.Password, in.Code, opTOTPSetup, rebind)
	if err != nil {
		return nil, err
	}
	defer r.close()
	r.leave()
	secretB32 := auth.NewTOTPSecret()
	enc, err := s.Box.EncryptString(secretB32, auth.TOTPSecretPurpose)
	if err != nil {
		return nil, err
	}
	expires := s.Now().Add(TOTPPendingTTL).Unix()
	committed, err := s.txCommitted(ctx, func(tx *sql.Tx) (error, error) {
		if fail, err := s.liveOrRelease(ctx, tx, p, r.tk); fail != nil || err != nil {
			return fail, err
		}
		if rebind {
			if fail, err := s.verifyFactor(ctx, tx, r, in.Code); fail != nil || err != nil {
				return fail, err
			}
		}
		_, err := tx.ExecContext(ctx,
			`UPDATE users SET totp_pending_secret_enc = ?, totp_pending_session_id = ?, totp_pending_expires_at = ?, updated_at = ?
			 WHERE id = ?`, enc, p.SessionID, expires, s.Now().Unix(), p.UserID)
		if err != nil {
			return nil, err
		}
		_, err = s.Throttle.Succeed(ctx, tx, r.tk)
		return nil, err
	})
	r.g.done = committed
	if err != nil {
		return nil, err
	}
	return &TOTPSetup{Secret: secretB32, OTPAuthURI: auth.TOTPURIWithIssuer(secretB32, p.Username, issuer), ExpiresAt: expires}, nil
}

// TOTPEnabled 是确认设置的结果：新发的一套恢复码（只显示这一次），以及换发的会话（HTTP 层换 Cookie、前端换 CSRF 令牌）。
type TOTPEnabled struct {
	Codes   []string
	Session *auth.IssuedSession
	Me      *Me
}

// TOTPEnable 用待确认密钥的动态验证码确认设置：密钥转正、重发 10 个恢复码（旧的作废）、作废本账号的全部会话
// （包括当前这个）并给这个浏览器换发一个新会话（沿用当前会话的绝对过期时间），写审计 auth.totp_enabled。
// 待确认的密钥只在发起它的会话里、生成后 10 分钟内有效；动态验证码错了和重新验证的密码一样计数（输错写
// auth.reauth_failed），到次数就锁。
//
// 错误：403 password_change_required；400 invalid_input；400 totp_not_started（没有待确认的密钥、已过期，
// 或者不是在发起它的会话里）；429 too_many_attempts；400 invalid_totp（计失败）；401 not_authenticated（会话已被吊销）。
func (s *Service) TOTPEnable(ctx context.Context, p *Principal, code string) (*TOTPEnabled, error) {
	if p.MustChangePassword {
		return nil, errPasswordChangeRequired()
	}
	if err := checkInput(code, maxCodeInput, "动态验证码"); err != nil {
		return nil, err
	}
	att := s.reauthAttempt(p, auth.ScopeReauth)
	if err := s.precheck(ctx, att); err != nil {
		return nil, err
	}
	var out *TOTPEnabled
	err := s.txKeep(ctx, func(tx *sql.Tx) (error, error) {
		if err := s.requireLiveSession(ctx, tx, p); err != nil {
			return err, nil
		}
		// 不算哈希，检查、占位、记结果都在这一个事务里。
		tk, blk, err := s.Throttle.Reserve(ctx, tx, att)
		if err != nil {
			return nil, err
		}
		if blk != nil {
			return errTooManyAttempts(blk.RetryAfter), nil
		}
		var pending, current sql.NullString
		var pendingSession, pendingExpires sql.NullInt64
		err = tx.QueryRowContext(ctx,
			`SELECT totp_pending_secret_enc, totp_pending_session_id, totp_pending_expires_at, totp_secret_enc
			   FROM users WHERE id = ?`, p.UserID).Scan(&pending, &pendingSession, &pendingExpires, &current)
		if err != nil {
			return nil, err
		}
		if !pending.Valid || pendingSession.Int64 != p.SessionID || pendingExpires.Int64 <= s.Now().Unix() {
			if err := s.Throttle.Release(ctx, tx, tk); err != nil {
				return nil, err
			}
			// 代号都是 totp_not_started，说明按情况给：没生成过、在别的会话里生成的、过期了。
			switch {
			case !pending.Valid:
				return errTOTPNotStarted(), nil
			case pendingSession.Int64 != p.SessionID:
				return errTOTPPendingElsewhere(), nil
			}
			return errTOTPPendingExpired(), nil
		}
		secretB32, err := s.Box.DecryptString(pending.String, auth.TOTPSecretPurpose)
		if err != nil {
			return nil, err
		}
		step, ok := auth.MatchTOTP(secretB32, code, nil, s.Now())
		if !ok {
			if err := s.reauthFailed(ctx, tx, p, tk, opTOTPEnable, factorTOTP); err != nil {
				return nil, err
			}
			return errInvalidTOTP(), nil
		}
		// 记下这一步：确认用的动态验证码不能紧接着再拿去登录。
		_, err = tx.ExecContext(ctx,
			`UPDATE users SET totp_secret_enc = totp_pending_secret_enc, totp_pending_secret_enc = NULL,
			                  totp_pending_session_id = NULL, totp_pending_expires_at = NULL,
			                  totp_last_step = ?, updated_at = ? WHERE id = ?`, step, s.Now().Unix(), p.UserID)
		if err != nil {
			return nil, err
		}
		if _, err := s.Throttle.Succeed(ctx, tx, tk); err != nil {
			return nil, err
		}
		codes, err := s.issueRecoveryCodes(ctx, tx, p.UserID)
		if err != nil {
			return nil, err
		}
		// 别处的登录不能在没有新第二因素的情况下继续用；当前会话也换一个新令牌（会话从受限升到完整，
		// 事先被偷走的令牌不能跟着升级）。
		sess, err := s.reissueSession(ctx, tx, p)
		if err != nil {
			return nil, err
		}
		if err := s.recordBy(ctx, tx, p, "auth.totp_enabled", "", map[string]bool{"rebind": current.Valid}); err != nil {
			return nil, err
		}
		me, err := s.loadMe(ctx, tx, p.UserID, sess.CSRFToken)
		if err != nil {
			return nil, err
		}
		out = &TOTPEnabled{Codes: codes, Session: sess, Me: me}
		return nil, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// SecondFactorInput 是停用双因素身份认证、重新生成恢复码、身份确认时的重新验证：当前密码 + 动态验证码或恢复码。
type SecondFactorInput struct {
	Password string
	Code     string
}

// withFactor 做一次"密码 + 第二因素"的重新验证，都对了在同一个事务里做 then（它返回的 fail 照样提交）、把密码的名额
// 记成成功。
func (s *Service) withFactor(ctx context.Context, p *Principal, in SecondFactorInput, op string,
	then func(tx *sql.Tx) (fail, err error)) error {
	r, err := s.beginReauth(ctx, p, in.Password, in.Code, op, true)
	if err != nil {
		return err
	}
	defer r.close()
	r.leave()
	committed, err := s.txCommitted(ctx, func(tx *sql.Tx) (error, error) {
		if fail, err := s.liveOrRelease(ctx, tx, p, r.tk); fail != nil || err != nil {
			return fail, err
		}
		if fail, err := s.verifyFactor(ctx, tx, r, in.Code); fail != nil || err != nil {
			return fail, err
		}
		if fail, err := then(tx); fail != nil || err != nil {
			if fail != nil {
				if rerr := s.Throttle.Release(ctx, tx, r.tk); rerr != nil {
					return nil, rerr
				}
			}
			return fail, err
		}
		_, err := s.Throttle.Succeed(ctx, tx, r.tk)
		return nil, err
	})
	r.g.done = committed
	return err
}

// TOTPDisable 停用自己的双因素身份认证。要求完整会话；持有特权节点的账号不能停用。
// 密码或动态验证码错误都计失败（各自的计数，动态验证码也不能借这里暴力试）。同一个事务里吊销自己全部的访问令牌（原因
// totp_disabled）；审计 auth.totp_disabled，吊销了令牌时详情 tokens 是几个。
//
// 错误：403 password_change_required / totp_setup_required；400 invalid_input；
// 400 totp_mandatory；400 totp_not_enabled；400 totp_code_reused；429 too_many_attempts；503 busy；
// 400 invalid_password；400 invalid_totp、invalid_recovery_code；401 not_authenticated。
func (s *Service) TOTPDisable(ctx context.Context, p *Principal, in SecondFactorInput) error {
	if err := p.RequireFullSession(); err != nil {
		return err
	}
	if err := checkSecondFactorInput(in); err != nil {
		return err
	}
	if p.TOTPRequired() {
		return errTOTPMandatory()
	}
	if !p.TOTPEnabled {
		return errTOTPNotEnabled()
	}
	return s.withFactor(ctx, p, in, opTOTPDisable, func(tx *sql.Tx) (error, error) {
		if err := clearTOTP(ctx, tx, p.UserID, s.Now().Unix()); err != nil {
			return nil, err
		}
		// 建令牌要先启用双因素身份认证；停用了令牌还照用，这道门槛就形同虚设（评审 r7 L2）。
		tokens, err := s.revokeTokens(ctx, tx, p, p.UserID, RevokeTOTPDisabled)
		if err != nil {
			return nil, err
		}
		var detail any
		if tokens > 0 {
			detail = map[string]int64{"tokens": tokens}
		}
		return nil, s.recordBy(ctx, tx, p, "auth.totp_disabled", "", detail)
	})
}

// RecoveryCodes 是新发的一套恢复码，只显示这一次。
type RecoveryCodes struct {
	Codes []string `json:"recovery_codes"`
}

// RegenerateRecoveryCodes 作废全部旧恢复码、发一套新的。要求完整会话、已启用双因素身份认证，
// 并重新验证密码和动态验证码（用恢复码验证也可以，反正随后全部换掉）。
//
// 错误：403 password_change_required / totp_setup_required；400 invalid_input；400 totp_not_enabled；
// 400 totp_code_reused；429 too_many_attempts；503 busy；400 invalid_password；400 invalid_totp、invalid_recovery_code；
// 401 not_authenticated。
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, p *Principal, in SecondFactorInput) (*RecoveryCodes, error) {
	if err := p.RequireFullSession(); err != nil {
		return nil, err
	}
	if err := checkSecondFactorInput(in); err != nil {
		return nil, err
	}
	if !p.TOTPEnabled {
		return nil, errTOTPNotEnabled()
	}
	var codes []string
	err := s.withFactor(ctx, p, in, opRecoveryCodes, func(tx *sql.Tx) (error, error) {
		var err error
		if codes, err = s.issueRecoveryCodes(ctx, tx, p.UserID); err != nil {
			return nil, err
		}
		return nil, s.recordBy(ctx, tx, p, "auth.recovery_codes_regenerated", "", nil)
	})
	if err != nil {
		return nil, err
	}
	return &RecoveryCodes{Codes: codes}, nil
}

func checkSecondFactorInput(in SecondFactorInput) error {
	if err := checkInput(in.Password, maxPasswordInput, "密码"); err != nil {
		return err
	}
	return checkInput(in.Code, maxCodeInput, "动态验证码或恢复码")
}

// StepUpResult 是身份确认的结果：换发的会话（HTTP 层换 Cookie，前端换 CSRF 令牌），以及它在什么时候之前（Unix 秒）
// 可以做高危操作。PreviousSessionID 是被换掉的会话（HTTP 层把按会话的写请求限速接到新会话上）。
type StepUpResult struct {
	ReauthUntil       int64
	Session           *auth.IssuedSession
	PreviousSessionID int64
}

// StepUp 是身份确认：这个会话的主人再输一次密码和动态验证码（或恢复码），成功时在同一个事务里给这个浏览器换发会话
// （新令牌、新 CSRF 令牌，旧令牌当场作废；沿用原来的创建时间和绝对过期时间），确认的时间只记在新会话上，之后
// reauthUntil 之前（确认后 StepUpTTL，且不晚于会话的绝对过期时间）这个会话可以做高危操作（见 requireStepUp）。
// 确认之前被复制走的令牌因此不能跟着获得确认。别的会话、改密码和设置双因素身份认证换发的新会话、新登录的会话都要
// 另外确认；别的会话、账号的写请求预算不受影响。在这个会话里开始、还没确认的身份验证器设置跟着换到新会话上。
// 失败计入重新验证的计数（密码、第二因素各自的，与改密码等共用：分开计数等于给每个入口各送一份猜测次数），
// 输错写 auth.reauth_failed；成功写 auth.reauth。
//
// 没启用双因素身份认证的账号用不着它：高危操作都要特权节点，持有它们的账号必须启用双因素身份认证（没启用的是
// 受限会话，什么管理操作都做不了），所以这里只回答 400 totp_not_enabled，不接受只有密码的确认。
//
// 错误：403 password_change_required / totp_setup_required；400 invalid_input；400 totp_not_enabled；
// 400 second_factor_required；400 totp_code_reused；429 too_many_attempts；503 busy；400 invalid_password；
// 400 invalid_totp、invalid_recovery_code；401 not_authenticated。
func (s *Service) StepUp(ctx context.Context, p *Principal, in SecondFactorInput) (*StepUpResult, error) {
	if err := p.RequireFullSession(); err != nil {
		return nil, err
	}
	if err := checkInput(in.Password, maxPasswordInput, "密码"); err != nil {
		return nil, err
	}
	if !p.TOTPEnabled {
		return nil, errTOTPNotEnabled()
	}
	if in.Code == "" {
		return nil, errSecondFactorRequired()
	}
	if err := checkInput(in.Code, maxCodeInput, "动态验证码或恢复码"); err != nil {
		return nil, err
	}
	var res *StepUpResult
	err := s.withFactor(ctx, p, in, opStepUp, func(tx *sql.Tx) (error, error) {
		at := s.Now().Unix()
		sess, err := s.Sessions.Rotate(ctx, tx, p.SessionID, p.UserID, at, p.Client.IP, p.Client.UserAgent)
		if err != nil {
			return nil, err
		}
		if sess == nil {
			return errSessionExpired(), nil
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE users SET totp_pending_session_id = ? WHERE id = ? AND totp_pending_session_id = ?`,
			sess.ID, p.UserID, p.SessionID); err != nil {
			return nil, err
		}
		if err := s.recordBy(ctx, tx, p, "auth.reauth", "", nil); err != nil {
			return nil, err
		}
		res = &StepUpResult{ReauthUntil: s.reauthUntil(at, sess.ExpiresAt), Session: sess, PreviousSessionID: p.SessionID}
		return nil, nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// reauthUntil 是在 at（Unix 秒）确认过身份的会话可以做高危操作到什么时候（不含）：确认之后 StepUpTTL，且不晚于会话的
// 绝对过期时间 expiresAt（0 = 不知道，不看它）。
func (s *Service) reauthUntil(at, expiresAt int64) int64 {
	until := at + int64(s.stepUpTTL()/time.Second)
	if expiresAt > 0 && expiresAt < until {
		return expiresAt
	}
	return until
}

// stepUpPending 是请求开始时的预检：还要不要身份确认（新建账号、重置密码据此先试走一遍，免得白算临时密码的哈希）。凭访问
// 令牌来的直接 403 token_not_allowed，和 requireStepUp 同一个口径；会话的按请求开始时读到的确认时间判断（事务里还会按库里的
// 再判断一次）。
func (s *Service) stepUpPending(p *Principal) (bool, error) {
	if p.TokenID != 0 {
		return false, ErrTokenNotAllowed()
	}
	return !s.stepUpFresh(p.ReauthAt, p.SessionExpiresAt), nil
}

// stepUpFresh 判断会话在 at（Unix 秒，0 = 没确认过）确认过身份，到现在还在有效期内（见 reauthUntil）。
func (s *Service) stepUpFresh(at, expiresAt int64) bool {
	now := s.Now().Unix()
	return at > 0 && at <= now && now < s.reauthUntil(at, expiresAt)
}

// requireStepUp 要求发起请求的会话最近确认过身份（StepUp），按库里现在的值判断：会话已经没了、过期了（绝对过期或空闲
// 过期）时 401 not_authenticated，没确认过或已过了有效期时 403 reauth_required。
// 高危操作在自己的事务里调用：新建带权限的账号、改账号的角色、单独写法、授权组件、绑定的成员、启用状态，
// 改角色的权限或删掉有人持有的角色，重置别人的密码或双因素身份认证，让别人在所有地方退出登录，解除别人的登录锁定；
// 不在本包的（网易账号的凭据、通知渠道）由 HTTP 层通过 RequireStepUp 调用。
func (s *Service) requireStepUp(ctx context.Context, q db.Querier, p *Principal) error {
	if p.TokenID != 0 {
		// 访问令牌永远过不了身份确认：明确回 403 token_not_allowed，不靠"找不到会话回 401"碰巧挡住（前端、命令行收到 401
		// 会当成登录过期）。
		return ErrTokenNotAllowed()
	}
	sess, err := s.Sessions.Get(ctx, q, p.SessionID)
	if err != nil {
		return err
	}
	if sess == nil || sess.UserID != p.UserID {
		return errSessionExpired()
	}
	if !s.stepUpFresh(sess.ReauthAt, sess.ExpiresAt) {
		return errStepUpRequired()
	}
	return nil
}

// RequireStepUp 要求 p 的会话最近完成过身份确认，判断方式和本包的高危操作完全一样（见 requireStepUp）：没有时
// 403 reauth_required，会话已经没了或过期了 401 not_authenticated，凭访问令牌来的 403 token_not_allowed。只读。给不在本包里的高危操作用（替换、清除网易
// 账号的凭据，新建、删除通知渠道、改它的接收地址和签名密钥等）：HTTP 层在第一次访问外部服务、任何写入之前调用，
// 被要求确认时什么都还没发生，前端确认之后把原请求原样重发是安全的。
func (s *Service) RequireStepUp(ctx context.Context, p *Principal) error {
	if p == nil {
		return errNotAuthenticated()
	}
	return s.requireStepUp(ctx, s.DB, p)
}

// SessionView 是"我的登录"里的一行。
type SessionView struct {
	ID         int64  `json:"id"`
	CreatedAt  int64  `json:"created_at"`
	LastSeenAt int64  `json:"last_seen_at"`
	ExpiresAt  int64  `json:"expires_at"` // 什么时候失效（空闲超时和最长有效期里先到的那个）
	IP         string `json:"ip"`
	UserAgent  string `json:"user_agent"`
	Current    bool   `json:"current"` // 是不是发起这次请求的会话
}

// ListSessions 列出自己还有效的会话，最近活动的在前（已经过期、还没清理的不列）。要求完整会话。
func (s *Service) ListSessions(ctx context.Context, p *Principal) ([]SessionView, error) {
	if err := sessionOnly(p); err != nil {
		return nil, err
	}
	list, err := s.Sessions.List(ctx, s.DB, p.UserID)
	if err != nil {
		return nil, err
	}
	out := make([]SessionView, 0, len(list))
	for _, sess := range list {
		out = append(out, SessionView{
			ID: sess.ID, CreatedAt: sess.CreatedAt, LastSeenAt: sess.LastSeenAt, ExpiresAt: s.Sessions.EffectiveExpiry(sess),
			IP: sess.IP, UserAgent: sess.UserAgent, Current: sess.ID == p.SessionID,
		})
	}
	return out, nil
}

// RevokeOtherSessions 退出自己在其他地方的登录，保留当前会话。要求完整会话。访问令牌不动（这是日常操作；管理员的强制退出才
// 连令牌一起，见 RevokeUserSessions）。
// 真的退掉了会话才写审计 auth.sessions_revoked（详情是退掉了几个）；没有别的会话时什么都不变，也不写。
func (s *Service) RevokeOtherSessions(ctx context.Context, p *Principal) error {
	// 令牌身份没有"当前会话"（SessionID 为 0）：放过去就成了退出全部会话。
	if err := sessionOnly(p); err != nil {
		return err
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		n, err := s.Sessions.RevokeAllExcept(ctx, tx, p.UserID, p.SessionID)
		if err != nil || n == 0 {
			return err
		}
		return s.recordBy(ctx, tx, p, "auth.sessions_revoked", "", map[string]int64{"count": n})
	})
}

// RevokeSession 退出自己的某一个会话（也可以是当前这个）。不是自己的会话一律 404「会话不存在」，
// 不透露它是否存在。要求完整会话。审计 auth.session_revoked，对象是会话 id。
func (s *Service) RevokeSession(ctx context.Context, p *Principal, sessionID int64) error {
	if err := sessionOnly(p); err != nil {
		return err
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		mine, err := exists(ctx, tx, `SELECT 1 FROM sessions WHERE id = ? AND user_id = ?`, sessionID, p.UserID)
		if err != nil {
			return err
		}
		if !mine {
			return apperr.NotFound("会话")
		}
		if err := s.Sessions.Revoke(ctx, tx, sessionID); err != nil {
			return err
		}
		return s.recordBy(ctx, tx, p, "auth.session_revoked", strconv.FormatInt(sessionID, 10), nil)
	})
}

// Logout 结束当前会话。受限会话也能用。审计 auth.logout。HTTP 层随后清掉 Cookie。
func (s *Service) Logout(ctx context.Context, p *Principal) error {
	if p.TokenID != 0 {
		return ErrTokenNotAllowed()
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		if err := s.Sessions.Revoke(ctx, tx, p.SessionID); err != nil {
			return err
		}
		return s.recordBy(ctx, tx, p, "auth.logout", "", nil)
	})
}
