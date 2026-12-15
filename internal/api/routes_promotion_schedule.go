package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/db"
	"arris/internal/promotions"
)

const scheduleNode = "promotions.schedule"

var scheduleNeeds = []string{scheduleNode, "promotions.view", "promotions.materials.all", "promotions.apply"}

func (s *Server) routesPromotionSchedule(api huma.API) {
	const base = "/api/promotions/{account_id}/schedule"
	op := func(method, path, title, description string, permissions ...string) huma.Operation {
		return s.op(huma.Operation{Method: method, Path: path, Summary: title, Description: description, Tags: []string{"推广位"}}, need(permissions...))
	}
	huma.Register(api, op(http.MethodGet, base, "每周申请排期", "读取本地设置、上周和未来执行时段，默认关闭。", "promotions.view"), s.getPromotionSchedule)
	huma.Register(api, op(http.MethodPost, base+"/review", "预览每周自动申请", "只读网易，核实展示周、授权版本、已用名额和提示，随机分段并签发核对单。", scheduleNeeds...), s.reviewPromotionSchedule)
	huma.Register(api, op(http.MethodPut, base, "授权每周自动申请", "需身份确认，仅限核对单内已确定的组件、版本和时间。", scheduleNeeds...), s.enablePromotionSchedule)
	huma.Register(api, op(http.MethodPost, base+"/pause", "暂停该账号自动申请", "立即使未来发送授权失效，保留已提交的申请。", scheduleNode, "promotions.view"), s.pausePromotionSchedule)
	huma.Register(api, op(http.MethodPost, "/api/promotions/schedules/pause", "暂停全部自动申请", "停止所有账号未发送的自动申请。", scheduleNode, "promotions.view"), s.pauseAllPromotionSchedules)
}

type scheduleReviewInput struct {
	AccountID int64 `path:"account_id" minimum:"1"`
	Body      promotions.ScheduleInput
}
type scheduleApproveInput struct {
	AccountID int64 `path:"account_id" minimum:"1"`
	Body      promotions.ScheduleApproval
}

func (s *Server) getPromotionSchedule(ctx context.Context, in *promotionInput) (*body[promotions.ScheduleView], error) {
	if _, err := s.deps.Accounts.Get(ctx, in.AccountID); err != nil {
		return nil, err
	}
	v, err := s.promotionSender.Schedule(ctx, in.AccountID)
	if err != nil {
		return nil, err
	}
	return respond(v), nil
}

func (s *Server) reviewPromotionSchedule(ctx context.Context, in *scheduleReviewInput) (*body[promotions.ScheduleReview], error) {
	if ok, wait := s.promotionChecks.take(in.AccountID); !ok {
		return nil, errRateLimited(wait)
	}
	ctx, cancel := context.WithTimeout(ctx, 100*time.Second)
	defer cancel()
	v, err := s.promotionSender.ReviewSchedule(ctx, s.promotionOperator(ctx), in.AccountID, in.Body)
	if err != nil {
		return nil, err
	}
	return respond(v), nil
}

func (s *Server) enablePromotionSchedule(ctx context.Context, in *scheduleApproveInput) (*body[promotions.ScheduleView], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	a := s.promotionOperator(ctx)
	p := principalOf(ctx)
	a.Authorize = func(ctx context.Context, q db.Querier) error {
		return s.deps.IAM.RequireLiveStepUp(ctx, q, p, scheduleNode, scheduleNeeds[1:]...)
	}
	v, err := s.promotionSender.Enable(ctx, a, in.AccountID, in.Body)
	if err != nil {
		return nil, err
	}
	return respond(v), nil
}

func (s *Server) pausePromotionSchedule(ctx context.Context, in *promotionInput) (*body[promotions.ScheduleView], error) {
	if err := s.promotionSender.Pause(ctx, in.AccountID); err != nil {
		return nil, err
	}
	return s.getPromotionSchedule(ctx, in)
}

func (s *Server) pauseAllPromotionSchedules(ctx context.Context, in *struct{}) (*body[bool], error) {
	if err := s.promotionSender.Pause(ctx, 0); err != nil {
		return nil, err
	}
	return respond(true), nil
}

func (s *Server) checkPromotionOwner(ctx context.Context, q db.Querier, user int64) error {
	return s.deps.IAM.RequireGrantOwner(ctx, q, user, scheduleNeeds...)
}

// RunPromotionSchedule 在生产服务完成数据库恢复并开始监听后启动。没有授权时不访问网易。
func (s *Server) RunPromotionSchedule(ctx context.Context) {
	s.promotionSender.RunSchedules(ctx, s.deps.Accounts, s.checkPromotionOwner)
}
