package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/apperr"
	"arris/internal/reviews"
)

// 作品的审核状态与审核意见（b106，历史在 internal/reviews）：
//
//   - GET /api/works/{listing_id}/review：只查库。能看组件的人（items.view）、有 works.operate 的人、组件的负责人能看状态和各轮的结果；
//     意见原文只给有 works.operate 的人和组件的负责人，别人看到的是 feedback_hidden（有审核意见、无权查看原文）。不接个人访问令牌。
//     "负责人"只看账号绑的成员、不走权限节点，所以给账号绑定成员时 iam 把它算进防提权（ownerGap：没有 works.operate 的绑不上
//     负责着组件的成员，r27 R27-1）。
//   - POST /api/works/{listing_id}/review/refresh：works.operate，不要身份确认（只读网易）。读一次作品列表和这件作品的审核反馈（前台、
//     走账号的队列），存进历史，回最新的。每件作品每分钟最多 2 次（429 review_refresh_too_often，带 Retry-After）。
func (s *Server) routesReviews(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/works/{listing_id}/review", Summary: "作品的审核状态与审核意见", Tags: []string{groupWorks},
		Description: "只查库，不读网易。给出平台记的此刻的状态（status、status_label 中文短词）、apply_review_time，最近一轮的结果（latest：" +
			"状态、op_time、驳回的打包错误码 pack_error_code、审核意见），之前各轮（previous，新的在前，最多 20 轮），fetched_at（最近一次读" +
			"网易审核反馈的时刻）、fetch_outcome（ok 读到了、none 网易说没有——从未提审、failed 没读成）。同一个 apply_review_time 是同一轮。" +
			"权限：items.view、works.operate、组件的负责人能看；意见原文（feedback，去掉了 HTML 标签的纯文字）只给 works.operate 和组件的" +
			"负责人，别人看到 feedback 为 null、feedback_hidden 为真（can_view_feedback 说看的人能不能看）。都没有的 403；作品不存在：有 items.view 或 " +
			"works.operate 的 404，没有的（只可能是负责人）和不是负责人一样回 403（不透露作品在不在）。" +
			"inferred 为真的一轮是推断的（apply_review_time 是反馈的 op_time 原文）。",
	}, fullSession()), s.getReview)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/works/{listing_id}/review/refresh", Summary: "刷新审核反馈", Tags: []string{groupWorks},
		Description: "要 works.operate，不要身份确认（只读网易）。读一次作品列表（镜像进上架项）和这件作品的审核反馈（GET items/categories/" +
			"{pe|pc}/{作品}/feedback，和通知取驳回原因是同一条路；前台、走账号的队列），按此刻的 apply_review_time 存进历史，回同 GET（意见原文照给）。" +
			"网易回 404（从未提审）照常回答，fetch_outcome 是 none。每件作品每分钟最多 2 次：429 review_refresh_too_often（带 Retry-After）。" +
			"服务没接上网易 409 sender_unavailable；读网易的错误 409 netease_unavailable（账号用不了）、502 netease_error。",
	}, need("works.operate")), s.refreshReview)
}

type reviewInput struct {
	ListingID int64 `path:"listing_id"`
}

func (s *Server) getReview(ctx context.Context, in *reviewInput) (*body[reviews.View], error) {
	p := principalOf(ctx)
	operate, items := p.Has("works.operate"), p.Has("items.view")
	if !operate && !items && p.MemberID == nil {
		return nil, apperr.Forbidden() // 什么都看不了、也不可能是负责人：先回答 403，不透露作品在不在
	}
	var owner sql.NullInt64
	err := s.deps.Catalog.DB.QueryRowContext(ctx, `SELECT c.owner_member_id FROM listings l JOIN components c ON c.id = l.component_id
		WHERE l.id = ?`, in.ListingID).Scan(&owner)
	switch {
	case errors.Is(err, sql.ErrNoRows) && (operate || items):
		return nil, apperr.New(http.StatusNotFound, "not_found", "没有这件作品")
	case errors.Is(err, sql.ErrNoRows):
		return nil, apperr.Forbidden() // 没有查看权限、只可能是负责人的：不存在和不是负责人一样回答（r20 R2）
	case err != nil:
		return nil, err
	}
	isOwner := owner.Valid && p.MemberID != nil && *p.MemberID == owner.Int64
	if !operate && !isOwner && !items {
		return nil, apperr.Forbidden()
	}
	v, err := reviews.Get(ctx, s.deps.Catalog.DB, in.ListingID, operate || isOwner)
	if err != nil {
		return nil, err
	}
	return respond(*v), nil
}

func (s *Server) refreshReview(ctx context.Context, in *reviewInput) (*body[reviews.View], error) {
	v, err := s.deps.Works.RefreshReview(ctx, s.worksActor(ctx), in.ListingID)
	if err != nil {
		return nil, err
	}
	return respond(*v), nil
}
