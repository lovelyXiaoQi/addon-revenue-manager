package accounts

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"arris/internal/bjtime"
	"arris/internal/netease"
)

// callOpts 说明一次调网易是谁发起的、在做什么。
type callOpts struct {
	what      string // 在做什么，写进事件说明，如"拉取流水"
	source    bool   // 调度器（flow.Source）和保活发起的：账号停用时不调网易
	automatic bool   // 系统自己发起的：已经知道失效的会话不再拿去试，直接看能不能自动重新登录
	// accountCheck：账号级的检查（Check、KeepAlive）。只有它们在"未登录"以外的失败时把账号标成 error、
	// 记 last_error；拉取（flow.Source）的失败多半只关乎一件作品，不记到账号上（见包说明）。
	accountCheck bool
	keepAlive    bool    // 保活检查：网络、网易返回错误时发 EventKeepAliveFailed
	nickname     *string // 调用成功后要写进库的昵称（由 fn 填写）；nil 或空串不改
	identity     *string // 调用成功后要记下的网易身份（由 fn 填写）；只在还没记过时写
	payType      *string // 调用成功后要写进库的结算类型（users/me 的 pay_type，由 fn 填写）；nil 或空串不改
}

// call 在账号的锁里用它保存的会话调一次网易（fn），并照看登录状态：
//
//   - 成功：状态回到 ok，更新 last_ok_at，清掉 last_error；
//   - 网易说未登录：标记 expired；存了密码、又不在重新登录的冷却期内，就自动重新登录一次，成功后用新会话重试 fn；
//   - 其他失败：账号级检查（accountCheck）记下 last_error 和时间、状态标 error（已经是 expired 的保持 expired）；
//     拉取不动账号的状态和 last_error，只把错误返回。
//
// outcome 是网易这边的结果：nil、包着 flow.ErrAccountUnavailable 的 *unavailableError，或 *neteaseError。
// err 是本地的问题（账号不存在、数据库出错、ctx 取消），调用方应原样返回。
// fn 可能被调用两次（重新登录后重试），所以只能是读操作。事件在放开账号的锁之后才交给 OnEvent。
func (m *Manager) call(ctx context.Context, id int64, o callOpts, fn func(*netease.Session) error) (outcome, err error) {
	st, tok, row, err := m.begin(ctx, id)
	if err != nil {
		return nil, err
	}
	var events []Event
	defer func() {
		st.unlock(tok)
		m.emit(events)
	}()
	return m.callLocked(ctx, st, row, o, fn, &events)
}

func (m *Manager) callLocked(ctx context.Context, st *accountState, row *accountRow, o callOpts,
	fn func(*netease.Session) error, events *[]Event) (outcome, err error) {
	if o.source && !row.isActive {
		return errUnavailable("网易账号已停用"), nil
	}
	if o.source && !o.accountCheck && row.identityBlocked {
		// 发现过另一个网易身份：取数一律拒绝，直到检查（或登录、导入 Cookie）用记下的身份核对成功。
		return errIdentityBlocked(), nil
	}
	if !row.cookiesEnc.Valid && !row.passwordEnc.Valid {
		return errUnavailable("网易账号未登录"), nil
	}
	var sess *netease.Session
	if row.cookiesEnc.Valid {
		s, derr := m.openSession(row.cookiesEnc.String)
		if derr != nil {
			msg := "保存的网易会话无法解密"
			if err := m.markError(context.WithoutCancel(ctx), row.id, msg, codeUnavailable); err != nil {
				return nil, err
			}
			return errUnavailable(msg), nil
		}
		sess = s
	}
	// 系统自己发起的调用不再拿已知失效的会话去试：网易只会再说一次未登录，白白多一个请求。
	if sess != nil && !(o.automatic && row.state == StateExpired) {
		callErr, err := m.attempt(ctx, st, row.id, sess, fn)
		if err != nil {
			return nil, err
		}
		if !errors.Is(callErr, netease.ErrNotLoggedIn) {
			return m.settle(ctx, row, o, callErr, events)
		}
		if row.state != StateExpired {
			*events = append(*events, m.event(EventSessionExpired, row, "网易登录已失效（"+o.what+"时发现）"))
		}
	}
	return m.recoverSession(ctx, st, row, o, sess, fn, events)
}

// attempt 限速后用 sess 调一次 fn；会话变了（网易轮换了 Cookie）就加密回存，不论这次调用成败。
// callErr 是网易的结果；err 是等待被取消、回存失败这类本地问题。
func (m *Manager) attempt(ctx context.Context, st *accountState, id int64, sess *netease.Session,
	fn func(*netease.Session) error) (callErr, err error) {
	if err := m.throttle(ctx, st); err != nil {
		return nil, err
	}
	// 兜底：调网易、解析回复时 panic 了（见 internal/guard），按网易出错处理（拉取记成这一件失败并退避，账号级检查
	// 记到账号上），不让整个服务退出。会话这时说不准改到了哪一步，不回存。账号的锁在 call 的 defer 里照常放开。
	if !m.guards.Run(m.Log, "调用网易", func() { callErr = fn(sess) }) {
		return errProgram, nil
	}
	if sess.Changed() {
		if err := m.saveSession(context.WithoutCancel(ctx), id, sess); err != nil {
			return nil, err
		}
	}
	return callErr, nil
}

// settle 记下一次不是"未登录"的调用结果。
func (m *Manager) settle(ctx context.Context, row *accountRow, o callOpts, callErr error, events *[]Event) (outcome, err error) {
	wctx := context.WithoutCancel(ctx)
	if callErr == nil {
		return nil, m.markOK(wctx, row.id, o.nickname, o.identity, o.payType)
	}
	if ctx.Err() != nil {
		// 是调用方取消或超时了，不是网易出错，不记到账号上。
		return nil, ctx.Err()
	}
	if !o.accountCheck {
		// 拉取时的失败（网易对这件作品返回错误、格式不对、一次超时）由调度器记在这件作品自己的拉取状态上并退避；
		// 记到账号上会让定时任务（只拉 ok 的账号）停下整个账号的拉取。
		return errNetease(callErr), nil
	}
	msg := callErr.Error()
	code := errCode(callErr) // 网易身份对不上这类认得出的原因；别的是网易出错；平台自己的程序错误没有代号
	if code == "" && !errors.Is(callErr, errProgram) {
		code = codeNetease
	}
	if err := m.markError(wctx, row.id, msg, code); err != nil {
		return nil, err
	}
	if isIdentityConflict(callErr) {
		if err := m.blockIdentity(wctx, row.id); err != nil {
			return nil, err
		}
	}
	if o.keepAlive {
		*events = append(*events, m.event(EventKeepAliveFailed, row, msg))
	}
	return errNetease(callErr), nil
}

// recoverSession 处理会话不能用（网易说未登录、库里已记着失效，或只存了密码没有会话）：
// 能自动重新登录就登一次，成功后用新会话重试 fn。
func (m *Manager) recoverSession(ctx context.Context, st *accountState, row *accountRow, o callOpts,
	sess *netease.Session, fn func(*netease.Session) error, events *[]Event) (outcome, err error) {
	wctx := context.WithoutCancel(ctx)
	// 库里早就记着失效时，原因（比如上次自动重新登录为什么失败）已经在 last_error 里，不拿笼统的话盖掉它，
	// last_error_at 也不动（重启后的冷却期按它推算）。
	unavailable := func(msg string) (error, error) {
		if row.state == StateExpired {
			if row.lastError != "" {
				msg = row.lastError
			}
			return errUnavailable(msg), nil
		}
		if err := m.markExpired(wctx, row.id, msg, codeUnavailable); err != nil {
			return nil, err
		}
		return errUnavailable(msg), nil
	}
	if !row.passwordEnc.Valid || row.email == "" {
		return unavailable("网易登录已失效")
	}
	if until := st.blockedUntil; m.now().Before(until) {
		return unavailable("网易登录已失效，自动重新登录暂停至 " + bjClock(until))
	}
	if row.state != StateExpired {
		// 先记下失效：万一重新登录途中被取消、进程退出，库里的状态也是对的（事件已经发了）。
		if err := m.markExpired(wctx, row.id, "网易登录已失效，正在自动重新登录", codeUnavailable); err != nil {
			return nil, err
		}
	}
	fresh, failure, err := m.autoRelogin(ctx, st, row, sess)
	if err != nil {
		return nil, err
	}
	if failure != nil {
		return m.reloginFailed(wctx, st, row, failure, events)
	}
	*events = append(*events, m.event(EventAutoRelogin, row, "已用保存的密码自动重新登录"))
	callErr, err := m.attempt(ctx, st, row.id, fresh, fn)
	if err != nil {
		return nil, err
	}
	if errors.Is(callErr, netease.ErrNotLoggedIn) {
		// 刚登录上就说未登录：再登也是一样，按失败处理、进入冷却，免得来回登录。
		return m.reloginFailed(wctx, st, row, &loginFailure{message: "重新登录后网易仍提示未登录"}, events)
	}
	return m.settle(ctx, row, o, callErr, events)
}

// loginFailure 是一次没成功的登录：给管理员看的原因、网易的 ret、网易要求的验证码种类，和认得出原因时的错误代号
// （记进 last_error_code；认不出的为空串，按"会话失效"记，见 reloginFailed）。
type loginFailure struct {
	message string
	ret     int
	captcha string
	code    string
}

func describeLoginError(err error) *loginFailure {
	var ce *netease.CaptchaRequiredError
	if errors.As(err, &ce) {
		// 自动重新登录时没有人能过验证码：按失败处理，不留挑战。
		return &loginFailure{message: "网易要求安全验证", ret: ce.Ret, captcha: ce.Kind}
	}
	var le *netease.LoginError
	if errors.As(err, &le) {
		return &loginFailure{message: le.Message, ret: le.Ret, code: codeLoginFailed}
	}
	return &loginFailure{message: "网易登录失败"}
}

// autoRelogin 用保存的邮箱和密码登录一次，带上原会话里的设备 Cookie。成功时新会话已经存好；
// failure 非空表示没登上；err 是取消、数据库出错。
func (m *Manager) autoRelogin(ctx context.Context, st *accountState, row *accountRow,
	device *netease.Session) (*netease.Session, *loginFailure, error) {
	password, err := m.Box.DecryptString(row.passwordEnc.String, PurposePassword)
	if err != nil {
		return nil, &loginFailure{message: "保存的密码无法解密",
			code: codeCredentialsUnreadable}, nil
	}
	if err := m.throttle(ctx, st); err != nil {
		return nil, nil, err
	}
	var sess *netease.Session
	// 兜底：登录流程（解析网易登录服务的回复）panic 了，按这次自动重新登录失败算：进入冷却，过一阵再试。
	if !m.guards.Run(m.Log, "自动重新登录", func() { sess, err = m.Client.NewLogin(row.email, password, device).Start(ctx) }) {
		return nil, &loginFailure{message: "程序错误（见服务日志）"}, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, describeLoginError(err), nil
	}
	// 记过网易身份的，先核对再保存：不是同一个的新会话不存。
	if row.neteaseUserID != "" {
		if err := m.throttle(ctx, st); err != nil {
			return nil, nil, err
		}
		info, err := m.Client.UserInfo(ctx, sess)
		switch {
		case err != nil && ctx.Err() != nil:
			return nil, nil, ctx.Err()
		case err != nil:
			return nil, &loginFailure{message: "重新登录后核对网易身份失败：" + err.Error()}, nil
		}
		if err := checkIdentity(row.neteaseUserID, info.UserID); err != nil {
			if isIdentityConflict(err) {
				if err := m.blockIdentity(context.WithoutCancel(ctx), row.id); err != nil {
					return nil, nil, err
				}
			}
			return nil, &loginFailure{message: err.Error(), code: errCode(err)}, nil
		}
		if err := m.unblockIdentity(context.WithoutCancel(ctx), row.id); err != nil {
			return nil, nil, err
		}
	}
	if err := m.storeLogin(context.WithoutCancel(ctx), row.id, sess); err != nil {
		return nil, nil, err
	}
	resetBackoff(st)
	return sess, nil, nil
}

func (m *Manager) reloginFailed(ctx context.Context, st *accountState, row *accountRow, f *loginFailure,
	events *[]Event) (outcome, err error) {
	m.backOff(st)
	msg := "自动重新登录失败：" + f.message
	code := f.code
	if code == "" {
		code = codeUnavailable
	}
	if err := m.markExpired(ctx, row.id, msg, code); err != nil {
		return nil, err
	}
	e := m.event(EventAutoReloginFailed, row, f.message)
	e.Ret, e.Captcha = f.ret, f.captcha
	*events = append(*events, e)
	return errUnavailable(msg), nil
}

func bjClock(t time.Time) string { return t.In(bjtime.Zone).Format("01-02 15:04") }

// ───────────────────────── 检查与保活 ─────────────────────────

// Check 用账号信息接口检查会话（顺带更新昵称），返回检查后的账号：会话是否有效看 SessionState，原因看 LastError。
// 网易说未登录时标 expired（存了密码、又不在冷却期内就自动重新登录一次，会发事件）；别的失败（网络、网易返回错误）
// 标 error、记 last_error——账号的 error 状态只由它和 KeepAlive 这两个账号级的检查判定；成功时清回 ok。
// 停用的账号也能检查；没有凭据的账号不调网易，原样返回。
// 只有账号不存在（404 not_found）、数据库出错、ctx 取消时返回错误。
func (m *Manager) Check(ctx context.Context, id int64) (*Account, error) {
	ctx = Foreground(ctx) // 界面上的「测试连接」；保活走 check，不经这里
	if _, err := m.check(ctx, id, callOpts{what: "检查登录状态"}); err != nil {
		return nil, err
	}
	return m.Get(ctx, id)
}

// check 是 Check、KeepAlive 共用的账号级检查。网易身份还没记过就记下；记过而这次不一样（或没给）算检查失败
// （账号标 error、记 last_error，调度器不再用它），见 checkIdentity。
func (m *Manager) check(ctx context.Context, id int64, o callOpts) (outcome, err error) {
	return m.checkInfo(ctx, id, o, nil)
}

// checkInfo 让需要身份校验和账号信息的读取共用同一次 users/me。
func (m *Manager) checkInfo(ctx context.Context, id int64, o callOpts, dst *netease.UserInfo) (outcome, err error) {
	recorded, err := m.identityOf(ctx, id)
	if err != nil {
		return nil, err
	}
	var nickname, identity, payType string
	o.nickname, o.identity, o.payType = &nickname, &identity, &payType
	o.accountCheck = true
	return m.call(ctx, id, o, func(s *netease.Session) error {
		info, err := m.Client.UserInfo(ctx, s)
		if err != nil {
			return err
		}
		if err := checkIdentity(recorded, info.UserID); err != nil {
			return err
		}
		nickname, identity, payType = info.Nickname, info.UserID, info.PayType
		if dst != nil {
			*dst = *info
		}
		return nil
	})
}

// KeepAlive 检查各个启用账号的会话，应定期调用（建议每 10 分钟一次）：
//
//   - 会话正常、KeepAliveIdle 内成功调过网易的跳过（定时拉取正用着它）；
//   - 会话正常但闲着的、上次出了错的：调一次账号信息（失效了就按规则自动重新登录）；
//   - 已失效、存了密码的：过了冷却期就自动重新登录（不再拿失效的会话去试）；
//   - 已失效又没存密码的、没有凭据的、停用的：跳过，要人来处理。
//
// 账号逐个检查，规则同 Check：网络、网易返回错误时账号标 error、记 last_error 并发 EventKeepAliveFailed，
// 之后检查成功清回 ok。顺带清掉过期的验证码挑战。
// 只在读账号列表或写库出错、ctx 取消时返回错误。
func (m *Manager) KeepAlive(ctx context.Context) error {
	m.pruneChallenges()
	ids, err := m.keepAliveTargets(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		// 兜底：调网易时的 panic 在 attempt 里就按失败记到账号上了；这里接的是剩下的，这个账号这一轮算出错，接着查下一个。
		if !m.guards.Run(m.Log, "保活检查一个账号", func() {
			_, err = m.check(ctx, id, callOpts{what: "保活检查", source: true, automatic: true, keepAlive: true})
		}) {
			err = errProgram
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) keepAliveTargets(ctx context.Context) ([]int64, error) {
	rows, err := m.DB.QueryContext(ctx,
		`SELECT id, session_state, last_ok_at, password_enc IS NOT NULL, cookies_enc IS NOT NULL
		 FROM netease_accounts WHERE is_active = 1 ORDER BY sort_order, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := m.now()
	var ids []int64
	for rows.Next() {
		var id int64
		var state string
		var lastOK sql.NullInt64
		var hasPassword, hasCookie bool
		if err := rows.Scan(&id, &state, &lastOK, &hasPassword, &hasCookie); err != nil {
			return nil, err
		}
		switch {
		case !hasCookie && !hasPassword:
			continue
		case state == StateExpired && !hasPassword:
			continue
		case state == StateOK && lastOK.Valid && now.Sub(time.Unix(lastOK.Int64, 0)) < m.KeepAliveIdle:
			continue
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
