package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/apperr"
	"arris/internal/db"
	"arris/internal/promotions"
)

func (s *Server) routesPromotionApplications(api huma.API) {
	const base = "/api/promotions/{account_id}/applications"
	const item = base + "/{operation_id}"
	op := func(method, path, title, description string) huma.Operation {
		return s.op(huma.Operation{Method: method, Path: path, Summary: title, Description: description, Tags: []string{"推广位"}}, need("promotions.view", "promotions.apply"))
	}
	huma.Register(api, op(http.MethodGet, base, "单件申请进度", "当前账号近 30 笔本地操作。未完成的优先显示。不请求网易。"), s.listPromotionApplications)
	huma.Register(api, op(http.MethodGet, base+"/review", "核对单件申请", "只读。重新检查两端记录、账号限制、展示周和入选组件。提前执行排期时同时提交 execution_week、slot_ordinal、schedule_revision 和 scheduled_at。确认后只执行这一件，原时段不再自动执行。"), s.previewPromotionApplication)
	huma.Register(api, op(http.MethodGet, item+"/review", "核对同周期再次申请", "仅等待二次确认时可用。核对原申请、原图文和最新资格。"), s.previewRepeatPromotion)
	huma.Register(api, pictureOp(op(http.MethodGet, base+"/image", "核对单的宣传图", "核对单里那一版素材的成图（940×450），"+
		"按 component_id、version 取，核对单的 image_sha256 前 12 位作 v。只读本地，不请求网易。"+promotionPictureDoc)), s.getPromotionReviewImage)
	huma.Register(api, op(http.MethodPost, base, "上传宣传图并申请一件推广位", "需要身份确认。仅接受刚核对过的 ticket 及对应提示的确认。第一次提交就可能生效。重复提交同一核对单只返回原操作。"), s.submitPromotionApplication)
	huma.Register(api, op(http.MethodPost, item+"/check", "回查推广位申请", "只读网易两端申请记录，不重新发送。"), s.checkPromotionApplication)
	huma.Register(api, op(http.MethodPost, item+"/cancel", "取消继续申请", "仅取消等待二次确认的本地操作，不撤回官网记录。需要身份确认。"), s.cancelPromotionApplication)
	huma.Register(api, op(http.MethodPost, item+"/resolve", "人工核对申请回执", "需要身份确认并在官网核实。回执冲突时指定受理编号，须再次查到同一作品、位置、展示周的记录。无回执的请求提交满 10 分钟且再次回读无匹配记录，才能确认未受理。"), s.resolvePromotionApplication)
}

type promotionReviewInput struct {
	AccountID   int64  `path:"account_id" minimum:"1"`
	ComponentID int64  `query:"component_id" required:"true" minimum:"1"`
	Version     int64  `query:"version" required:"true" minimum:"1"`
	Start       int64  `query:"start_time" required:"true" minimum:"1"`
	Week        int64  `query:"execution_week" minimum:"1"`
	Ordinal     int    `query:"slot_ordinal" minimum:"1" maximum:"5"`
	Revision    int64  `query:"schedule_revision" minimum:"1"`
	RunAt       int64  `query:"scheduled_at" minimum:"1"`
	RetryID     string `query:"retry_operation_id" pattern:"^[a-f0-9]{32}$" doc:"仅重试原时段未发出过申请的操作"`
}

type promotionReviewImageInput struct {
	AccountID   int64  `path:"account_id" minimum:"1"`
	ComponentID int64  `query:"component_id" required:"true" minimum:"1"`
	Version     int64  `query:"version" required:"true" minimum:"1"`
	V           string `query:"v" maxLength:"64" doc:"核对单 image_sha256 的前 12 位：对得上时长期缓存"`
	IfNoneMatch string `header:"If-None-Match" maxLength:"1024"`
}

type promotionOperationInput struct {
	AccountID int64  `path:"account_id" minimum:"1"`
	ID        string `path:"operation_id" pattern:"^[a-f0-9]{32}$"`
}

type promotionApprovalInput struct {
	AccountID int64 `path:"account_id" minimum:"1"`
	Body      promotions.Approval
}

type promotionResolutionInput struct {
	AccountID int64  `path:"account_id" minimum:"1"`
	ID        string `path:"operation_id" pattern:"^[a-f0-9]{32}$"`
	Body      struct {
		Confirmed bool   `json:"confirmed_not_applied"`
		Receipt   string `json:"application_id,omitempty" pattern:"^[a-zA-Z0-9_-]{1,100}$"`
	}
}

func (s *Server) promotionOperator(ctx context.Context) promotions.Operator {
	p := principalOf(ctx)
	return promotions.Operator{UserID: p.UserID, Remote: s.deps.Accounts, CheckGrant: s.checkPromotionOwner,
		Authorize: func(ctx context.Context, q db.Querier) error {
			return s.deps.IAM.RequireLiveStepUp(ctx, q, p, "promotions.apply", "promotions.view")
		}}
}

func (s *Server) getPromotionReviewImage(ctx context.Context, in *promotionReviewImageInput) (*pictureOut, error) {
	return promotionPicture(pictureQuery{in.V, in.IfNoneMatch}, func(skip func(string) bool) (*promotions.Picture, error) {
		return s.deps.Promotions.ReviewPicture(ctx, in.AccountID, in.ComponentID, in.Version, skip)
	})
}

func (s *Server) listPromotionApplications(ctx context.Context, in *promotionInput) (*body[[]promotions.Operation], error) {
	out, err := s.promotionSender.List(ctx, in.AccountID)
	if err != nil {
		return nil, err
	}
	return respond(out), nil
}

func (s *Server) previewPromotionApplication(ctx context.Context, in *promotionReviewInput) (*body[promotions.Review], error) {
	var slot *promotions.SlotRef
	if in.Week != 0 || in.Ordinal != 0 || in.Revision != 0 || in.RunAt != 0 || in.RetryID != "" {
		if in.Week <= 0 || in.Ordinal <= 0 || in.Revision <= 0 || in.RunAt <= 0 {
			return nil, apperr.BadRequest("invalid_input", "请提供完整的待执行时段")
		}
		slot = &promotions.SlotRef{Week: in.Week, Ordinal: in.Ordinal, Revision: in.Revision, RunAt: in.RunAt, RetryID: in.RetryID}
	}
	return s.promotionReview(ctx, in.AccountID, promotions.Target{ComponentID: in.ComponentID, Version: in.Version, Start: in.Start}, "", slot)
}

func (s *Server) previewRepeatPromotion(ctx context.Context, in *promotionOperationInput) (*body[promotions.Review], error) {
	return s.promotionReview(ctx, in.AccountID, promotions.Target{}, in.ID, nil)
}

func (s *Server) promotionReview(ctx context.Context, account int64, target promotions.Target, repeatID string, slot *promotions.SlotRef) (*body[promotions.Review], error) {
	if ok, wait := s.promotionChecks.take(account); !ok {
		return nil, errRateLimited(wait)
	}
	ctx, cancel := context.WithTimeout(ctx, 100*time.Second)
	defer cancel()
	v, err := s.promotionSender.Review(ctx, s.promotionOperator(ctx), account, target, repeatID, slot)
	if err != nil {
		return nil, err
	}
	return respond(*v), nil
}

func (s *Server) submitPromotionApplication(ctx context.Context, in *promotionApprovalInput) (*body[promotions.Operation], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	v, err := s.promotionSender.Start(ctx, s.promotionOperator(ctx), in.AccountID, in.Body)
	if err != nil {
		return nil, err
	}
	return respond(v), nil
}

func (s *Server) checkPromotionApplication(ctx context.Context, in *promotionOperationInput) (*body[promotions.Operation], error) {
	if ok, wait := s.promotionChecks.take(in.AccountID); !ok {
		return nil, errRateLimited(wait)
	}
	v, err := s.promotionSender.Check(ctx, s.promotionOperator(ctx), in.AccountID, in.ID, promotions.Resolution{})
	if err != nil {
		return nil, err
	}
	return respond(v), nil
}

func (s *Server) cancelPromotionApplication(ctx context.Context, in *promotionOperationInput) (*body[promotions.Operation], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	v, err := s.promotionSender.Cancel(ctx, s.promotionOperator(ctx), in.AccountID, in.ID)
	if err != nil {
		return nil, err
	}
	return respond(v), nil
}

func (s *Server) resolvePromotionApplication(ctx context.Context, in *promotionResolutionInput) (*body[promotions.Operation], error) {
	if in.Body.Confirmed == (in.Body.Receipt != "") {
		return nil, apperr.BadRequest("confirmation_required", "请填写已核实的受理编号或确认未受理")
	}
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	if ok, wait := s.promotionChecks.take(in.AccountID); !ok {
		return nil, errRateLimited(wait)
	}
	v, err := s.promotionSender.Check(ctx, s.promotionOperator(ctx), in.AccountID, in.ID, promotions.Resolution{Absent: in.Body.Confirmed, Receipt: in.Body.Receipt})
	if err != nil {
		return nil, err
	}
	return respond(v), nil
}
