package accounts

import (
	"context"
	"encoding/json"

	"arris/internal/netease"
)

// ReadFormConfig 读账号 accountID 的资料表单要的三样公开配置：作品表单配置（GET items/mc_consts/，宣传图图位、类别、版本、
// 推荐标签、定价方式从这里来）、定价设置（GET setting/common/?name=item_price_setting，定价档位）、默认标签表（GET item-tag/），
// 给 internal/formconfig 的后台读取用。三个请求在同一次账号调用里依次发（同账号串行、限速），任何一样失败整次算失败（三样
// 一起存，见 formconfig）。走的是同 ListItems 一样的路（source）：账号停用、没有凭据、发现过另一个网易身份时不调网易；
// 网易说未登录时照常处理（标 expired、自动重新登录、冷却）；别的失败不改账号的状态、不写 last_error，只把错误返回。
//
// 错误：账号不可用时包着 flow.ErrAccountUnavailable（错误链里有 409 netease_unavailable）；发现过另一个网易身份 409
// netease_identity_mismatch；网易那边出错（含回复格式不对、太大）是 502 netease_error。
func (m *Manager) ReadFormConfig(ctx context.Context, accountID int64) (*netease.FormSettings, error) {
	var out netease.FormSettings
	err := m.source(ctx, accountID, "读取表单配置", func(s *netease.Session) error {
		var err error
		if out.Consts, err = m.Client.FormConfig(ctx, s); err != nil {
			return err
		}
		if out.Price, err = m.Client.PriceSetting(ctx, s); err != nil {
			return err
		}
		out.Tags, err = m.Client.ItemTags(ctx, s)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// ReadItemDetail 读账号 accountID 在平台 platform（pe / pc）上的作品 itemID 的详情原文（netease.Client.ItemDetail），给
// internal/submissions 存"网易上的现状"用（后台读，不在用户的请求里等）。路同 ReadFormConfig；错误同上，平台不对 400
// bad_platform。
//
// 排队按前台（见 queue.go）：调它的都是人发起的事——建更新类的草稿、重读现状、发往网易（写之前、核对）、作品操作（挂到主包
// 前后），定时任务不读详情。
func (m *Manager) ReadItemDetail(ctx context.Context, accountID int64, platform, itemID string) (json.RawMessage, error) {
	ctx = Foreground(ctx)
	p, err := neteasePlatform(platform)
	if err != nil {
		return nil, err
	}
	var data json.RawMessage
	err = m.source(ctx, accountID, "读取作品详情", func(s *netease.Session) error {
		var err error
		data, err = m.Client.ItemDetail(ctx, s, p, itemID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return data, nil
}
