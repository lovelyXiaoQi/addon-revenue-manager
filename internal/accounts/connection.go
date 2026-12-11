package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"arris/internal/apperr"
	"arris/internal/db"
	"arris/internal/netease"
)

// 连网易的设置（settings 表的 netease.connection 一项，JSON）：出口（直连 / 经中转，见 netease.Egress）和同一个账号两次网易请求
// 的最小间隔。管理员在设置页改（要身份确认、记审计），改了立即应用到出口和账号管理器，不用重启。

// ConnectionKey 是连网易的设置在 settings 表里的键。
const ConnectionKey = "netease.connection"

// 请求间隔（毫秒）：默认值和允许的范围。
const (
	DefaultMinIntervalMS = int(DefaultMinInterval / time.Millisecond) // 2000
	MinIntervalMSMin     = 500
	MinIntervalMSMax     = 10000
)

// ActionConnectionUpdated 是改连网易的设置的审计动作。详情只带改了的项：egress、min_interval_ms 各是 {"from", "to"}；
// 改成经中转时另带 relay（中转地址）。
const ActionConnectionUpdated = "settings.netease_connection_updated"

// ConnectionSettings 是连网易的设置。
type ConnectionSettings struct {
	Egress        string `json:"egress"`          // netease.EgressDirect 或 netease.EgressRelay
	MinIntervalMS int    `json:"min_interval_ms"` // 同一个账号两次网易请求至少隔多少毫秒
}

// DefaultConnectionSettings 是还没设过时的设置：直连，2000 毫秒。
func DefaultConnectionSettings() ConnectionSettings {
	return ConnectionSettings{Egress: netease.EgressDirect, MinIntervalMS: DefaultMinIntervalMS}
}

// MinInterval 是间隔的 time.Duration。
func (c ConnectionSettings) MinInterval() time.Duration {
	return time.Duration(c.MinIntervalMS) * time.Millisecond
}

// Validate 检查取值：出口不认识 400 bad_egress，间隔不在 500–10000 毫秒 400 bad_min_interval_ms。中转没配置时不能选经中转
// （409 relay_not_configured）由 Connection.Update 判断：那取决于部署，不是取值本身的问题。
func (c ConnectionSettings) Validate() error {
	if c.Egress != netease.EgressDirect && c.Egress != netease.EgressRelay {
		return apperr.BadRequest("bad_egress", "出口只能是 direct（直连）或 relay（经中转）")
	}
	if c.MinIntervalMS < MinIntervalMSMin || c.MinIntervalMS > MinIntervalMSMax {
		return apperr.BadRequest("bad_min_interval_ms", "请求间隔应在 500–10000 毫秒之间")
	}
	return nil
}

func errRelayNotConfigured() error {
	return apperr.New(http.StatusConflict, "relay_not_configured", "没有配置中转地址（ARRIS_NETEASE_RELAY），不能改成经中转")
}

// LoadConnectionIn 在 q（库或调用方的事务）里读存着的设置；没设过、存的读不懂时是默认值。
func LoadConnectionIn(ctx context.Context, q db.Querier) (ConnectionSettings, error) {
	st := DefaultConnectionSettings()
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, ConnectionKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if json.Unmarshal([]byte(raw), &st) != nil || st.Validate() != nil {
		return DefaultConnectionSettings(), nil
	}
	return st, nil
}

// Connection 把连网易的设置接到运行中的出口和账号管理器上。字段在第一次使用前设好；可以被多个 goroutine 同时使用。
type Connection struct {
	DB     *sql.DB
	Egress *netease.Egress
	// Limits 是跟着设置改请求间隔的账号管理器（正式运行时是 *Manager）；nil 时间隔只存不应用。
	Limits interface{ SetMinInterval(time.Duration) }
	Now    func() time.Time
	// Audit 在改设置的事务里写审计（api.AuditHook，操作人取自 ctx）。必须有。
	Audit func(ctx context.Context, q db.Querier, action, target string, detail any) error

	// mu 让"写库 + 应用"一次一个：几个人同时改时，运行中的出口、间隔和库里最后写下的一致。
	mu sync.Mutex
}

func (c *Connection) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// effective 是存着的设置实际生效的样子：存的是经中转、而这次启动没配置中转时按直连。
func (c *Connection) effective(st ConnectionSettings) ConnectionSettings {
	if st.Egress == netease.EgressRelay && !c.Egress.RelayConfigured() {
		st.Egress = netease.EgressDirect
	}
	return st
}

// Current 是现在生效的设置（出口取运行中的，间隔取库里的）。
func (c *Connection) Current(ctx context.Context) (ConnectionSettings, error) {
	st, err := LoadConnectionIn(ctx, c.DB)
	if err != nil {
		return st, err
	}
	st.Egress = c.Egress.Mode()
	return st, nil
}

// Start 在服务启动时读出存着的设置并应用。存的是经中转、而这次启动没配置中转（ARRIS_NETEASE_RELAY）时按直连跑，返回
// netease.ErrRelayNotConfigured（间隔照常应用；调用方记一条错误日志，不拒绝启动：拉取照常，只是走直连）。存着的设置不改。
func (c *Connection) Start(ctx context.Context) (ConnectionSettings, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stored, err := LoadConnectionIn(ctx, c.DB)
	if err != nil {
		return stored, err
	}
	st := c.effective(stored)
	c.apply(st, false)
	if st.Egress != stored.Egress {
		return st, netease.ErrRelayNotConfigured
	}
	return st, nil
}

// apply 把 st 应用到出口和账号管理器。switched 为假（启动时）不算切换出口。
func (c *Connection) apply(st ConnectionSettings, switched bool) {
	// 取值检查过；经中转只在配置了中转时才会到这里。
	if switched {
		_ = c.Egress.SetMode(st.Egress)
	} else {
		_ = c.Egress.InitMode(st.Egress)
	}
	if c.Limits != nil {
		c.Limits.SetMinInterval(st.MinInterval())
	}
}

// Check 检查 st 能不能用：取值（Validate，400），以及没配置中转时不能是经中转（409 relay_not_configured）。
func (c *Connection) Check(st ConnectionSettings) error {
	if err := st.Validate(); err != nil {
		return err
	}
	if st.Egress == netease.EgressRelay && !c.Egress.RelayConfigured() {
		return errRelayNotConfigured()
	}
	return nil
}

// Update 在一个事务里读出现在的设置（按生效的样子）、交给 change 改、检查、写回并记审计，提交之后立即应用（切换出口时旧出口的
// 空闲连接关掉）。返回改前、改后生效的设置。和现在一样时什么都不写、不记审计。取值不对 400（见 Validate），中转没配置时改成
// 经中转 409 relay_not_configured，都什么都没改。
func (c *Connection) Update(ctx context.Context, change func(*ConnectionSettings), by *int64) (prev, cur ConnectionSettings, err error) {
	if c.Audit == nil {
		return prev, cur, errors.New("accounts: 连网易的设置没有接上审计回调")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	err = db.Tx(ctx, c.DB, func(tx *sql.Tx) error {
		stored, err := LoadConnectionIn(ctx, tx)
		if err != nil {
			return err
		}
		prev = c.effective(stored)
		cur = prev
		change(&cur)
		if err := c.Check(cur); err != nil {
			return err
		}
		changes := map[string]any{}
		if cur.Egress != prev.Egress {
			changes["egress"] = map[string]any{"from": prev.Egress, "to": cur.Egress}
			if cur.Egress == netease.EgressRelay {
				changes["relay"] = c.Egress.RelayAddr()
			}
		}
		if cur.MinIntervalMS != prev.MinIntervalMS {
			changes["min_interval_ms"] = map[string]any{"from": prev.MinIntervalMS, "to": cur.MinIntervalMS}
		}
		if len(changes) == 0 {
			return nil
		}
		raw, err := json.Marshal(cur)
		if err != nil {
			return err
		}
		var user sql.NullInt64
		if by != nil {
			user = sql.NullInt64{Int64: *by, Valid: true}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value, updated_at, updated_by) VALUES (?, ?, ?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
			ConnectionKey, string(raw), c.now().Unix(), user); err != nil {
			return err
		}
		return c.Audit(ctx, tx, ActionConnectionUpdated, "", changes)
	})
	if err != nil {
		return ConnectionSettings{}, ConnectionSettings{}, err
	}
	c.apply(cur, true)
	return prev, cur, nil
}
