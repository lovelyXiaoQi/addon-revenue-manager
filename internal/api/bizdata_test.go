package api

import (
	"context"
	"database/sql"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
)

// 业务数据的测试辅助：网易账号、组件（经 catalog 的镜像入口建出来，和正式运行时一样）、流水、分成比例，
// 以及读审计表。这些辅助直接调用业务服务，ctx 里没有当前用户，所以分成比例这类会按系统操作记一行审计；
// 断言某个接口写的审计时按操作人筛（auditOf）。
//
// 测试时钟是 1_800_000_000（北京时间 2027-01-15 16:00），"今天"是 2027-01-15。

const testToday = "2027-01-15"

func (h *harness) addAccount(label string, sortOrder int) int64 {
	h.t.Helper()
	res, err := h.conn.Exec(`INSERT INTO netease_accounts (label, session_state, sort_order, created_at, updated_at)
		VALUES (?, 'ok', ?, 0, 0)`, label, sortOrder)
	if err != nil {
		h.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	// 和调度器一样，两个平台都"现在拿到了一次完整的作品列表"（测试时钟在 2026-11 结算期之后：计算前的检查不拦）。
	if _, err := h.conn.Exec(`INSERT INTO item_list_checks (account_id, platform, complete_at) VALUES (?, 'pe', ?), (?, 'pc', ?)`,
		id, h.clock.Now().Unix(), id, h.clock.Now().Unix()); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// addComponent 让（账号, itemID）这件作品出现在给定的平台上，返回组件 ID。
func (h *harness) addComponent(accountID int64, itemID, name string, platforms ...string) int64 {
	h.t.Helper()
	var id int64
	err := db.Tx(h.ctx, h.conn, func(tx *sql.Tx) error {
		for _, p := range platforms {
			e, err := h.cat.EnsureListing(h.ctx, tx, accountID, p, catalog.RemoteItem{
				ItemID: itemID, Name: name, Status: "online", PriceType: "diamond", Price: 300, OnlineTime: "2026-08-30 10:00:00",
			})
			if err != nil {
				return err
			}
			id = e.ComponentID
		}
		return nil
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

// addMergedComponent 让一件两个平台都上架的作品出现：手机版是 peItem；电脑版是另一个作品 ID pcItem，用关联字段
// 指向手机版那件（2026-12 实测的形状），平台把两者合成一个组件，组件的主 ID 是 peItem。返回组件 ID。
func (h *harness) addMergedComponent(accountID int64, peItem, pcItem, name string) int64 {
	h.t.Helper()
	var id int64
	err := db.Tx(h.ctx, h.conn, func(tx *sql.Tx) error {
		for _, it := range []struct {
			platform string
			item     catalog.RemoteItem
		}{
			{catalog.PlatformPE, catalog.RemoteItem{ItemID: peItem, Name: name, Status: "online", PriceType: "diamond", Price: 300}},
			{catalog.PlatformPC, catalog.RemoteItem{ItemID: pcItem, Name: name, Status: "online", PriceType: "diamond", Price: 300,
				RelateItemID: peItem}},
		} {
			e, err := h.cat.EnsureListing(h.ctx, tx, accountID, it.platform, it.item)
			if err != nil {
				return err
			}
			if id != 0 && e.ComponentID != id {
				h.t.Fatalf("电脑版没有并进手机版的组件：%d / %d", e.ComponentID, id)
			}
			id = e.ComponentID
		}
		return nil
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

// setAccount 直接改网易账号的一行（例如登录邮箱、会话状态），用来造账号管理器给出的各种状态。
func (h *harness) setAccount(id int64, assignments string, args ...any) {
	h.t.Helper()
	if _, err := h.conn.Exec(`UPDATE netease_accounts SET `+assignments+` WHERE id = ?`, append(args, id)...); err != nil {
		h.t.Fatal(err)
	}
}

// listingID 返回组件在某个平台的那一行（内部的 listing）。
func (h *harness) listingID(componentID int64, platform string) int64 {
	h.t.Helper()
	var id int64
	if err := h.conn.QueryRow(`SELECT id FROM listings WHERE component_id = ? AND platform = ?`, componentID, platform).Scan(&id); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// addFlow 写入组件在某个平台某一天的流水：orders 单、gross 钻石，其中 refund 钻石退款（1 单）。
func (h *harness) addFlow(componentID int64, platform, day string, orders, gross, refund int64) {
	h.t.Helper()
	t := flow.Totals{OrderCount: orders, GrossDiamonds: gross, RefundDiamonds: refund, NetDiamonds: gross - refund}
	if refund > 0 {
		t.RefundCount = 1
	}
	d := bjtime.MustParse(day)
	if err := h.fl.SaveRange(h.ctx, h.listingID(componentID, platform), d, d, map[bjtime.Day]flow.Totals{d: t}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) setShares(componentID int64, from string, entries ...catalog.ShareInput) {
	h.t.Helper()
	if _, err := h.cat.SetShares(context.Background(), componentID, bjtime.Day(from), entries, "", nil); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) setOwner(componentID, memberID int64) {
	h.t.Helper()
	if _, err := h.cat.UpdateComponent(h.ctx, componentID, catalog.ComponentPatch{SetOwner: true, Owner: &memberID}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) grant(userID, componentID int64) {
	h.t.Helper()
	if _, err := h.conn.Exec(`INSERT INTO user_components (user_id, component_id) VALUES (?, ?)`, userID, componentID); err != nil {
		h.t.Fatal(err)
	}
}

// auditEntry 是审计表的一行。
type auditEntry struct {
	UserID    sql.NullInt64
	Username  string
	Action    string
	Target    string
	Detail    string
	IP        string
	CreatedAt int64
}

// auditOf 返回某个操作人做的某个动作的全部审计行（旧的在前）。
func (h *harness) auditOf(username, action string) []auditEntry {
	h.t.Helper()
	rows, err := h.conn.Query(`SELECT user_id, COALESCE(username, ''), action, COALESCE(target, ''), COALESCE(detail, ''),
		COALESCE(ip, ''), created_at FROM audit_log WHERE username = ? AND action = ? ORDER BY id`, username, action)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	var out []auditEntry
	for rows.Next() {
		var e auditEntry
		if err := rows.Scan(&e.UserID, &e.Username, &e.Action, &e.Target, &e.Detail, &e.IP, &e.CreatedAt); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		h.t.Fatal(err)
	}
	return out
}

// wantAudit 断言 u 最近一次做 action 的审计行：操作人、来访 IP、对象、详情都对，时间取测试时钟。
func (h *harness) wantAudit(u *testUser, action, target, detail string) {
	h.t.Helper()
	rows := h.auditOf(u.Username, action)
	if len(rows) == 0 {
		h.t.Fatalf("没有 %s 做 %s 的审计", u.Username, action)
	}
	e := rows[len(rows)-1]
	if !e.UserID.Valid || e.UserID.Int64 != u.ID || e.IP != "192.0.2.10" || e.Target != target || e.Detail != detail ||
		e.CreatedAt != h.clock.Now().Unix() {
		h.t.Fatalf("%s 的审计：%+v\nwant 对象 %q 详情 %s", action, e, target, detail)
	}
}

// auditCount 是某个动作的审计行数（不论操作人）。
func (h *harness) auditCount(action string) int {
	h.t.Helper()
	return h.count(`SELECT COUNT(*) FROM audit_log WHERE action = ?`, action)
}
