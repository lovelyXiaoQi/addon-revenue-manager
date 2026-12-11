package api

import (
	"context"
	"errors"

	"arris/internal/iam"
	"arris/internal/perm"
)

// requestState 是一次请求在中间件和接口之间传递的信息，由请求日志中间件创建、放进请求的 context，
// 后面各层往里填：来访端（identifyClient）、当前用户（requireLogin）、前端用的会话判断、内部错误。
type requestState struct {
	client       iam.Client
	deviceTokens []string // "已识别设备"Cookie 里的标记（identifyClient 拆出来，登录用）
	principal    *iam.Principal
	hasSession   bool            // 前端文件服务：请求带着有效会话
	response     *statusRecorder // 判断响应是否已经开始写（panic 恢复用）
	failure      error           // 服务器内部错误的真实原因：只写日志，不给客户端
	tokenReject  string          // 认个人访问令牌失败的原因（iam.TokenRejected.Reason）：只写日志，回答里不分原因
	// clientViaProxyOnly：直连方是受信代理，却没带来任何不属于受信代理的地址（client.IP 是代理自己的，见 resolveClient）。
	clientViaProxyOnly bool
	// tokenFailUntracked：认令牌失败了，但来访地址认不出来，没有按地址计数（只写日志）。
	tokenFailUntracked bool
}

type stateKey struct{}

// stateOf 取出请求状态。没经过请求日志中间件（只在单独测某个中间件时）返回一个不挂在任何地方的空状态。
func stateOf(ctx context.Context) *requestState {
	if st, ok := ctx.Value(stateKey{}).(*requestState); ok {
		return st
	}
	return &requestState{}
}

func (st *requestState) fail(err error) {
	st.failure = errors.Join(st.failure, err)
}

// principalOf 返回发起请求的已登录账号。除了声明为 public() 的接口，登录检查已经保证它不为 nil。
func principalOf(ctx context.Context) *iam.Principal {
	return stateOf(ctx).principal
}

// clientOf 返回发起请求的一端：按受信代理规则算出的来访 IP 和浏览器标识。
// 已登录的请求不必用它，principalOf(ctx).Client 是同一个值。
func clientOf(ctx context.Context) iam.Client {
	return stateOf(ctx).client
}

// dataScope 是当前用户在某个节点族（如 "payments.view"）上能看的数据。
//
//   - All 为真：能看所有成员的数据；
//   - 否则只能看 MemberID 这个成员的数据；MemberID 为 nil（账号没绑定成员）时什么都看不到。
//
// 只有 .own 的人看到的是"与自己成员身份相关"的数据，在服务端过滤。
type dataScope struct {
	All      bool
	MemberID *int64
}

// scopeOf 返回当前用户在节点族 base 上的数据范围。接口要先用 needScope(base) 保证至少有 .own。
func scopeOf(ctx context.Context, base string) dataScope {
	p := principalOf(ctx)
	if p == nil {
		return dataScope{}
	}
	switch p.Scope(base) {
	case perm.ScopeAll:
		return dataScope{All: true}
	case perm.ScopeOwn:
		return dataScope{MemberID: boundMember(p)}
	}
	return dataScope{}
}

// boundMember 是账号绑定的成员；没绑定、或者绑定的编号不是正数（手工改过的库里可能有编号 0 的成员）时为 nil。账本、打款、
// 年终结算的查询用成员编号 0 表示"不限成员"，指向 0 的绑定要是原样传下去，就成了看全部——所以一律当成没绑定。
func boundMember(p *iam.Principal) *int64 {
	if p == nil || p.MemberID == nil || *p.MemberID <= 0 {
		return nil
	}
	return p.MemberID
}

// Sees 判断能不能看某个成员的数据。
func (d dataScope) Sees(memberID int64) bool {
	return d.All || (d.MemberID != nil && *d.MemberID == memberID)
}
