package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/apperr"
	"arris/internal/qqai"
)

// 通知设置里 QQ 机器人的模糊指令识别（接口组「通知」，业务在 internal/qqai）：管理员填一个 OpenAI 兼容的模型服务，字典认不出来的
// 说法交给模型识别成"哪条指令加什么参数"，之后照字典指令同一条路校验权限、执行、用平台的模板回复。全部要 settings.notify
// 和完整会话。
//
// 保存配置、测试连接要身份确认（测试会把密钥发出去、会产生费用），检查在任何写入、解析地址、连接之前：没确认时 403
// reauth_required，库里什么都没变、没有出网。回答里没有 API 密钥（只说设没设）、没有上游的原文（只有本地的代号）。
// 审计由 internal/qqai 在同一个事务里写（settings.notify_qq_ai_updated、_enabled、_disabled、_key_replaced、_key_cleared、_tested）。

// QQAIService 是模糊指令识别（*qqai.Service）的方法。
type QQAIService interface {
	Status(ctx context.Context) (*qqai.Status, error)
	Save(ctx context.Context, in qqai.Input, actor qqai.Actor) error
	Test(ctx context.Context, expectedRevision int64, actor qqai.Actor) (*qqai.TestResult, error)
}

var _ QQAIService = (*qqai.Service)(nil)

func (s *Server) routesNotifyQQAI(api huma.API) {
	manage := need("settings.notify")
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/notify/qq/ai", Summary: "模糊指令识别", Tags: []string{groupNotify},
		Description: "配置（不含 API 密钥，只说设没设）、版本号、最近一次测试连接、此刻的运行状态、这次运行以来的计数（只在内存里，" +
			"服务重启从零数起）。没保存过时 configured 为 false、revision 为 0，其余是默认值。",
	}, manage), s.getQQAI)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPut, Path: "/api/notify/qq/ai", Summary: "保存模糊指令识别", Tags: []string{groupNotify},
		Description: "带 expected_revision（看到的 revision；没保存过时 0）。其余字段不传或 null 是不改（第一次保存时默认停用、default、" +
			"max_tokens、96、4）。单纯保存不出网。改了服务地址、密钥、模型、思考模式、输出上限、超时要重新测试连接：原来启用着的自动停用；" +
			"同一个请求里要启用的回 409 qq_ai_untested。启用要地址、密钥、模型都在，并且当前这份配置有一次测试连接通过。" +
			"api_key 只写，和 clear_api_key 互斥；改了服务地址而原来有密钥时必须二选一（旧密钥不跟着去新地址）。什么都没变时不写审计。" +
			"回答同 GET。要身份确认。错误：403 reauth_required；409 qq_ai_revision_conflict（版本号对不上，什么都没改）、" +
			"qq_ai_untested、qq_ai_incomplete；400 bad_base_url、bad_model、bad_api_key、bad_thinking、bad_token_param、" +
			"bad_max_tokens、bad_timeout、qq_ai_key_required。",
	}, manage), s.saveQQAI)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/notify/qq/ai/test", Summary: "测试模糊指令识别", Tags: []string{groupNotify},
		Description: "用保存着的配置做一次极小的合成补全（同运行时的系统提示、请求、校验和出站检查），必须得到预期的那条指令。" +
			"实际执行了的测试一律 200：ok 为 true 时这份配置可以启用，运行时的暂停、冷却、熔断清掉；失败时 code 是本地的代号" +
			"（不是上游的原文）。可以测停用着的配置；不发 QQ 消息。同一个管理员 10 分钟最多 3 次。要身份确认。错误：403 reauth_required；" +
			"409 qq_ai_revision_conflict、qq_ai_incomplete（地址、密钥、模型没填）；429 qq_ai_test_limited（带 retry_after）。",
	}, manage), s.testQQAI)
}

// ───────────────────────── 状态 ─────────────────────────

// qqAIView 是模糊指令识别的配置和状态（qqai.Status）。时间都是 Unix 秒，没有时为 null。
type qqAIView struct {
	Configured     bool            `json:"configured" doc:"保存过"`
	Revision       int64           `json:"revision" doc:"配置的版本号；保存时带着它（expected_revision）。没保存过时 0"`
	Enabled        bool            `json:"enabled" doc:"启用（全局一个开关）"`
	BaseURL        string          `json:"base_url" doc:"规整后的基础地址（https、公网域名、443，末尾没有 /）；调用时附加 /chat/completions。没填时为空字符串"`
	Model          string          `json:"model" doc:"模型 ID，原样；没填时为空字符串"`
	Thinking       string          `json:"thinking" enum:"default,deepseek_disabled" doc:"思考模式：default 服务默认；deepseek_disabled DeepSeek · 停用思考"`
	TokenParam     string          `json:"token_param" enum:"max_tokens,max_completion_tokens" doc:"输出上限用的参数名"`
	MaxTokens      int             `json:"max_tokens" doc:"输出上限（token），64–256"`
	TimeoutSeconds int             `json:"timeout_seconds" doc:"单次调用的超时（秒），1–8"`
	HasAPIKey      bool            `json:"has_api_key" doc:"API 密钥设了、解得开、对得上现在的地址"`
	Tested         bool            `json:"tested" doc:"当前这份配置有一次测试连接通过（可以启用）"`
	UpdatedAt      *int64          `json:"updated_at" doc:"最近一次保存"`
	LastTest       *qqAITestView   `json:"last_test" doc:"最近一次测试连接；没测过时为 null"`
	Runtime        qqAIRuntimeView `json:"runtime"`
	Counts         qqAICountsView  `json:"counts"`
}

type qqAITestView struct {
	At             int64  `json:"at"`
	OK             bool   `json:"ok"`
	Code           string `json:"code" doc:"结果代号，见 POST /api/notify/qq/ai/test"`
	UpstreamStatus *int   `json:"upstream_status" doc:"上游的 HTTP 状态码；没拿到时为 null"`
	ElapsedMS      int64  `json:"elapsed_ms"`
	Revision       int64  `json:"revision" doc:"测的是哪个版本的配置"`
	Current        bool   `json:"current" doc:"测的就是现在这份配置（之后改过地址、密钥、模型、思考模式、输出上限、超时的为 false）"`
}

type qqAIRuntimeView struct {
	State string `json:"state" enum:"off,ok,paused,cooldown" doc:"off 不调用（停用、没配置齐、当前配置没测过）；ok 正常；paused 暂停（code 是原因：auth、forbidden、billing、model_not_found、endpoint_or_model、blocked_address、redirect、unsupported——上游回了流式），直到配置变了或者测试连接成功；cooldown 冷却到 until（code：rate_limited、overloaded、quota_or_rate_unknown 是 429，circuit 是连续超时、连不上、5xx 的熔断）"`
	Code  string `json:"code" doc:"paused、cooldown 的原因；别的状态为空字符串"`
	Since *int64 `json:"since" doc:"进入 paused、cooldown 的时间"`
	Until *int64 `json:"until" doc:"cooldown 到什么时候"`
	// LastFailure 是这份配置最近一次调用失败（运行时的调用，不含测试连接）。
	LastFailure   string `json:"last_failure" doc:"这份配置最近一次调用失败的代号；没有时为空字符串"`
	LastFailureAt *int64 `json:"last_failure_at"`
}

// qqAICountsView 是这次运行以来的计数（只在内存里）。calls = recognized + unrecognized + failed。
type qqAICountsView struct {
	Calls        int64 `json:"calls" doc:"真的发出去的调用"`
	Recognized   int64 `json:"recognized" doc:"认出了指令（之后照常校验权限、执行）"`
	Unrecognized int64 `json:"unrecognized" doc:"没认出（模型回 none、回答不合规则、序号不在清单里）"`
	Failed       int64 `json:"failed" doc:"调用失败（超时、连不上、上游报错、回复看不懂）"`
	Filtered     int64 `json:"filtered" doc:"本地先拦、没有调用的"`
	Unavailable  int64 `json:"unavailable" doc:"暂停、冷却、熔断、同时在途的调用占满而没有调用的"`
}

func unixPtr(t time.Time) *int64 {
	if t.IsZero() {
		return nil
	}
	v := t.Unix()
	return &v
}

func intOrNil(v int) *int {
	if v == 0 {
		return nil
	}
	return &v
}

func qqAIViewOf(st *qqai.Status) qqAIView {
	v := qqAIView{Configured: st.Configured, Revision: st.Revision, Enabled: st.Enabled, BaseURL: st.BaseURL, Model: st.Model,
		Thinking: st.Thinking, TokenParam: st.TokenParam, MaxTokens: st.MaxTokens, TimeoutSeconds: st.TimeoutSeconds,
		HasAPIKey: st.HasAPIKey, Tested: st.Tested, UpdatedAt: nonZero(st.UpdatedAt)}
	if t := st.LastTest; t != nil {
		v.LastTest = &qqAITestView{At: t.At, OK: t.OK, Code: t.Code, UpstreamStatus: intOrNil(t.UpstreamStatus), ElapsedMS: t.ElapsedMS,
			Revision: t.Revision, Current: t.Current}
	}
	r := st.Runtime
	v.Runtime = qqAIRuntimeView{State: r.State, Code: r.Code, Since: unixPtr(r.Since), Until: unixPtr(r.Until), LastFailure: r.LastFailure,
		LastFailureAt: unixPtr(r.LastFailureAt)}
	c := st.Counts
	v.Counts = qqAICountsView{Calls: c.Calls, Recognized: c.Recognized, Unrecognized: c.Unrecognized, Failed: c.Failed, Filtered: c.Filtered,
		Unavailable: c.Unavailable}
	return v
}

// qqAI 是装配好的模糊指令识别；没装配时（只有测试里会这样）503。
func (s *Server) qqAI() (QQAIService, error) {
	if s.deps.QQAI == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "qq_ai_unavailable", "模糊指令识别未装配")
	}
	return s.deps.QQAI, nil
}

func (s *Server) getQQAI(ctx context.Context, _ *struct{}) (*body[qqAIView], error) {
	ai, err := s.qqAI()
	if err != nil {
		return nil, err
	}
	st, err := ai.Status(ctx)
	if err != nil {
		return nil, err
	}
	return respond(qqAIViewOf(st)), nil
}

// qqAIActor 是发起请求的人（审计用）。
func qqAIActor(ctx context.Context) qqai.Actor {
	p := principalOf(ctx)
	return qqai.Actor{UserID: p.UserID, Username: p.Username, IP: p.Client.IP}
}

// ───────────────────────── 保存、测试 ─────────────────────────

type saveQQAIInput struct {
	Body struct {
		ExpectedRevision int64   `json:"expected_revision" minimum:"0" doc:"看到的 revision（没保存过时 0）；对不上回 409 qq_ai_revision_conflict"`
		Enabled          *bool   `json:"enabled,omitempty" nullable:"true" doc:"启用；不传或 null 是不改"`
		BaseURL          *string `json:"base_url,omitempty" nullable:"true" maxLength:"1024" doc:"基础地址，如 https://api.deepseek.com；https、公网域名、443，不带查询串、片段、用户名密码，不带 /chat/completions。最多 512 个字符"`
		Model            *string `json:"model,omitempty" nullable:"true" maxLength:"512" doc:"模型 ID：1–160 个字母、数字或 . _ - / :，原样保存"`
		Thinking         *string `json:"thinking,omitempty" nullable:"true" maxLength:"64" doc:"default 或 deepseek_disabled"`
		TokenParam       *string `json:"token_param,omitempty" nullable:"true" maxLength:"64" doc:"max_tokens 或 max_completion_tokens"`
		MaxTokens        *int    `json:"max_tokens,omitempty" nullable:"true" doc:"输出上限，64–256"`
		TimeoutSeconds   *int    `json:"timeout_seconds,omitempty" nullable:"true" doc:"超时（秒），1–8"`
		APIKey           *string `json:"api_key,omitempty" nullable:"true" maxLength:"4096" doc:"新的 API 密钥（只写）：1–2048 个可见 ASCII 字符。不会出现在任何响应、日志和审计里"`
		ClearAPIKey      bool    `json:"clear_api_key,omitempty" doc:"清掉 API 密钥（和 api_key 互斥）；清掉后不能启用"`
	}
}

func (s *Server) saveQQAI(ctx context.Context, in *saveQQAIInput) (*body[qqAIView], error) {
	ai, err := s.qqAI()
	if err != nil {
		return nil, err
	}
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	b := in.Body
	if err := ai.Save(ctx, qqai.Input{ExpectedRevision: b.ExpectedRevision, Enabled: b.Enabled, BaseURL: b.BaseURL, Model: b.Model,
		Thinking: b.Thinking, TokenParam: b.TokenParam, MaxTokens: b.MaxTokens, TimeoutSeconds: b.TimeoutSeconds, APIKey: b.APIKey,
		ClearAPIKey: b.ClearAPIKey}, qqAIActor(ctx)); err != nil {
		return nil, err
	}
	return s.getQQAI(ctx, nil)
}

type testQQAIInput struct {
	Body struct {
		ExpectedRevision int64 `json:"expected_revision" minimum:"0" doc:"要测的 revision（就是看到的那个）；对不上回 409 qq_ai_revision_conflict"`
	}
}

// qqAITestResultView 是一次实际执行了的测试连接。
type qqAITestResultView struct {
	OK             bool   `json:"ok"`
	Code           string `json:"code" enum:"ok,bad_config,blocked_address,redirect,dns,tls,unreachable,timeout,auth,forbidden,billing,model_not_found,endpoint_or_model,rate_limited,quota_or_rate_unknown,overloaded,unsupported,upstream_error,bad_response,truncated,invalid_intent,key_unreadable" doc:"ok 通过；bad_config 地址不合规则；blocked_address 域名解析到内网或本机地址，没有连；redirect 上游要求跳转，没有跟随；dns 解析不了域名；tls 证书或握手不对；unreachable 连不上；timeout 超时；auth 401 密钥不对；forbidden 403；billing 402 或已知的欠费码；model_not_found 已知的模型不存在码；endpoint_or_model 404 路径或模型不对；rate_limited 429 限频；quota_or_rate_unknown 429 分不清额度还是限频；overloaded 503 或已知的过载码；unsupported 400、413、422 或回了流式；upstream_error 别的 4xx、5xx；bad_response 回复看不懂（不是 JSON、太大、压缩了、不是一个 choice、正文不合规则、工具调用）；truncated 输出被截断（输出上限太小、思考占了预算）；invalid_intent 结构对、指令不对；key_unreadable 库里的密钥解不开（没有出网）"`
	UpstreamStatus *int   `json:"upstream_status" doc:"上游的 HTTP 状态码；没拿到时为 null"`
	ElapsedMS      int64  `json:"elapsed_ms"`
	Revision       int64  `json:"revision" doc:"测的是哪个版本的配置"`
}

func (s *Server) testQQAI(ctx context.Context, in *testQQAIInput) (*body[qqAITestResultView], error) {
	ai, err := s.qqAI()
	if err != nil {
		return nil, err
	}
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	res, err := ai.Test(ctx, in.Body.ExpectedRevision, qqAIActor(ctx))
	if err != nil {
		return nil, err
	}
	return respond(qqAITestResultView{OK: res.OK, Code: res.Code, UpstreamStatus: intOrNil(res.UpstreamStatus), ElapsedMS: res.ElapsedMS,
		Revision: res.Revision}), nil
}
