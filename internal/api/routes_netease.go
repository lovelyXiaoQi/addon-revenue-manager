package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/accounts"
	"arris/internal/apperr"
	"arris/internal/netease"
)

// 接口组「网易账号」：平台托管的网易开发者账号。列表、新建、修改（名称、排序、启用停用），以及登录：
// 邮箱密码登录（可选保存密码）、用保存的密码重新登录、提交安全验证、导入 Cookie、清除凭据、检查登录状态、安全验证页。
// 全部要 settings.netease（特权节点，要双因素身份认证）。没有删除：账号下挂着组件和历史流水，只能停用。
//
// 替换、清除凭据的操作（邮箱密码登录、重新登录、提交安全验证、导入 Cookie、清除凭据）另外要身份确认（同 iam 里
// 高危的管理操作）：偷到的会话不能把托管的网易账号换成别人的、也不能清掉。检查在第一次访问网易、任何写入之前：
// 没确认时回答 403 reauth_required，什么都还没做（没找网易、没写库、挑战没作废），前端确认之后原样重发是安全的。
// 提交安全验证在登录那一步确认过之后 10 分钟内正常不会再被要求；恰好被要求时挑战还在，重发同一个挑战编号不会
// 向网易重复提交。新建、修改、检查登录状态、取安全验证页不要身份确认。
//
// 响应里只有账号管理器给的安全视图（脱敏邮箱、是否保存了密码、状态、昵称、时间、最近的错误），任何情况下都没有
// 密码、Cookie、完整邮箱；请求里的密码、Cookie、安全验证的答案不进日志、审计和错误信息。
//
// 登录（邮箱密码、重新登录、提交安全验证）有两种结果：已经登录好（result = logged_in，带账号的最新状态），或者网易
// 要人工完成安全验证（result = captcha_required，带挑战）。安全验证：前端把
// GET /api/netease/challenges/{id}/frame 放进 sandbox="allow-scripts" 的 iframe，那一页用 postMessage 把
// 结果交回父页面（{source: 'netease-captcha', type: 'ready' | 'validate' | 'failed' | 'error' | 'expired', validate?}），
// 拿到 validate 就 POST /api/netease/challenges/{id}。挑战只放在内存里、5 分钟过期，只有发起它的人能取安全验证页、
// 能提交；不存在、过期、不是自己的，回答都一样：提交是同一个 404 netease_challenge_expired，安全验证页是同一页
// 404 的"安全验证已过期"（type: 'expired'）。
//
// 审计由这一层写（internal/accounts 不写），对象是账号名称，详情都带 account_id。动作名：
//
//   - settings.netease_account_saved / settings.netease_account_rejected：邮箱密码登录成功 / 被网易拒绝；
//   - settings.netease_login / settings.netease_login_failed：用保存的密码重新登录成功 / 被网易拒绝；
//   - 提交安全验证按挑战是由哪种登录发起的，记上面对应的一对；要人工验证的那一步不记（登录还没完成）；
//   - settings.netease_cookie_updated、settings.netease_account_cleared：导入 Cookie、清除凭据；
//   - settings.netease_account_created、settings.netease_account_updated、settings.netease_checked：
//     新建、修改、检查登录状态；
//   - settings.netease_same_account_confirmed：邮箱密码登录、导入 Cookie 时人明确确认新凭据和原来的是同一个网易账号
//     （same_account），并且它起了作用（凭这个确认放行、新凭据已经存下；见 accounts.SwapReport）时记——登录要过安全验证的，
//     在回答安全验证、登录完成时记；没起作用的不记。详情带 account_id、途径（via：login / cookie）和接受的网易身份（user_id，
//     网易这次没给编号时为空字符串）。
//
// 换凭据（邮箱密码登录、导入 Cookie）：账号已有作品而网易身份还没记下的（0003 之前建的账号升级上来），先用原来的会话
// 记下身份、新凭据要和它一样；原来的会话核对不了时回答 409 netease_identity_unverified，什么都没改，要人确认是同一个
// 网易账号之后带 same_account: true 重发（accounts.SwapOptions）。
//
// 网易拒绝登录时详情带网易的说明（error）和代号（ret，不是网易回的为 0）。别的失败（参数不对、账号不存在……）
// 什么都没做成，不记。
const groupNetease = "网易账号"

const (
	actionNeteaseCreated     = "settings.netease_account_created"
	actionNeteaseUpdated     = "settings.netease_account_updated"
	actionNeteaseSaved       = "settings.netease_account_saved"
	actionNeteaseRejected    = "settings.netease_account_rejected"
	actionNeteaseLogin       = "settings.netease_login"
	actionNeteaseLoginFailed = "settings.netease_login_failed"
	actionNeteaseCookie      = "settings.netease_cookie_updated"
	actionNeteaseCleared     = "settings.netease_account_cleared"
	actionNeteaseChecked     = "settings.netease_checked"
	actionNeteaseSameAccount = "settings.netease_same_account_confirmed"
)

func (s *Server) routesNetease(api huma.API) {
	manage := need("settings.netease")
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/netease/accounts", Summary: "网易账号列表", Tags: []string{groupNetease},
		Description: "全部账号（含停用的），按排序号、id。",
	}, manage), s.listNeteaseAccounts)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/netease/accounts", Summary: "新建网易账号", Tags: []string{groupNetease},
		Description: "新建一个还没有凭据的账号（状态 none、启用），之后用邮箱密码登录或导入 Cookie。",
	}, manage), s.createNeteaseAccount)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPatch, Path: "/api/netease/accounts/{account_id}", Summary: "修改网易账号", Tags: []string{groupNetease},
		Description: "只改带了的字段。停用的账号不再拉取流水、不再保活，凭据保留；没有删除。",
	}, manage), s.updateNeteaseAccount)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/netease/accounts/{account_id}/login", Summary: "邮箱密码登录", Tags: []string{groupNetease},
		Description: "要身份确认（没确认：403 reauth_required，没去找网易）。可能要十几秒。网易拒绝时 400 netease_login_failed，" +
			"原来能用的凭据不变；要人工完成安全验证时返回挑战。409 netease_identity_mismatch：网易身份不是这个账号记下的那一个（或网易没回用户编号），新凭据没有保存。" +
			"409 netease_identity_unverified：这个账号已有作品、网易身份还没记下，原来的会话核对不了身份，新凭据没有保存；人确认是同一个网易账号后，请求体带 same_account: true 重发（记审计 settings.netease_same_account_confirmed）。",
	}, manage), s.loginNetease)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/netease/accounts/{account_id}/relogin", Summary: "用保存的密码重新登录",
		Tags: []string{groupNetease},
		Description: "要身份确认（没确认：403 reauth_required，没去找网易）。不受自动重新登录冷却期的限制。" +
			"没保存密码时 400 netease_no_password（没去找网易）；" +
			"网易拒绝时 400 netease_login_failed。409 netease_identity_mismatch：网易身份不是这个账号记下的那一个（或网易没回用户编号），新凭据没有保存。",
	}, manage), s.reloginNetease)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/netease/challenges/{challenge_id}", Summary: "提交安全验证", Tags: []string{groupNetease},
		Description: "交上易盾给的 validate，接着那次登录。可能登录好，也可能还要再过一道（新的挑战）。每个挑战只能提交一次。" +
			"要身份确认；没确认时 403 reauth_required，挑战不作废、没交给网易，确认后用同一个挑战编号重发。409 netease_identity_mismatch：网易身份不是这个账号记下的那一个（或网易没回用户编号），新凭据没有保存。",
	}, manage), s.answerNeteaseChallenge)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/netease/challenges/{challenge_id}/frame", Summary: "安全验证页", Tags: []string{groupNetease},
		Description: "一整页 HTML，放进 sandbox=\"allow-scripts\" 的 iframe。带它自己的内容安全策略，允许被本站页面嵌入，不缓存。" +
			"挑战不存在、已过期、不是自己的，回答一模一样：404 和一页很小的 HTML（同样的安全头，策略更紧），" +
			"它用 postMessage 告诉父页面 {source: 'netease-captcha', type: 'expired'}。",
	}, manage), s.neteaseChallengeFrame)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPut, Path: "/api/netease/accounts/{account_id}/cookie", Summary: "导入 Cookie", Tags: []string{groupNetease},
		Description: "要身份确认（没确认：403 reauth_required，没去找网易）。先向网易确认这个 Cookie 有效，有效才保存（保存的邮箱和密码不动）。409 netease_identity_mismatch：网易身份不是这个账号记下的那一个（或网易没回用户编号），新凭据没有保存。" +
			"409 netease_identity_unverified：这个账号已有作品、网易身份还没记下，原来的会话核对不了身份，新凭据没有保存；人确认是同一个网易账号后，请求体带 same_account: true 重发（记审计 settings.netease_same_account_confirmed）。",
	}, manage), s.importNeteaseCookie)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodDelete, Path: "/api/netease/accounts/{account_id}/credentials", Summary: "清除凭据",
		Tags: []string{groupNetease},
		Description: "要身份确认（没确认：403 reauth_required，什么都不清）。清除邮箱、密码和会话，状态回到 none；" +
			"这个账号等安全验证的登录一并作废。昵称和历史时间保留。",
	}, manage), s.clearNeteaseCredentials)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/netease/accounts/{account_id}/check", Summary: "检查登录状态", Tags: []string{groupNetease},
		Description: "向网易确认会话是否有效（顺带更新昵称）。结果看返回的 session_state 和 last_error；" +
			"失效了、保存了密码、又不在自动重新登录的冷却期内时，会自动重新登录一次。网易身份和这个账号记下的不一样时，session_state 为 error、" +
			"last_error 写明。",
	}, manage), s.checkNetease)
}

// neteaseAccountView 是网易账号的安全视图（web/src/types/system.ts 的 NeteaseAccount，没有 session_expires_at）。
type neteaseAccountView struct {
	ID            int64  `json:"id"`
	Label         string `json:"label" doc:"平台里显示的名字，如「账号 1」"`
	EmailMasked   string `json:"email_masked" doc:"脱敏的登录邮箱，如 mo***@example.net；没用邮箱密码登录过（只导入了 Cookie）时为空字符串"`
	HasPassword   bool   `json:"has_password" doc:"保存了密码：会话失效后能自动重新登录，也能用「重新登录」"`
	SessionState  string `json:"session_state" enum:"none,ok,expired,error" doc:"none 没有凭据、ok 会话正常、expired 登录已失效、error 最近一次检查出错"`
	Nickname      string `json:"nickname" doc:"开发者平台上的昵称（最近一次取到的）"`
	LastLoginAt   *int64 `json:"last_login_at" doc:"上次登录或导入 Cookie 的时间"`
	LastOKAt      *int64 `json:"last_ok_at" doc:"上次确认会话有效的时间"`
	LastError     string `json:"last_error" doc:"账号层面最近一次失败的原因；之后成功了会清空"`
	LastErrorCode string `json:"last_error_code" doc:"last_error 的代号（同接口出错时的 code），界面按它分支：netease_unavailable 会话失效、没法自动恢复（没保存密码、在重新登录的冷却期里、自动重新登录没登上而认不出原因、保存的会话解不开）；netease_login_failed 网易拒绝了登录；netease_identity_mismatch 网易身份不是这个账号记下的那一个；netease_credentials_unreadable 保存的密码解不开；netease_error 检查时网易出错、连不上。没有错误、这个错误没有代号（平台的程序错误）、或者是升级之前记下的错误时为空字符串"`
	LastErrorAt   *int64 `json:"last_error_at"`
	IsActive      bool   `json:"is_active" doc:"false = 停用：不拉流水、不保活"`
	SortOrder     int64  `json:"sort_order"`
	// IdentityBlocked：发现过另一个网易身份，还没用记下的身份核对成功。
	IdentityBlocked bool `json:"identity_blocked" doc:"发现过另一个网易身份、还没用记下的身份核对成功：刷新作品列表、拉流水一律拒绝（409 netease_identity_mismatch），用原来那个网易账号重新登录或导入它的 Cookie 后恢复"`
	// ComponentCount 是这个账号下的组件个数（组件列表里属于它的，含作品已从网易列表里消失的）。
	ComponentCount int `json:"component_count" doc:"这个账号下的组件个数（含作品已从网易作品列表里消失的）"`
	// UncertainCreatesOpen：b94。
	UncertainCreatesOpen int `json:"uncertain_creates_open" doc:"这个账号名下没了结的新建的条数（只查库）：不为 0 时去 GET /api/netease/accounts/{id}/uncertain-creates 看（那个会读网易）"`
}

// toNeteaseAccountView 转换安全视图；components 是 catalog.ComponentCounts 取来的组件个数。
func toNeteaseAccountView(a accounts.Account, components map[int64]int) neteaseAccountView {
	return neteaseAccountView{
		ID: a.ID, Label: a.Label, EmailMasked: a.EmailMasked, HasPassword: a.HasPassword, SessionState: a.SessionState,
		Nickname: a.Nickname, LastLoginAt: a.LastLoginAt, LastOKAt: a.LastOKAt, LastError: a.LastError,
		LastErrorCode: a.LastErrorCode, LastErrorAt: a.LastErrorAt, IsActive: a.IsActive, SortOrder: a.SortOrder, IdentityBlocked: a.IdentityBlocked,
		ComponentCount: components[a.ID],
	}
}

// neteaseAccountView 是一个账号的安全视图（带组件个数，多一次查询）。
func (s *Server) neteaseAccountView(ctx context.Context, a accounts.Account) (neteaseAccountView, error) {
	counts, err := s.deps.Catalog.ComponentCounts(ctx)
	if err != nil {
		return neteaseAccountView{}, err
	}
	v := toNeteaseAccountView(a, counts)
	if s.deps.Submissions != nil {
		open, err := s.deps.Submissions.OpenCreateCounts(ctx)
		if err != nil {
			return neteaseAccountView{}, err
		}
		v.UncertainCreatesOpen = open[a.ID]
	}
	return v, nil
}

// neteaseAccountBody 是只返回一个账号的接口的响应。
func (s *Server) neteaseAccountBody(ctx context.Context, a *accounts.Account) (*body[neteaseAccountView], error) {
	v, err := s.neteaseAccountView(ctx, *a)
	if err != nil {
		return nil, err
	}
	return respond(v), nil
}

// neteaseChallengeView 是登录途中网易要人工完成的一道安全验证。
type neteaseChallengeView struct {
	ID        string `json:"id" doc:"取安全验证页、提交时带上"`
	Kind      string `json:"kind" enum:"slide,click,smart" doc:"滑块、点选、无感（无感的也要打开安全验证页，它会自己弹出来）"`
	CaptchaID string `json:"captcha_id" doc:"易盾安全验证的 id（32 位小写十六进制）"`
	ExpiresAt int64  `json:"expires_at" doc:"过期时间（Unix 秒）；过了要重新发起登录"`
	ExpiresIn int64  `json:"expires_in" doc:"还剩多少秒过期（按服务器回答时的时钟算，最少 0）；界面倒计时用它，不受本机时钟不准的影响"`
}

// neteaseLoginView 是登录类操作的结果：result 决定有 account 还是 challenge，另一个不出现。
type neteaseLoginView struct {
	Result    string                `json:"result" enum:"logged_in,captcha_required"`
	Account   *neteaseAccountView   `json:"account,omitempty" doc:"result 为 logged_in 时：登录后账号的最新状态"`
	Challenge *neteaseChallengeView `json:"challenge,omitempty" doc:"result 为 captcha_required 时：要人工完成的安全验证"`
}

func (s *Server) listNeteaseAccounts(ctx context.Context, _ *struct{}) (*body[[]neteaseAccountView], error) {
	list, err := s.deps.Accounts.List(ctx)
	if err != nil {
		return nil, err
	}
	counts, err := s.deps.Catalog.ComponentCounts(ctx)
	if err != nil {
		return nil, err
	}
	open := map[int64]int{}
	if s.deps.Submissions != nil {
		if open, err = s.deps.Submissions.OpenCreateCounts(ctx); err != nil {
			return nil, err
		}
	}
	out := make([]neteaseAccountView, 0, len(list))
	for _, a := range list {
		v := toNeteaseAccountView(a, counts)
		v.UncertainCreatesOpen = open[a.ID]
		out = append(out, v)
	}
	return respond(out), nil
}

type createNeteaseAccountInput struct {
	Body struct {
		Label     string `json:"label" doc:"1–32 个字符、一行，不能和已有的重名"`
		SortOrder int64  `json:"sort_order,omitempty" doc:"排序号，小的在前；不传是 0"`
	}
}

func (s *Server) createNeteaseAccount(ctx context.Context, in *createNeteaseAccountInput) (*body[neteaseAccountView], error) {
	a, err := s.deps.Accounts.Create(ctx, in.Body.Label, in.Body.SortOrder)
	if err != nil {
		return nil, err
	}
	if err := s.record(ctx, principalOf(ctx), actionNeteaseCreated, a.Label,
		map[string]any{"account_id": a.ID, "sort_order": a.SortOrder}); err != nil {
		return nil, err
	}
	return s.neteaseAccountBody(ctx, a)
}

type neteaseAccountIDInput struct {
	AccountID int64 `path:"account_id"`
}

type updateNeteaseAccountInput struct {
	AccountID int64 `path:"account_id"`
	Body      struct {
		Label     *string `json:"label,omitempty" nullable:"true" doc:"新名称；不传或 null 是不改"`
		SortOrder *int64  `json:"sort_order,omitempty" nullable:"true" doc:"排序号；不传或 null 是不改"`
		IsActive  *bool   `json:"is_active,omitempty" nullable:"true" doc:"false 停用、true 启用；不传或 null 是不改"`
	}
}

// updateNeteaseAccount 的审计对象是改名前的名字（同成员），详情是带了的字段和它们的新值。
func (s *Server) updateNeteaseAccount(ctx context.Context, in *updateNeteaseAccountInput) (*body[neteaseAccountView], error) {
	before, err := s.deps.Accounts.Get(ctx, in.AccountID)
	if err != nil {
		return nil, err
	}
	a, err := s.deps.Accounts.Update(ctx, in.AccountID, accounts.AccountPatch{
		Label: in.Body.Label, SortOrder: in.Body.SortOrder, IsActive: in.Body.IsActive,
	})
	if err != nil {
		return nil, err
	}
	// 只记真的变了的字段；什么都没变就不写审计（以前带了就记）。
	detail := map[string]any{"account_id": a.ID}
	if in.Body.Label != nil && a.Label != before.Label {
		detail["label"] = a.Label
	}
	if in.Body.SortOrder != nil && a.SortOrder != before.SortOrder {
		detail["sort_order"] = a.SortOrder
	}
	if in.Body.IsActive != nil && a.IsActive != before.IsActive {
		detail["is_active"] = a.IsActive
	}
	if len(detail) > 1 {
		if err := s.record(ctx, principalOf(ctx), actionNeteaseUpdated, before.Label, detail); err != nil {
			return nil, err
		}
	}
	return s.neteaseAccountBody(ctx, a)
}

type neteaseLoginInput struct {
	AccountID int64 `path:"account_id"`
	Body      struct {
		Email        string `json:"email" doc:"网易账号（邮箱），3–100 个字符、一行"`
		Password     string `json:"password" doc:"网易账号的密码，1–128 个字符。不会出现在任何响应、日志和审计里"`
		SavePassword bool   `json:"save_password,omitempty" doc:"true：加密保存密码，会话失效后能自动重新登录；false（默认）：不保存，并清掉原来保存的密码"`
		SameAccount  bool   `json:"same_account,omitempty" doc:"true：人确认这次登录的和原来的是同一个网易账号。只在回答过 409 netease_identity_unverified 之后由人勾选再重发；原来的会话核对得了身份时不起作用。起了作用（登录完成、可能在回答安全验证之后）时记审计 settings.netease_same_account_confirmed，带接受的网易身份"`
	}
}

func (s *Server) loginNetease(ctx context.Context, in *neteaseLoginInput) (*body[neteaseLoginView], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	p := principalOf(ctx)
	var rep accounts.SwapReport
	ch, err := s.deps.Accounts.LoginWith(accounts.WithSwapReport(ctx, &rep), in.AccountID, in.Body.Email, in.Body.Password,
		in.Body.SavePassword, p.UserID, accounts.SwapOptions{SameAccount: in.Body.SameAccount})
	if err := s.recordSameAccount(ctx, rep, "login"); err != nil {
		return nil, err
	}
	return s.loginOutcome(ctx, loginAttempt{accountID: in.AccountID, done: actionNeteaseSaved, refused: actionNeteaseRejected}, ch, err)
}

// recordSameAccount 在 same_account 起了作用（rep.Used：凭人的确认放行、新凭据已经存下，见 accounts.SwapReport）时记一行
// 审计，详情带接受的网易身份（user_id；网易这次没给编号时为空字符串）；没起作用的什么都不记。写不成时回答 500：凭据已经
// 换了，不能悄悄少一行审计。
func (s *Server) recordSameAccount(ctx context.Context, rep accounts.SwapReport, via string) error {
	if !rep.Used {
		return nil
	}
	a, err := s.deps.Accounts.Get(context.WithoutCancel(ctx), rep.AccountID)
	if err != nil {
		return err
	}
	return s.record(ctx, principalOf(ctx), actionNeteaseSameAccount, a.Label,
		map[string]any{"account_id": rep.AccountID, "via": via, "user_id": rep.UserID})
}

func (s *Server) reloginNetease(ctx context.Context, in *neteaseAccountIDInput) (*body[neteaseLoginView], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	ch, err := s.deps.Accounts.Relogin(ctx, in.AccountID, principalOf(ctx).UserID)
	return s.loginOutcome(ctx, loginAttempt{accountID: in.AccountID, done: actionNeteaseLogin, refused: actionNeteaseLoginFailed}, ch, err)
}

type answerChallengeInput struct {
	ChallengeID string `path:"challenge_id" maxLength:"64"`
	Body        struct {
		Validate string `json:"validate" minLength:"1" maxLength:"4096" doc:"易盾给的 validate：安全验证页 postMessage 送来的 {type: 'validate', validate} 里的那个值"`
	}
}

func (s *Server) answerNeteaseChallenge(ctx context.Context, in *answerChallengeInput) (*body[neteaseLoginView], error) {
	p := principalOf(ctx)
	// 先看挑战是谁的、在登录哪个账号、由哪种登录发起（审计用）；不是自己的和不存在的回答一样。
	ch, ok := s.deps.Accounts.LookupChallenge(in.ChallengeID, p.UserID)
	if !ok {
		return nil, errChallengeExpired()
	}
	// 身份确认在挑战交给账号管理器之前（LookupChallenge 不作废挑战）：被要求确认时挑战还在、网易那边什么都没收到，
	// 确认之后用同一个挑战编号重发即可。
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	attempt := loginAttempt{accountID: ch.AccountID, captcha: ch.Kind, done: actionNeteaseSaved, refused: actionNeteaseRejected}
	if ch.Origin == accounts.ChallengeRelogin {
		attempt.done, attempt.refused = actionNeteaseLogin, actionNeteaseLoginFailed
	}
	var rep accounts.SwapReport
	next, err := s.deps.Accounts.AnswerChallenge(accounts.WithSwapReport(ctx, &rep), in.ChallengeID, in.Body.Validate, p.UserID)
	if err := s.recordSameAccount(ctx, rep, "login"); err != nil {
		return nil, err
	}
	return s.loginOutcome(ctx, attempt, next, err)
}

// loginAttempt 是一次登录类操作在审计里的样子。
type loginAttempt struct {
	accountID     int64
	done, refused string // 登录好了、被网易拒绝时的审计动作
	captcha       string // 提交安全验证时：安全验证的种类
}

// loginOutcome 把登录类操作（Login、Relogin、AnswerChallenge）的结果写成响应，并写审计：
//
//   - 要人工完成安全验证：返回挑战，不记审计（登录还没完成）；
//   - 登录好了：记 done，返回账号的最新状态；
//   - 网易拒绝了（错误链里有 *accounts.LoginFailedError）：记 refused，详情带网易的说明和 ret，然后原样返回错误；
//   - 别的错误（参数不对、账号不存在、等验证期间凭据被改了、请求被取消……）：原样返回，不记审计。
//
// 登录好了却没写成审计（数据库出错）时回答 500：登录已经生效，可不能悄悄少一行审计。网易拒绝了却没写成审计时
// 仍然回答网易的拒绝（什么都没改），写不成的原因记进日志。
func (s *Server) loginOutcome(ctx context.Context, at loginAttempt, ch *accounts.Challenge, err error) (*body[neteaseLoginView], error) {
	p := principalOf(ctx)
	detail := map[string]any{"account_id": at.accountID}
	if at.captcha != "" {
		detail["captcha"] = at.captcha
	}
	var refused *accounts.LoginFailedError
	switch {
	case errors.As(err, &refused):
		detail["error"], detail["ret"] = refused.Error(), refused.Ret
		a, gerr := s.deps.Accounts.Get(context.WithoutCancel(ctx), at.accountID)
		if gerr == nil {
			gerr = s.record(ctx, p, at.refused, a.Label, detail)
		}
		if gerr != nil {
			stateOf(ctx).fail(fmt.Errorf("记录被网易拒绝的登录: %w", gerr))
		}
		return nil, err
	case err != nil:
		return nil, err
	case ch != nil:
		return respond(neteaseLoginView{Result: "captcha_required", Challenge: &neteaseChallengeView{
			ID: ch.ID, Kind: ch.Kind, CaptchaID: ch.CaptchaID, ExpiresAt: ch.ExpiresAt, ExpiresIn: max(ch.ExpiresAt-s.now().Unix(), 0),
		}}), nil
	}
	a, err := s.deps.Accounts.Get(context.WithoutCancel(ctx), at.accountID)
	if err != nil {
		return nil, err
	}
	if at.done == actionNeteaseSaved {
		detail["email"], detail["save_password"] = a.EmailMasked, a.HasPassword
	}
	if err := s.record(ctx, p, at.done, a.Label, detail); err != nil {
		return nil, err
	}
	v, err := s.neteaseAccountView(context.WithoutCancel(ctx), *a)
	if err != nil {
		return nil, err
	}
	return respond(neteaseLoginView{Result: "logged_in", Account: &v}), nil
}

// errChallengeExpired 与账号管理器回答"挑战不存在、已过期、不是你的"时一字不差（代号 netease_challenge_expired），
// 这样靠回答的不同试探不出别人的挑战。
func errChallengeExpired() error {
	return apperr.New(http.StatusNotFound, "netease_challenge_expired", "安全验证已过期")
}

type challengeIDInput struct {
	ChallengeID string `path:"challenge_id" maxLength:"64"`
}

// captchaFrameOut 是安全验证页的响应：一整页 HTML，带它自己的内容安全策略（替换全站默认的），允许同源页面嵌入。
// 挑战不在了的时候是 404 和 netease.CaptchaExpiredFrame 那一页。接口路径下的响应本来就一律不缓存。
type captchaFrameOut struct {
	Status       int
	ContentType  string `header:"Content-Type"`
	CSP          string `header:"Content-Security-Policy"`
	FrameOptions string `header:"X-Frame-Options"`
	Body         []byte
}

// neteaseChallengeFrame 返回显示易盾安全验证的那一页（netease.CaptchaFrame）。挑战不存在、已过期、不是自己的，
// 回答一模一样：404 和一页很小的"安全验证已过期"（netease.CaptchaExpiredFrame），它用 postMessage 告诉父页面
// {source: 'netease-captcha', type: 'expired'}——放在 iframe 里的页面拿不到 JSON 错误，只能这样通知。
func (s *Server) neteaseChallengeFrame(ctx context.Context, in *challengeIDInput) (*captchaFrameOut, error) {
	ch, ok := s.deps.Accounts.LookupChallenge(in.ChallengeID, principalOf(ctx).UserID)
	if !ok {
		page, csp := netease.CaptchaExpiredFrame()
		return &captchaFrameOut{Status: http.StatusNotFound, ContentType: "text/html; charset=utf-8", CSP: csp,
			FrameOptions: "SAMEORIGIN", Body: page}, nil
	}
	page, csp, err := netease.CaptchaFrame(ch.Kind, ch.CaptchaID)
	if err != nil {
		// 挑战里的种类和 id 是网易给的；格式不对多半是网易改了接口，这一页打不开，只能请人改用导入 Cookie。
		return nil, apperr.New(http.StatusBadGateway, "netease_error", "网易给的安全验证配置无法识别")
	}
	return &captchaFrameOut{Status: http.StatusOK, ContentType: "text/html; charset=utf-8", CSP: csp, FrameOptions: "SAMEORIGIN",
		Body: page}, nil
}

type importCookieInput struct {
	AccountID int64 `path:"account_id"`
	Body      struct {
		Cookie      string `json:"cookie" maxLength:"65536" doc:"从浏览器复制的 Cookie：请求头 Cookie 的值、带 Cookie: 前缀的一行、多行 Set-Cookie，或只有 NTES_SESS 的值。不会出现在任何响应、日志和审计里"`
		SameAccount bool   `json:"same_account,omitempty" doc:"true：人确认这个 Cookie 和原来的是同一个网易账号。只在回答过 409 netease_identity_unverified 之后由人勾选再重发；原来的会话核对得了身份时不起作用。起了作用时记审计 settings.netease_same_account_confirmed，带接受的网易身份"`
	}
}

func (s *Server) importNeteaseCookie(ctx context.Context, in *importCookieInput) (*body[neteaseAccountView], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	var rep accounts.SwapReport
	a, err := s.deps.Accounts.ImportCookieWith(accounts.WithSwapReport(ctx, &rep), in.AccountID, in.Body.Cookie,
		accounts.SwapOptions{SameAccount: in.Body.SameAccount})
	if err != nil {
		return nil, err
	}
	if err := s.recordSameAccount(ctx, rep, "cookie"); err != nil {
		return nil, err
	}
	if err := s.record(ctx, principalOf(ctx), actionNeteaseCookie, a.Label, map[string]any{"account_id": a.ID}); err != nil {
		return nil, err
	}
	return s.neteaseAccountBody(ctx, a)
}

// clearNeteaseCredentials：本来就没有凭据（没有邮箱、密码、会话）时什么都不变，不写审计。
func (s *Server) clearNeteaseCredentials(ctx context.Context, in *neteaseAccountIDInput) (*body[neteaseAccountView], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	before, err := s.deps.Accounts.Get(ctx, in.AccountID)
	if err != nil {
		return nil, err
	}
	a, err := s.deps.Accounts.ClearCredentials(ctx, in.AccountID)
	if err != nil {
		return nil, err
	}
	had := before.EmailMasked != "" || before.HasPassword || before.SessionState != accounts.StateNone
	if had {
		if err := s.record(ctx, principalOf(ctx), actionNeteaseCleared, a.Label, map[string]any{"account_id": a.ID}); err != nil {
			return nil, err
		}
	}
	return s.neteaseAccountBody(ctx, a)
}

// checkNetease 的审计详情是检查后的状态，不正常时带原因。
func (s *Server) checkNetease(ctx context.Context, in *neteaseAccountIDInput) (*body[neteaseAccountView], error) {
	a, err := s.deps.Accounts.Check(ctx, in.AccountID)
	if err != nil {
		return nil, err
	}
	detail := map[string]any{"account_id": a.ID, "session_state": a.SessionState}
	if a.SessionState != accounts.StateOK && a.LastError != "" {
		detail["error"] = a.LastError
	}
	if err := s.record(ctx, principalOf(ctx), actionNeteaseChecked, a.Label, detail); err != nil {
		return nil, err
	}
	return s.neteaseAccountBody(ctx, a)
}
