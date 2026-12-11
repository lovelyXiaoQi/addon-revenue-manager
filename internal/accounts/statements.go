package accounts

import (
	"context"
	"errors"

	"arris/internal/netease"
)

// ReadStatements 读账号 accountID 在平台 platform（pe / pc）上的网易结算单列表（netease.Client.Statements：GET incomes/），
// 给 internal/statements 的后台读取用。withPayType 为真时先在同一次账号调用里读一次 users/me，结算类型（pay_type）随调用成功
// 写进库（账号还没记下结算类型时用，平时检查、登录成功时已经顺带更新）；users/me 读失败（网易说未登录除外）不影响读结算单，
// 只是这次没有结算类型。结算单详情（incomes/{id}）和申请结算不读、不调。
//
// 走的是同 ListItems 一样的路：账号停用、没有凭据、发现过另一个网易身份时不调网易；网易说未登录时照常处理（标 expired、自动重新
// 登录、冷却）；别的失败不改账号的状态、不写 last_error，只把错误返回。
//
// 错误：平台不对 400 bad_platform；账号不可用时包着 flow.ErrAccountUnavailable（错误链里有 409 netease_unavailable）；发现过
// 另一个网易身份 409 netease_identity_mismatch；网易那边出错（含回复格式不对、太大）是 502 netease_error。
func (m *Manager) ReadStatements(ctx context.Context, accountID int64, platform string, withPayType bool) (*netease.StatementList, error) {
	p, err := neteasePlatform(platform)
	if err != nil {
		return nil, err
	}
	var out *netease.StatementList
	var payType string
	o := callOpts{what: "读取结算单", source: true, automatic: true}
	if withPayType {
		o.payType = &payType
	}
	outcome, err := m.call(ctx, accountID, o, func(s *netease.Session) error {
		if withPayType {
			info, err := m.Client.UserInfo(ctx, s)
			switch {
			case err == nil:
				payType = info.PayType
			case errors.Is(err, netease.ErrNotLoggedIn) || ctx.Err() != nil:
				return err
			}
		}
		var err error
		out, err = m.Client.Statements(ctx, s, p)
		return err
	})
	if err != nil {
		return nil, err
	}
	if outcome != nil {
		return nil, outcome
	}
	return out, nil
}
