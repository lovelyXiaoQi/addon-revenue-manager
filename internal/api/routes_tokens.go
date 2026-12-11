package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/iam"
)

// 接口组「访问令牌」：个人访问令牌的管理（本人、管理员）和命令行的 whoami（token-info）。规则在 internal/iam 的 tokens.go；
// 令牌怎么认、能打哪些接口在 tokens.go。管理接口只接网页的会话（令牌打过来 403 token_not_allowed：不在白名单里）。
const groupTokens = "访问令牌"

func (s *Server) routesTokens(api huma.API) {
	op := func(method, path, summary, desc string, r rule) huma.Operation {
		return s.op(huma.Operation{Method: method, Path: path, Summary: summary, Description: desc, Tags: []string{groupTokens}}, r)
	}
	huma.Register(api, op(http.MethodGet, "/api/auth/token-info", "当前令牌",
		"命令行的 whoami：发起请求的这个令牌（名字、前缀、声明的范围、此刻实际有效的范围、到期）、它的主人、服务端的版本和时间。"+
			"不回明文。", tokenOnlyRule()), s.tokenInfo)
	huma.Register(api, op(http.MethodGet, "/api/auth/tokens", "我的访问令牌",
		"能用的在前，其余按新到旧，最多 100 个。status：active 能用、expired 过期、revoked 吊销（revoke_reason 说为什么）。", fullSession()),
		s.listTokens)
	huma.Register(api, op(http.MethodPost, "/api/auth/tokens", "新建访问令牌",
		"回答里的 secret 是令牌的明文，只出现这一次。先回答不用身份确认就能判定的：400 bad_token_name（1–60 个字、不能有控制字符）、"+
			"400 bad_scopes（至少一个，只能是 uploads.read、uploads.write、income.read）、400 bad_expiry（只能是 7、30、90，不带是 30）、"+
			"403 forbidden（本人此刻够不着的范围：uploads.write 要 uploads.submit，uploads.read 要 uploads.submit、uploads.view.own "+
			"之一，income.read 要 income.view.own、income.view.all 之一；令牌借不到看全部提交、审批的权限，凭令牌只看得到本人的提交；"+
			"income.read 只能查按天、按组件的流水，看得到的组件同本人在网页上看到的）、409 token_limit（能用的已有 5 个）、400 totp_not_enabled（身份确认要动态验证码，"+
			"没启用双因素身份认证的先启用）；都没有才要身份确认（403 reauth_required，什么都没写）。", fullSession()), s.createToken)
	huma.Register(api, op(http.MethodPost, "/api/auth/tokens/{token_id}/revoke", "吊销访问令牌",
		"只能吊销自己的（别人的、不存在的 404）。已经吊销的原样回答。", fullSession()), s.revokeToken)
	huma.Register(api, op(http.MethodGet, "/api/admin/users/{user_id}/tokens", "账号的访问令牌",
		"同「我的访问令牌」。账号不存在 404。", need("admin.users")), s.listUserTokens)
	huma.Register(api, op(http.MethodPost, "/api/admin/users/{user_id}/tokens/{token_id}/revoke", "吊销账号的访问令牌",
		"账号或令牌不存在（令牌不是这个账号的）404、权限比你多的账号 403 forbidden；都没有才要身份确认（403 reauth_required）。"+
			"已经吊销的原样回答。", need("admin.users")), s.revokeUserToken)
}

// tokenInfoView 是 token-info 的回答。
type tokenInfoView struct {
	ID              int64    `json:"id" doc:"令牌编号"`
	Name            string   `json:"name"`
	Prefix          string   `json:"prefix" doc:"arris_pat_ 加随机部分的前 8 位"`
	Scopes          []string `json:"scopes" doc:"声明的范围"`
	EffectiveScopes []string `json:"effective_scopes" doc:"此刻实际有效的范围（含被包含的，按本人此刻的权限）"`
	CreatedAt       int64    `json:"created_at"`
	ExpiresAt       int64    `json:"expires_at"`
	UserID          int64    `json:"user_id"`
	Username        string   `json:"username"`
	DisplayName     string   `json:"display_name" doc:"令牌主人现在的显示名"`
	ServerVersion   string   `json:"server_version"`
	ServerTime      int64    `json:"server_time" doc:"服务端此刻（Unix 秒）"`
}

func (s *Server) tokenInfo(ctx context.Context, _ *struct{}) (*body[tokenInfoView], error) {
	info, err := s.deps.IAM.TokenInfo(ctx, principalOf(ctx))
	if err != nil {
		return nil, err
	}
	t := info.Token
	return respond(tokenInfoView{ID: t.ID, Name: t.Name, Prefix: t.Prefix, Scopes: t.Scopes, EffectiveScopes: t.EffectiveScopes,
		CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt, UserID: info.UserID, Username: info.Username, DisplayName: info.DisplayName,
		ServerVersion: s.deps.Version, ServerTime: s.now().Unix()}), nil
}

func (s *Server) listTokens(ctx context.Context, _ *struct{}) (*body[[]iam.TokenView], error) {
	list, err := s.deps.IAM.ListTokens(ctx, principalOf(ctx))
	if err != nil {
		return nil, err
	}
	return respond(list), nil
}

type createTokenInput struct {
	Body struct {
		Name          string   `json:"name" doc:"1–60 个字"`
		Scopes        []string `json:"scopes" maxItems:"8" doc:"uploads.read 查看提交、uploads.write 准备和提交上传（含 uploads.read）、income.read 查询流水；可以同时选几个"`
		ExpiresInDays int      `json:"expires_in_days,omitempty" doc:"有效期（天）：7、30、90；不带是 30"`
	}
}

// createdTokenBody 是新建令牌的回答：secret 是明文，只在这里出现一次。
type createdTokenBody struct {
	Token  iam.TokenView `json:"token"`
	Secret string        `json:"secret" doc:"令牌的明文（arris_pat_ 开头），只出现这一次"`
}

type createdTokenOut struct {
	// 接口的回答本来就一律 no-store（securityHeaders）；这里再写明：明文不能留在任何缓存里。
	CacheControl string `header:"Cache-Control"`
	Body         createdTokenBody
}

func (s *Server) createToken(ctx context.Context, in *createTokenInput) (*createdTokenOut, error) {
	created, err := s.deps.IAM.CreateToken(ctx, principalOf(ctx), iam.CreateTokenInput{Name: in.Body.Name, Scopes: in.Body.Scopes,
		ExpiresInDays: in.Body.ExpiresInDays})
	if err != nil {
		return nil, err
	}
	return &createdTokenOut{CacheControl: "no-store", Body: createdTokenBody{Token: created.Token, Secret: created.Secret}}, nil
}

type tokenIDInput struct {
	TokenID int64 `path:"token_id"`
}

func (s *Server) revokeToken(ctx context.Context, in *tokenIDInput) (*body[*iam.TokenView], error) {
	v, err := s.deps.IAM.RevokeToken(ctx, principalOf(ctx), in.TokenID)
	if err != nil {
		return nil, err
	}
	return respond(v), nil
}

func (s *Server) listUserTokens(ctx context.Context, in *userIDInput) (*body[[]iam.TokenView], error) {
	list, err := s.deps.IAM.ListUserTokens(ctx, principalOf(ctx), in.UserID)
	if err != nil {
		return nil, err
	}
	return respond(list), nil
}

type userTokenInput struct {
	UserID  int64 `path:"user_id"`
	TokenID int64 `path:"token_id"`
}

func (s *Server) revokeUserToken(ctx context.Context, in *userTokenInput) (*body[*iam.TokenView], error) {
	v, err := s.deps.IAM.RevokeUserToken(ctx, principalOf(ctx), in.UserID, in.TokenID)
	if err != nil {
		return nil, err
	}
	return respond(v), nil
}
