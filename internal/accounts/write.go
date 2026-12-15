package accounts

import (
	"context"
	"database/sql"
	"errors"

	"arris/internal/catalog"
	"arris/internal/netease"
)

// 往网易写（二期 2.4，internal/submissions 的发送）用的几个入口。要凭证、写作品、读列表和读一样走账号的锁、限速，但写作品不走
// call：call 在"未登录"时会自动重新登录、把 fn 再调一次，写作品的请求不能发第二次（见 call 的说明）。
//
//   - GetFileToken：要上传凭证是读操作，走 call（未登录时照常自动重新登录、再要一次）。
//   - UploadFile：传文件到文件服务器（不带 Cookie，不用会话）：不占账号的锁、不算进开发者平台接口的限速（文件服务器是另一组
//     主机），同一个账号同一时间只传一个文件（r10 L1：传一个大视频时这个账号的拉取、读现状照常）；重传由调用方决定。
//   - WriteItem：新建 / 更新作品，只发一次；网易说未登录时把账号标成失效（发事件），不自动重新登录、不重发——由人重新登录
//     之后自己再点一次。账号停用、没有会话、发现过另一个网易身份时一个字节都不发。
//   - OperateWork：作品操作（提审、撤回提审，internal/works），规矩同 WriteItem。
//   - ListWorks：读作品列表（核对"结果不明"的新建、作品操作前后看状态用），同 ListItems。

// GetFileToken 要一个上传凭证（netease.Client.GetFileToken）。错误同 ReadItemDetail；账号停用时不发。
func (m *Manager) GetFileToken(ctx context.Context, accountID int64, fileType string, secure bool) (*netease.FileToken, error) {
	ctx = promotionPriority(ctx) // 人工操作排在前台，定时推广走后台队列。
	var tok *netease.FileToken
	err := m.source(ctx, accountID, "要上传凭证", func(s *netease.Session) error {
		var err error
		tok, err = m.Client.GetFileToken(ctx, s, fileType, secure)
		return err
	})
	if err != nil {
		return nil, err
	}
	return tok, nil
}

// UploadFile 把文件传到凭证里的地址（netease.Client.UploadFile，只发一次）：不占账号的锁、不等限速，只等这个账号上一个文件
// 传完。err 只是本地的问题（账号不存在 404、ctx 取消）；传的结果在 UploadResult 里。
func (m *Manager) UploadFile(ctx context.Context, accountID int64, tok *netease.FileToken, f netease.UploadFile) (*netease.UploadResult, error) {
	return m.uploadFile(ctx, accountID, tok, f, nil)
}

func (m *Manager) uploadFile(ctx context.Context, accountID int64, tok *netease.FileToken, f netease.UploadFile, before func() error) (*netease.UploadResult, error) {
	var one int
	err := m.DB.QueryRowContext(ctx, `SELECT 1 FROM netease_accounts WHERE id = ?`, accountID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound()
	}
	if err != nil {
		return nil, err
	}
	st := m.account(accountID)
	select {
	case st.upload <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-st.upload }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if before != nil {
		if err := before(); err != nil {
			return nil, err
		}
	}
	var res *netease.UploadResult
	if !m.guards.Run(m.Log, "传文件到网易", func() { res = m.Client.UploadFile(ctx, tok, f) }) {
		return &netease.UploadResult{WriteResult: netease.WriteResult{Outcome: netease.WriteUnknown, Reason: "程序错误（见服务日志）"}}, nil
	}
	return res, nil
}

// ErrWriteNotSent：账号此刻用不了（停用、没登录、会话解不开、发现过另一个网易身份），写请求没有发出去。错误链里有原因
// （409 netease_unavailable / netease_identity_mismatch）。
var ErrWriteNotSent = errors.New("写请求没有发出去")

type notSentError struct{ cause error }

func (e *notSentError) Error() string   { return e.cause.Error() }
func (e *notSentError) Unwrap() []error { return []error{ErrWriteNotSent, e.cause} }

// WriteItem 新建（itemID 为空）或更新手机版作品 itemID：占着账号的锁、按限速放行，用保存的会话发一次（netease.Client.WriteItem），
// 不重发。账号用不了时不发，返回包着 ErrWriteNotSent 的错误；网易说未登录（HTTP 401、status no_login：没处理）时把账号标成
// 失效、发 EventSessionExpired，结果照样交回（Outcome 是 WriteNotLoggedIn），不自动重新登录。会话被网易轮换了就回存。
// err 只在账号用不了、账号不存在、数据库出错、ctx 在发之前取消时不为 nil。
func (m *Manager) WriteItem(ctx context.Context, accountID int64, itemID string, body []byte) (*netease.WriteResult, error) {
	return m.writeOnce(ctx, accountID, "往网易写作品", func(sess *netease.Session) *netease.WriteResult {
		return m.Client.WriteItem(ctx, sess, itemID, body)
	})
}

// OperateWork 对手机版作品 itemID 做操作 op（netease.Client.OperateWork：提审、撤回提审），规矩同 WriteItem：占着账号的锁、
// 按限速放行、只发一次、未登录时标失效不重发；账号用不了时不发（包着 ErrWriteNotSent）。
func (m *Manager) OperateWork(ctx context.Context, accountID int64, itemID, op string, body []byte) (*netease.WriteResult, error) {
	return m.writeOnce(ctx, accountID, "往网易做作品操作", func(sess *netease.Session) *netease.WriteResult {
		return m.Client.OperateWork(ctx, sess, itemID, op, body)
	})
}

// writeOnce 是写请求的共用部分（WriteItem、OperateWork）：what 是日志里说的事。
func (m *Manager) writeOnce(ctx context.Context, accountID int64, what string, send func(*netease.Session) *netease.WriteResult) (*netease.WriteResult, error) {
	ctx = promotionPriority(ctx) // 人工操作排在前台，定时推广走后台队列。
	st, tok, row, err := m.begin(ctx, accountID)
	if err != nil {
		return nil, err
	}
	var events []Event
	defer func() {
		st.unlock(tok)
		m.emit(events)
	}()
	switch {
	case !row.isActive:
		return nil, &notSentError{errUnavailable("网易账号已停用")}
	case row.identityBlocked:
		return nil, &notSentError{errIdentityBlocked()}
	case !row.cookiesEnc.Valid || row.state == StateExpired:
		return nil, &notSentError{errUnavailable("网易登录已失效，请先重新登录")}
	}
	sess, err := m.openSession(row.cookiesEnc.String)
	if err != nil {
		return nil, &notSentError{errUnavailable("保存的网易会话无法解密")}
	}
	if err := m.throttle(ctx, st); err != nil {
		return nil, err
	}
	var res *netease.WriteResult
	if !m.guards.Run(m.Log, what, func() { res = send(sess) }) {
		// 不知道 panic 在发之前还是之后：按结果不明。
		res = &netease.WriteResult{Outcome: netease.WriteUnknown, Reason: "程序错误（见服务日志）"}
	}
	wctx := context.WithoutCancel(ctx)
	if sess.Changed() {
		if err := m.saveSession(wctx, row.id, sess); err != nil {
			return res, nil // 会话没存上不改变这次写的结果
		}
	}
	switch res.Outcome {
	case netease.WriteNotLoggedIn:
		if err := m.markExpired(wctx, row.id, "网易登录已失效（"+what+"时发现）", codeUnavailable); err == nil && row.state != StateExpired {
			events = append(events, m.event(EventSessionExpired, row, "网易登录已失效（"+what+"时发现）"))
		}
	case netease.WriteOK, netease.WriteRejected:
		_ = m.markOK(wctx, row.id, nil, nil, nil)
	}
	return res, nil
}

// ListWorks 读账号在平台上的作品列表（同 ListItems，只要作品）。
func (m *Manager) ListWorks(ctx context.Context, accountID int64, platform string) ([]catalog.RemoteItem, error) {
	ctx = Foreground(ctx) // b88：核对新建、作品操作前后看状态，人发起的（见 queue.go）
	list, err := m.ListItems(ctx, accountID, platform)
	if err != nil {
		return nil, err
	}
	return list.Items, nil
}
