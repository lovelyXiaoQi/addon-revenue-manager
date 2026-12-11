package accounts

import (
	"context"

	"arris/internal/netease"
)

// 通知要读的几样（internal/notify）：作品被驳回、被系统下架的原因，站内消息的列表，首页的开发者新闻。都是只读的，
// 和拉取（ListItems、DailyTotals）一样经账号管理器调网易：同一个账号排队、限速，会话失效时按规则自动重新登录，
// 网易轮换的 Cookie 回存；账号的状态也同拉取一样处理——成功时标回 ok，"未登录"以外的失败不记到账号上，只把错误返回。
// 账号停用、没有凭据、会话失效又没能自动重新登录时，返回包着 flow.ErrAccountUnavailable 的错误。

// ReviewFeedback 取作品 itemID 在平台 platform（pe / pc）上的审核反馈（被驳回、被系统下架时的原因）。
// 错误：400 bad_platform / bad_item_id（参数不对，不调网易）；包着 flow.ErrAccountUnavailable 的错误；
// 502 netease_error（网易那边出错、回复格式不对）。
func (m *Manager) ReviewFeedback(ctx context.Context, accountID int64, platform, itemID string) ([]netease.ReviewNote, error) {
	p, err := neteasePlatform(platform)
	if err != nil {
		return nil, err
	}
	if !validItemID(itemID) {
		return nil, errBadItemID()
	}
	var notes []netease.ReviewNote
	err = m.source(ctx, accountID, "读取审核反馈", func(s *netease.Session) error {
		var err error
		notes, err = m.Client.ReviewFeedback(ctx, s, p, itemID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return notes, nil
}

// ListMail 取账号的一页站内消息：只有列表（编号、标题、类别、已读与否、时间），永远不取正文——打开一封会被网易标成已读，
// 而那是账号主人在网页上要看的状态。错误同 ReviewFeedback（没有参数错误）。
func (m *Manager) ListMail(ctx context.Context, accountID int64, q netease.MailQuery) (*netease.MailPage, error) {
	var page *netease.MailPage
	err := m.source(ctx, accountID, "读取站内消息", func(s *netease.Session) error {
		var err error
		page, err = m.Client.ListMail(ctx, s, q)
		return err
	})
	if err != nil {
		return nil, err
	}
	return page, nil
}

// DeveloperNews 用账号的会话取开发者平台首页的新闻（全平台一样，用哪个账号取都行）。错误同 ListMail。
func (m *Manager) DeveloperNews(ctx context.Context, accountID int64) (*netease.NewsList, error) {
	var news *netease.NewsList
	err := m.source(ctx, accountID, "读取首页新闻", func(s *netease.Session) error {
		var err error
		news, err = m.Client.DeveloperNews(ctx, s)
		return err
	})
	if err != nil {
		return nil, err
	}
	return news, nil
}
