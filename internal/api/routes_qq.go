package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/qqcmd"
)

// 本人的 QQ 绑定（internal/qqcmd）：QQ 群里 @机器人 的只读查询按"这个发送者绑定的平台账号此刻的权限"回答。绑定的做法是
// 在这里生成一次性码，再在群里 @机器人 发"绑定 <码>"。都要完整会话，只操作本人：
//
//   - 生成码不要身份确认：它不改变任何权限，绑上以后也只是只读查询、回复里不带金额；写审计 qq.bind_code_created；
//   - 解绑写审计 qq.binding_deleted（对象是绑定的编号）。群里绑上时 qqcmd 写 qq.binding_created。
//
// 审计里没有码、群的编号和匿名编号。

func (s *Server) routesQQ(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/auth/qq-bindings", Summary: "我的 QQ 绑定", Tags: []string{groupAuth},
		Description: "按绑定时间排。nickname 是绑定那一刻的群内昵称，只作显示。",
	}, fullSession()), s.listQQBindings)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/auth/qq-bindings/code", Summary: "生成 QQ 绑定码", Tags: []string{groupAuth},
		Description: "8 位数字，5 分钟有效，只在这一次回复里给出；用一次就作废；再生成一次，上一个立即作废。" +
			"在群里 @机器人 发「绑定 <码>」，发送者就绑到本账号。expires_at 是服务器时钟的过期时刻，expires_in 是回答时还剩的秒数" +
			"（向下取整，最少 0），倒计时按 expires_in 算，不依赖两边时钟一致。",
	}, fullSession()), s.createQQBindCode)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodDelete, Path: "/api/auth/qq-bindings/{binding_id}", Summary: "解除 QQ 绑定", Tags: []string{groupAuth},
		Description: "不是自己的、不存在的：404 not_found。",
	}, fullSession()), s.deleteQQBinding)
}

// qqBindings 是这一层用的绑定存取：Deps.QQBindings，没给时用账号服务的库和服务器密钥、这一层的时钟。
func (s *Server) qqBindings() *qqcmd.Bindings {
	if s.deps.QQBindings != nil {
		return s.deps.QQBindings
	}
	return &qqcmd.Bindings{DB: s.deps.IAM.DB, Box: s.deps.IAM.Box, Now: s.now}
}

// qqActor 是发起请求的人（审计用）。
func qqActor(ctx context.Context) qqcmd.Actor {
	p := principalOf(ctx)
	return qqcmd.Actor{UserID: p.UserID, Username: p.Username, IP: p.Client.IP}
}

// qqBindingView 是本人的一条 QQ 绑定。
type qqBindingView struct {
	ID        int64  `json:"id"`
	Scene     string `json:"scene" enum:"group,c2c" doc:"group 群；c2c 单聊（首版没有）"`
	Nickname  string `json:"nickname" doc:"绑定那一刻的群内昵称，只作显示；没取到时是空字符串"`
	CreatedAt int64  `json:"created_at"`
}

func (s *Server) listQQBindings(ctx context.Context, _ *struct{}) (*body[[]qqBindingView], error) {
	list, err := s.qqBindings().List(ctx, principalOf(ctx).UserID)
	if err != nil {
		return nil, err
	}
	out := make([]qqBindingView, 0, len(list))
	for _, b := range list {
		out = append(out, qqBindingView{ID: b.ID, Scene: b.Scene, Nickname: b.Nickname, CreatedAt: b.CreatedAt})
	}
	return respond(out), nil
}

// qqBindCodeView 是刚生成的绑定码。
type qqBindCodeView struct {
	Code      string `json:"code" doc:"8 位数字；只在这一次回复里给出"`
	ExpiresAt int64  `json:"expires_at" doc:"过期时刻（Unix 秒，服务器时钟）"`
	ExpiresIn int64  `json:"expires_in" doc:"还剩多少秒（按服务器回答时的时钟算，向下取整，最少 0）；界面倒计时用它"`
}

func (s *Server) createQQBindCode(ctx context.Context, _ *struct{}) (*body[qqBindCodeView], error) {
	c, err := s.qqBindings().NewCode(ctx, qqActor(ctx))
	if err != nil {
		return nil, err
	}
	return respond(qqBindCodeView{Code: c.Code, ExpiresAt: c.ExpiresAt, ExpiresIn: max(c.ExpiresAt-s.now().Unix(), 0)}), nil
}

type qqBindingIDInput struct {
	BindingID int64 `path:"binding_id"`
}

func (s *Server) deleteQQBinding(ctx context.Context, in *qqBindingIDInput) (*body[okBody], error) {
	if err := s.qqBindings().Unbind(ctx, qqActor(ctx), in.BindingID); err != nil {
		return nil, err
	}
	return okResponse(), nil
}
