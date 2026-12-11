package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/accounts"
	"arris/internal/netease"
)

// 接口组「网易账号」里的连网易的设置：出口（直连 / 经中转，见 netease.Egress）和同一个账号两次网易请求的最小间隔
// （accounts.Connection），以及分别经两条出口测一次连通和耗时。
//
//   - GET  /api/netease/connection：sync.manage 或 settings.netease；
//   - PUT  /api/netease/connection：settings.netease，要身份确认；改了记审计 settings.netease_connection_updated（详情只带改了的项，
//     各是 {from, to}；改成经中转时另带 relay），和设置在同一个事务里（accounts.Connection.Update）；
//   - POST /api/netease/connection/test：settings.netease，不要身份确认，每人每分钟 3 次。发出的请求不带任何凭据、不经账号的队列。
//
// 三个接口个人访问令牌都不能用（不在 tokenWhitelist 里）。

// 测出口：每人每分钟 3 次（桶 3 个，每 20 秒补 1 个）；每条出口最多等 10 秒。
const (
	egressTestBurst   = 3
	egressTestRefill  = 0.05 // 每秒
	egressTestTimeout = 10 * time.Second
)

func (s *Server) routesNeteaseConnection(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/netease/connection", Summary: "连网易的设置", Tags: []string{groupNetease},
		Description: "现在的出口（egress）、中转配没配置、经现在的出口最近一次成功与失败（只在内存里，重启清零），" +
			"以及请求间隔的当前值、默认值和允许的范围。",
	}, needAny("sync.manage", "settings.netease")), s.getNeteaseConnection)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPut, Path: "/api/netease/connection", Summary: "修改连网易的设置", Tags: []string{groupNetease},
		Description: "没带的项不改。出口不是 direct、relay 时 400 bad_egress；请求间隔不是 500–10000 的整数（毫秒）时 400 bad_min_interval_ms" +
			"（不是整数时 400 invalid_input）；没配置中转（ARRIS_NETEASE_RELAY）时改成 relay 409 relay_not_configured。" +
			"这几项先查，再要求身份确认（403 reauth_required），都什么都没改。改了立即生效：切换出口时旧出口的空闲连接关掉，" +
			"之后的请求按新出口建连接，经中转连不上就是失败（不回退直连）；新间隔从每个账号的下一个请求起算。" +
			"记审计 settings.netease_connection_updated；和现在一样时什么都不写。返回改后的设置（同 GET）。",
	}, need("settings.netease")), s.putNeteaseConnection)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/netease/connection/test", Summary: "测连网易的出口", Tags: []string{groupNetease},
		Description: "分别经直连和经中转（配置了的话）各发一个不带任何凭据的 GET 到开发者平台接口主机上一个不存在的路径（target），" +
			"每条都新建连接（含 TCP 与 TLS 握手），回各自的结果与耗时。拿到 HTTP 回复就算连通（正常是 404）。不改设置、不记审计、" +
			"不影响现在的出口与它的最近成败。每人每分钟最多 3 次，超了 429 rate_limited（带 retry_after）。",
	}, need("settings.netease")), s.testNeteaseConnection)
}

type neteaseConnectionView struct {
	Egress               string   `json:"egress" enum:"direct,relay" doc:"现在的出口：direct 直连，relay 经中转"`
	RelayConfigured      bool     `json:"relay_configured" doc:"部署时配置了中转（ARRIS_NETEASE_RELAY）；为 false 时不能改成 relay"`
	RelayAddr            string   `json:"relay_addr" doc:"中转地址（IP:端口）；没配置时为空字符串"`
	RelayHosts           []string `json:"relay_hosts" doc:"经中转时走中转的主机名；别的主机（网易的文件服务器等）一律直连"`
	SwitchedAt           int64    `json:"switched_at" doc:"这次启动以来最近一次切换出口的时刻（Unix 秒）；没切换过为 0"`
	LastOKAt             int64    `json:"last_ok_at" doc:"经现在的出口最近一次连上网易（拿到 HTTP 回复，不管状态码）的时刻；这次启动以来没有为 0"`
	LastFailAt           int64    `json:"last_fail_at" doc:"经现在的出口最近一次连不上网易的时刻；没有为 0"`
	LastFailReason       string   `json:"last_fail_reason" doc:"那次失败的简短原因（经中转的以「经中转连接网易失败」开头）；没有为空字符串"`
	MinIntervalMS        int      `json:"min_interval_ms" doc:"同一个网易账号两次请求至少隔多少毫秒（登录的每一步也算一次请求）"`
	MinIntervalDefaultMS int      `json:"min_interval_default_ms" doc:"默认值：2000"`
	MinIntervalMinMS     int      `json:"min_interval_min_ms" doc:"允许的最小值：500"`
	MinIntervalMaxMS     int      `json:"min_interval_max_ms" doc:"允许的最大值：10000"`
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func (s *Server) neteaseConnectionView(ctx context.Context) (neteaseConnectionView, error) {
	c := s.deps.Connection
	st, err := c.Current(ctx)
	if err != nil {
		return neteaseConnectionView{}, err
	}
	eg := c.Egress.Status()
	return neteaseConnectionView{
		Egress: st.Egress, RelayConfigured: eg.RelayConfigured, RelayAddr: eg.RelayAddr, RelayHosts: netease.RelayHosts(),
		SwitchedAt: unixOrZero(eg.SwitchedAt), LastOKAt: unixOrZero(eg.LastOKAt), LastFailAt: unixOrZero(eg.LastFailAt),
		LastFailReason: eg.LastFailReason, MinIntervalMS: st.MinIntervalMS, MinIntervalDefaultMS: accounts.DefaultMinIntervalMS,
		MinIntervalMinMS: accounts.MinIntervalMSMin, MinIntervalMaxMS: accounts.MinIntervalMSMax,
	}, nil
}

func (s *Server) getNeteaseConnection(ctx context.Context, _ *struct{}) (*body[neteaseConnectionView], error) {
	v, err := s.neteaseConnectionView(ctx)
	if err != nil {
		return nil, err
	}
	return respond(v), nil
}

type neteaseConnectionInput struct {
	Body struct {
		Egress        *string `json:"egress,omitempty" doc:"direct 或 relay；不带不改"`
		MinIntervalMS *int    `json:"min_interval_ms,omitempty" doc:"500–10000 的整数（毫秒）；不带不改"`
	}
}

func (s *Server) putNeteaseConnection(ctx context.Context, in *neteaseConnectionInput) (*body[neteaseConnectionView], error) {
	change := func(cur *accounts.ConnectionSettings) {
		if in.Body.Egress != nil {
			cur.Egress = *in.Body.Egress
		}
		if in.Body.MinIntervalMS != nil {
			cur.MinIntervalMS = *in.Body.MinIntervalMS
		}
	}
	// 取值先查（不用身份确认就能知道不对）：只查带来的项，不带的用默认值占位（默认值一定能用）。
	probe := accounts.DefaultConnectionSettings()
	change(&probe)
	if err := s.deps.Connection.Check(probe); err != nil {
		return nil, err
	}
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	by := principalOf(ctx).UserID
	prev, cur, err := s.deps.Connection.Update(ctx, change, &by)
	if err != nil {
		return nil, err
	}
	if prev != cur {
		s.log.Info("连网易的设置改了", "egress", cur.Egress, "egress_was", prev.Egress, "min_interval_ms", cur.MinIntervalMS,
			"min_interval_ms_was", prev.MinIntervalMS, "user_id", by)
	}
	v, err := s.neteaseConnectionView(ctx)
	if err != nil {
		return nil, err
	}
	return respond(v), nil
}

type egressProbeView struct {
	Egress    string `json:"egress" enum:"direct,relay"`
	OK        bool   `json:"ok" doc:"连上了并拿到了 HTTP 回复（探测的路径本来就不存在，404 也算连通）"`
	Status    int    `json:"status" doc:"HTTP 状态码；没拿到回复时为 0"`
	ElapsedMS int64  `json:"elapsed_ms" doc:"从发起到拿到回复头的毫秒数（含新建 TCP 与 TLS 握手）；失败时是到失败为止的"`
	Error     string `json:"error" doc:"失败的简短原因；成功时为空字符串。经中转失败的以「经中转连接网易失败」开头"`
}

type egressTestView struct {
	Target   string            `json:"target" doc:"探测的地址"`
	TestedAt int64             `json:"tested_at" doc:"开始测的时刻（Unix 秒）"`
	Results  []egressProbeView `json:"results" doc:"direct 在前，relay 在后；没配置中转时只有 direct"`
}

func (s *Server) testNeteaseConnection(ctx context.Context, _ *struct{}) (*body[egressTestView], error) {
	if ok, wait := s.connTests.take(principalOf(ctx).UserID); !ok {
		return nil, errRateLimited(wait)
	}
	at := s.now()
	results := s.deps.Connection.Egress.Probe(ctx, egressTestTimeout)
	out := egressTestView{Target: netease.EgressProbeURL, TestedAt: at.Unix(), Results: make([]egressProbeView, 0, len(results))}
	for _, r := range results {
		out.Results = append(out.Results, egressProbeView{Egress: r.Egress, OK: r.OK, Status: r.Status, ElapsedMS: r.Millis, Error: r.Error})
	}
	return respond(out), nil
}

// defaultConnection 是 Deps.Connection 没给时用的：不配置中转、不连外网（拨号一律失败），间隔接到 Deps.Accounts（它有
// SetMinInterval 的话）。只有测试会这样；正式运行时 cmd/arris 接上真的出口。
func defaultConnection(d Deps) *accounts.Connection {
	eg := netease.NewEgress(netip.AddrPort{})
	eg.Dial = func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("没有接上连网易的出口")
	}
	c := &accounts.Connection{DB: d.Catalog.DB, Egress: eg, Now: d.Catalog.Now, Audit: AuditHook(d.Catalog.Now)}
	if l, ok := d.Accounts.(interface{ SetMinInterval(time.Duration) }); ok {
		c.Limits = l
	}
	return c
}
