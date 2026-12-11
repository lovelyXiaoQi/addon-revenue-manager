package iam

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"unicode"

	"arris/internal/audit"
	"arris/internal/auth"
	"arris/internal/db"
)

// LoginInput 是一次登录。
type LoginInput struct {
	Username string
	Password string
	// Code 是动态验证码或恢复码；账号没启用双因素身份认证时忽略。空串表示没填：
	// 启用了的账号会收到 401 totp_required，前端再带着动态验证码重发一次。
	Code string
	// DeviceTokens 是浏览器带来的"已识别设备"标记（HTTP 层从 Cookie 里拆出来，见 auth.ParseDeviceTokens）。
	// 其中有对这个账号有效的，这次登录就不受"按用户名锁定"和"按来访地址封禁"的影响，只按那个标记自己的失败次数限制。
	DeviceTokens []string
	Client       Client
}

// LoginResult 是登录成功（或改密码、设置双因素身份认证后重新发会话）的结果。
// Session.Token 只出现这一次，HTTP 层把它写进 Cookie（有效期到 Session.ExpiresAt），响应体返回 Me。
type LoginResult struct {
	Session *auth.IssuedSession
	Me      *Me
	// DeviceTokens 不为 nil 时，HTTP 层把它写回"已识别设备"的 Cookie（登录成功时总有：这个账号的标记在最前）。
	DeviceTokens []string
}

// accountGate 是一个账号在 HashGate 里的键：登录、身份确认和改密码等重新验证、算新密码的哈希都用它，
// 同一个账号不管从哪个入口，同时在算的最多 auth.MaxHashesPerAccount 个。
// 用户名不存在时用用户名键（摘要），两种情况走同样的路，耗时上分不出来。
func accountGate(userID int64) string { return "id:" + strconv.FormatInt(userID, 10) }

// Login 校验用户名、密码和（启用了双因素身份认证时的）动态验证码，成功则新建会话，并记住这个浏览器（已识别设备）。
//
// 防爆破：
//   - 失败的限次（auth.Throttle）：先只读地看一眼，被拒的直接 429；没被拒的在写事务里检查并占下名额，进行中的也算，
//     所以一批并发请求里能走到算哈希那一步的不会比限次多。
//   - 成功的限速、"密码对了、没带动态验证码"的上限按账号，在密码证明之后、发会话的同一个事务里按完成时刻裁决：
//     成功的限速满了时回答 429，不用掉动态验证码的时间步或恢复码，也不发会话，这一次计进"等动态验证码"的上限
//     （它也算了一次哈希），那个上限也满了就按失败计；没证明凭据的请求看不出账号存不存在。
//     带着这个账号的已识别设备标记的登录在算哈希之前就看成功的限速（标记绑定账号，拿着它的人本来就知道账号存在）。
//   - 429 的等待时间取重试时还要过的全部计数里最长的（auth.Throttle.NextBlock）。
//   - 同一个账号（不存在的用户名按用户名键）同时在算的哈希最多 auth.MaxHashesPerAccount 个，多出来的直接 503 busy；
//     被限次拒绝的请求不占这个位置，门外的人撞到被锁之后就占不住账号主人的位置。
//   - 陌生设备、已识别设备各排各的队，排满了 503 busy（不计失败）。
//   - 占下的名额在任何退出路径上（请求取消、panic、事务回滚）都会收掉，不白占失败的名额。
//
// 错误：
//   - 400 invalid_input：用户名、密码为空或太长，动态验证码太长
//   - 429 too_many_attempts：被限次拒绝，包括成功的登录太频繁（*RetryError，带着还要等多久）
//   - 503 busy：服务器正忙，没有校验（*RetryError）
//   - 401 invalid_credentials：用户名不存在、账号停用或密码错误（三者对外完全相同，都计一次失败）
//   - 401 totp_required：密码对了、账号启用了双因素身份认证但没给动态验证码（不计失败、不发会话；按账号另有上限，
//     超了按失败计、回答 429）
//   - 401 invalid_totp：动态验证码不对；401 invalid_recovery_code：恢复码不对或用过了（都计一次失败）
//   - 400 totp_code_reused：密码对了，动态验证码正是最后一次被接受的那一组（不接受、不计失败，同 totp_required
//     一样占"等动态验证码"的上限，超了按失败计、回答 429）
func (s *Service) Login(ctx context.Context, in LoginInput) (*LoginResult, error) {
	if err := checkInput(in.Username, maxUsernameInput, "用户名"); err != nil {
		return nil, err
	}
	if err := checkInput(in.Password, maxPasswordInput, "密码"); err != nil {
		return nil, err
	}
	if runeLen(in.Code) > maxCodeInput {
		return nil, invalidInput("动态验证码或恢复码不能超过 32 个字符")
	}
	username := strings.TrimSpace(in.Username)
	ip := in.Client.IP
	key := s.userKey(username)

	u, err := loadUserByName(ctx, s.DB, username)
	if err != nil {
		return nil, err
	}
	// 用户名不存在时也照样查一遍标记（账号 id 0 没有人用），耗时上分不出来。
	var uid int64
	if u != nil {
		uid = u.ID
	}
	device, err := s.Devices.Match(ctx, s.DB, uid, in.DeviceTokens)
	if err != nil {
		return nil, err
	}
	att := auth.Attempt{Scope: auth.ScopeLogin, UserKey: key, IP: ip}
	gateKey := "key:" + key
	if u != nil {
		att.UserID = &u.ID
		gateKey = accountGate(u.ID)
	}
	if device != nil {
		att.Scope, att.Device = auth.ScopeDevice, device.Hash
	}
	if err := s.precheck(ctx, att); err != nil {
		return nil, err
	}
	leave, ok := s.HashGate.Enter(gateKey)
	if !ok {
		return nil, errBusy()
	}
	defer leave()
	tk, err := s.reserveIn(ctx, att)
	if err != nil {
		return nil, err
	}
	g := s.guard(ctx, tk)
	defer g.release()

	// 校验密码（慢）在事务外做。用户名不存在时也做一次同样成本的校验，
	// 让"用户名不存在"和"密码错误"在耗时上分不出来。陌生设备、已识别设备各排各的队（都有上限）。
	passwordOK := false
	switch {
	case u == nil:
		err = s.Passwords.TryVerifyDummy(ctx, in.Password)
	case device == nil:
		passwordOK, err = s.Passwords.TryVerify(ctx, u.PasswordHash, in.Password)
	default:
		passwordOK, err = s.Passwords.TryVerifyKnown(ctx, u.PasswordHash, in.Password)
	}
	if err != nil {
		// 没校验成（太忙、请求被取消）：名额由 g 撤销，这次不计数。
		if errors.Is(err, auth.ErrBusy) {
			return nil, errBusy()
		}
		return nil, err
	}

	// 旧参数生成的哈希顺手按当前参数重算。哈希同样不能放进事务，只好先算好；
	// 只有参数变过之后的第一次登录才会走到这里。
	var rehash string
	if passwordOK && u.IsActive && s.Passwords.NeedsRehash(u.PasswordHash) {
		if rehash, err = s.Passwords.Hash(ctx, in.Password); err != nil {
			if errors.Is(err, auth.ErrBusy) {
				return nil, errBusy()
			}
			return nil, err
		}
	}
	leave() // 哈希算完了：事务里不占这个账号的位置

	var result *LoginResult
	committed, err := s.txCommitted(ctx, func(tx *sql.Tx) (error, error) {
		var cur *userRow
		valid := passwordOK
		if valid {
			if cur, err = loadUser(ctx, tx, u.ID); err != nil {
				return nil, err
			}
			// 校验之后账号被停用、或者密码刚被改掉（改密码会让全部会话失效，旧密码不能在那之后再换来新会话）。
			valid = cur != nil && cur.IsActive && cur.PasswordHash == u.PasswordHash
		}
		if !valid {
			if err := s.loginFailed(ctx, tx, tk, u, ip, nil); err != nil {
				return nil, err
			}
			return errInvalidCredentials(), nil
		}

		// 密码已经证明：成功的登录按现在的时刻数，到了限速就不发会话、不碰动态验证码。这一次照样算了哈希，
		// 计进"等动态验证码"那一路的上限（那一路也满了就按失败计），不能不占任何预算。
		if b, err := s.Throttle.CheckSuccess(ctx, tx, tk.Attempt); err != nil {
			return nil, err
		} else if b != nil {
			next, err := s.Throttle.NextBlock(ctx, tx, tk.Attempt, auth.LimitUserRate)
			if err != nil {
				return nil, err
			}
			return s.awaitOrFail(ctx, tx, tk, u, ip, "too_frequent", errBlocked(cmpBlock(next, b)), auth.LimitUserRate)
		}

		secondFactor := ""
		if cur.totpEnabled() {
			if in.Code == "" {
				// 密码是对的，只是还要动态验证码：不计失败，也不发会话。
				return s.awaitOrFail(ctx, tx, tk, u, ip, "code_missing", errTOTPCodeNeeded())
			}
			if secondFactor, err = s.checkSecondFactor(ctx, tx, cur.ID, in.Code); err != nil {
				return nil, err
			}
			if secondFactor == factorReused {
				// 密码是对的，动态验证码是刚用过的那一组：不接受、不算输错，同没带动态验证码一样占上限。
				return s.awaitOrFail(ctx, tx, tk, u, ip, "code_reused", errTOTPCodeReused())
			}
			if secondFactor == "" {
				kind := secondFactorKind(in.Code)
				if err := s.loginFailed(ctx, tx, tk, u, ip, map[string]string{"reason": kind}); err != nil {
					return nil, err
				}
				if kind == factorRecovery {
					return errLoginInvalidRecovery(), nil
				}
				return errLoginInvalidTOTP(), nil
			}
		}

		if rehash != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, rehash, cur.ID); err != nil {
				return nil, err
			}
		}
		reached, err := s.Throttle.Succeed(ctx, tx, tk)
		if err != nil {
			return nil, err
		}
		if err := s.recordLocks(ctx, tx, tk.Attempt, reached, cur, ip, nil); err != nil {
			return nil, err
		}
		sess, err := s.Sessions.Create(ctx, tx, cur.ID, ip, in.Client.UserAgent)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET last_login_at = ?, last_login_ip = ? WHERE id = ?`,
			s.Now().Unix(), ip, cur.ID); err != nil {
			return nil, err
		}
		tokens, err := s.Devices.Remember(ctx, tx, cur.ID, device, in.DeviceTokens, ip, in.Client.UserAgent)
		if err != nil {
			return nil, err
		}
		var detail fields
		if secondFactor != "" {
			detail.add("second_factor", secondFactor)
		}
		if device != nil {
			detail.add("device", "recognized")
		}
		uid := cur.ID
		if err := s.record(ctx, tx, audit.Entry{
			UserID: &uid, Username: cur.Username, Action: "auth.login", Detail: detailOrNil(detail), IP: ip,
		}); err != nil {
			return nil, err
		}
		me, err := s.loadMe(ctx, tx, cur.ID, sess.CSRFToken)
		if err != nil {
			return nil, err
		}
		result = &LoginResult{Session: sess, Me: me, DeviceTokens: tokens}
		return nil, nil
	})
	g.done = committed
	if err != nil {
		return nil, err
	}
	return result, nil
}

// precheck 只读地看一眼限次：被拒时返回 429 too_many_attempts（*RetryError），几种都满时取要等最久的那个。
// 被拒的请求不去抢写锁，也不占 HashGate。
func (s *Service) precheck(ctx context.Context, atts ...auth.Attempt) error {
	var worst *auth.Block
	for _, att := range atts {
		b, err := s.Throttle.Check(ctx, s.DB, att)
		if err != nil {
			return err
		}
		worst = longer(worst, b)
	}
	if worst != nil {
		return errBlocked(worst)
	}
	return nil
}

// reserveIn 在写事务里检查限次并占一个名额；被拒时返回 429 too_many_attempts（*RetryError）。
func (s *Service) reserveIn(ctx context.Context, att auth.Attempt) (*auth.Ticket, error) {
	var tk *auth.Ticket
	var blk *auth.Block
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		tk, blk, err = s.Throttle.Reserve(ctx, tx, att)
		return err
	})
	if err != nil {
		return nil, err
	}
	if blk != nil {
		return nil, errBlocked(blk)
	}
	return tk, nil
}

// loginFailed 记一次失败的登录：名额记成失败，写 auth.login_failed 审计；这一次让某种计数刚好满了时，
// 再写一行"开始锁定"的审计（每次锁定只写一次；被拒的尝试不记，免得没登录的人借它灌数据）。
//
// 审计的写法：操作人留空（user_id、username 都是 NULL）——登录失败时还没有人登录，试的人不一定是账号本人，记成
// "本人的操作"会误导（按操作人筛的时候尤其如此）；来访地址在 ip。被试的账号是操作对象（target）：对上了账号的记
// 账号的写法，并在详情里带上它的 user_id（界面据此说"这个账号存在"、链到它）。没对上任何账号的不记输入的原文
// （可能是误填进用户名框的密码），只记认不出原文的摘要（unknownUserTag）：同一个输入每次一样，看得出被试了很多次。
// 升级前记下的登录失败审计里的原文，由 0002 迁移抹掉。
func (s *Service) loginFailed(ctx context.Context, tx *sql.Tx, tk *auth.Ticket, u *userRow, ip string,
	detail map[string]string) error {
	reached, err := s.Throttle.Fail(ctx, tx, tk)
	if err != nil {
		return err
	}
	e := audit.Entry{Action: "auth.login_failed", IP: ip}
	if u != nil {
		e.Target = u.Username
		withID := map[string]string{"user_id": strconv.FormatInt(u.ID, 10)}
		for k, v := range detail {
			withID[k] = v
		}
		detail = withID
	} else {
		e.Target = unknownUserTag(tk.Attempt.UserKey)
	}
	if detail != nil {
		e.Detail = detail
	}
	if err := s.record(ctx, tx, e); err != nil {
		return err
	}
	return s.recordLocks(ctx, tx, tk.Attempt, reached, u, ip, nil)
}

// awaitOrFail 结算一次证明了密码、但没登录成的尝试（没带动态验证码、带的是刚用过的那一组、成功的登录太频繁）：
// 这一步每次都要算一次哈希，所以计进按账号的"等动态验证码"上限（auth.MaxAwaitingPerUser），返回 then；上限满了
// 这一次按失败计（auth.login_failed 的详情 reason），回答 429，等待时间取重试时还要过的全部计数里最长的
// （blockedBy 是这一次之前就拦住它的那一种）。
func (s *Service) awaitOrFail(ctx context.Context, tx *sql.Tx, tk *auth.Ticket, u *userRow, ip, reason string, then error,
	blockedBy ...string) (fail, err error) {
	b, err := s.Throttle.CheckAwaiting(ctx, tx, tk.Attempt)
	if err != nil {
		return nil, err
	}
	if b == nil {
		if err := s.Throttle.Await(ctx, tx, tk); err != nil {
			return nil, err
		}
		return then, nil
	}
	if err := s.loginFailed(ctx, tx, tk, u, ip, map[string]string{"reason": reason}); err != nil {
		return nil, err
	}
	next, err := s.Throttle.NextBlock(ctx, tx, tk.Attempt, append(blockedBy, auth.LimitAwaiting)...)
	if err != nil {
		return nil, err
	}
	return errBlocked(cmpBlock(next, b)), nil
}

// cmpBlock 返回 b；b 为 nil 时返回 fallback。
func cmpBlock(b, fallback *auth.Block) *auth.Block {
	if b == nil {
		return fallback
	}
	return b
}

// recordLocks 给刚开始的锁定写审计：auth.user_locked（陌生设备登录这个账号被锁）、auth.ip_blocked（来访地址被封）、
// auth.device_locked（某个已识别设备的标记被锁）、auth.reauth_locked（这个账号的重新验证密码输错太多被锁）、
// auth.factor_locked（这个账号重新验证时动态验证码或恢复码输错太多被锁）、auth.user_throttled（这个账号成功的登录
// 太频繁，暂停登录）。
// 不存在的用户名被锁不记（只是噪音）。详情里的 until 是这一种限制锁到什么时候（Unix 秒，各算各的）。
// p 不为 nil 时记为它的操作。
func (s *Service) recordLocks(ctx context.Context, tx *sql.Tx, att auth.Attempt, reached []string, u *userRow, ip string,
	p *Principal) error {
	for _, limit := range reached {
		b, err := s.Throttle.BlockFor(ctx, tx, att, limit)
		if err != nil {
			return err
		}
		until := s.Now().Unix()
		if b != nil {
			until = s.Now().Add(b.RetryAfter).Unix()
		}
		e := audit.Entry{IP: ip, Detail: map[string]int64{"until": until}}
		if p != nil {
			uid := p.UserID
			e.UserID, e.Username = &uid, p.Username
		}
		if limit == auth.LimitIP {
			e.Action, e.Target = "auth.ip_blocked", auth.CountingIP(att.IP)
		} else {
			action := map[string]string{
				auth.LimitUser:     "auth.user_locked",
				auth.LimitDevice:   "auth.device_locked",
				auth.LimitReauth:   "auth.reauth_locked",
				auth.LimitFactor:   "auth.factor_locked",
				auth.LimitUserRate: "auth.user_throttled",
			}[limit]
			if u == nil || action == "" {
				continue
			}
			e.Action, e.Target = action, u.Username
		}
		if err := s.record(ctx, tx, e); err != nil {
			return err
		}
	}
	return nil
}

// 第二因素的种类，写进审计详情。
const (
	factorTOTP     = "totp"
	factorRecovery = "recovery"
	// factorReused 不是验证通过：提交的是这个账号最后一次被接受的那一组动态验证码（auth.TOTPReused）。
	// 不接受（防重放），也不算输错。
	factorReused = "reused"
)

// secondFactorKind 按输入的样子判断它想当验证码还是恢复码：去掉空白后正好 6 位数字的是验证码，其余当恢复码。
func secondFactorKind(code string) string {
	digits := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, code)
	if len(digits) == 6 && strings.Trim(digits, "0123456789") == "" {
		return factorTOTP
	}
	return factorRecovery
}

// checkSecondFactor 先按 TOTP 校验（通过则记下时间步，同一个验证码不能再用），
// 再按恢复码校验（通过则用掉这一个）。返回 "totp"、"recovery"；正是最后一次被接受的那一组动态验证码时返回
// factorReused；都不对时返回空串。
// 必须在事务里调用：记时间步、用掉恢复码要和随后的操作一起提交。
func (s *Service) checkSecondFactor(ctx context.Context, tx *sql.Tx, userID int64, code string) (string, error) {
	var enc sql.NullString
	var last sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT totp_secret_enc, totp_last_step FROM users WHERE id = ?`, userID).Scan(&enc, &last)
	if err != nil {
		return "", err
	}
	if !enc.Valid {
		return "", nil
	}
	secretB32, err := s.Box.DecryptString(enc.String, auth.TOTPSecretPurpose)
	if err != nil {
		return "", err
	}
	if step, ok := auth.MatchTOTP(secretB32, code, ptrInt(last), s.Now()); ok {
		// 条件更新：同一个时间步只能被接受一次。
		res, err := tx.ExecContext(ctx,
			`UPDATE users SET totp_last_step = ? WHERE id = ? AND (totp_last_step IS NULL OR totp_last_step < ?)`,
			step, userID, step)
		if err != nil {
			return "", err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return "", err
		}
		return factorTOTP, nil
	}
	if auth.TOTPReused(secretB32, code, ptrInt(last), s.Now()) {
		return factorReused, nil
	}
	digest, ok := auth.RecoveryDigest(s.Box, code)
	if !ok {
		return "", nil
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE user_recovery_codes SET used_at = ?
		  WHERE id = (SELECT id FROM user_recovery_codes
		               WHERE user_id = ? AND code_hash = ? AND used_at IS NULL LIMIT 1)`,
		s.Now().Unix(), userID, digest)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return "", err
	}
	return factorRecovery, nil
}

// issueRecoveryCodes 换发一整套恢复码（旧的全部作废），返回明文；库里只存带密钥的摘要。
func (s *Service) issueRecoveryCodes(ctx context.Context, tx *sql.Tx, userID int64) ([]string, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM user_recovery_codes WHERE user_id = ?`, userID); err != nil {
		return nil, err
	}
	codes := auth.NewRecoveryCodes()
	for _, c := range codes {
		digest, _ := auth.RecoveryDigest(s.Box, c)
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO user_recovery_codes (user_id, code_hash) VALUES (?, ?)`, userID, digest); err != nil {
			return nil, err
		}
	}
	return codes, nil
}

// detailOrNil：没有内容的详情存 NULL（audit 包对空的 fields 会存成 {}，这里提前换成 nil）。
func detailOrNil(f fields) any {
	if len(f) == 0 {
		return nil
	}
	return f
}
