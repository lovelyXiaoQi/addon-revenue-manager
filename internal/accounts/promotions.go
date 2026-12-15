package accounts

import (
	"context"

	"arris/internal/netease"
	"arris/internal/promotions"
)

// 排期运行时沿用账号后台队列，避免阻塞正在操作页面的用户。
func promotionPriority(ctx context.Context) context.Context {
	if promotions.IsScheduled(ctx) {
		return ctx
	}
	return Foreground(ctx)
}

// 每次完整读取先核对身份，每个分页请求都重新排队并检查账号状态。
func (m *Manager) promotionReader(ctx context.Context, id int64) (*netease.UserInfo, promotions.Request, error) {
	var info netease.UserInfo
	outcome, err := m.checkInfo(ctx, id, callOpts{what: "核对推广位账号", source: true, automatic: true}, &info)
	if err != nil {
		return nil, nil, err
	}
	if outcome != nil {
		return nil, nil, outcome
	}
	if info.UserID == "" {
		return nil, nil, errIdentityUnverified()
	}
	return &info, func(ctx context.Context, what string, get func(*netease.Client, *netease.Session) error) error {
		return m.source(ctx, id, what, func(s *netease.Session) error { return get(m.Client, s) })
	}, nil
}

func (m *Manager) ReadPromotions(ctx context.Context, id int64) (*promotions.Snapshot, error) {
	ctx = promotionPriority(ctx)
	info, get, err := m.promotionReader(ctx, id)
	if err != nil {
		return nil, err
	}
	return promotions.Read(ctx, info.PromotionAgreement, get)
}

func (m *Manager) ReadPromotionRecords(ctx context.Context, id int64) ([]netease.PromotionApplication, error) {
	ctx = promotionPriority(ctx)
	_, get, err := m.promotionReader(ctx, id)
	if err != nil {
		return nil, err
	}
	return promotions.ReadApplications(ctx, get)
}

func (m *Manager) ReadPromotionGate(ctx context.Context, id int64, recent bool) (netease.PromotionGate, error) {
	ctx = promotionPriority(ctx)
	var gate netease.PromotionGate
	err := m.source(ctx, id, "读取推广位账号限制", func(s *netease.Session) error {
		var err error
		gate, err = m.Client.PromotionGate(ctx, s)
		return err
	})
	if err != nil || !recent || gate.Limited {
		return gate, err
	}
	err = m.source(ctx, id, "读取推广位申请提示", func(s *netease.Session) error {
		var err error
		gate.Tip, err = m.Client.PromotionApplyTip(ctx, s)
		return err
	})
	return gate, err
}

// UploadPromotion 只给公开宣传图取一次临时凭证。等同账号上传完，再在真正传文件之前做最后一次本地核对。
func (m *Manager) UploadPromotion(ctx context.Context, id int64, file netease.UploadFile, before func() error) (string, error) {
	tok, err := m.GetFileToken(ctx, id, "image", false)
	if err != nil {
		return "", err
	}
	if u, err := netease.CheckUploadURL(tok.URL); err != nil || u.Hostname() != "fp.ps.netease.com" {
		return "", errUnavailable("宣传图上传地址不对")
	}
	r, err := m.uploadFile(ctx, id, tok, file, before)
	if err != nil {
		return "", err
	}
	return netease.CheckPromotionImage(r, file.Size)
}

// ApplyPromotion 在账号锁和限速等待后记录发送意图。未登录、超时、二次确认均不会触发自动重发。
func (m *Manager) ApplyPromotion(ctx context.Context, id int64, input netease.PromotionApply, before func() error) (netease.PromotionReply, error) {
	var guardErr error
	res, err := m.writeOnce(ctx, id, "申请推广位", func(s *netease.Session) *netease.WriteResult {
		if guardErr = before(); guardErr != nil {
			return &netease.WriteResult{Outcome: netease.WriteNotSent}
		}
		return m.Client.ApplyPromotion(ctx, s, input)
	})
	if err != nil {
		return netease.PromotionReply{Outcome: netease.WriteNotSent}, err
	}
	return netease.PromotionReplyOf(res), guardErr
}
