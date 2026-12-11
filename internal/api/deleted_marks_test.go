package api

import (
	"net/http"
	"testing"
)

// 账号删除之后，"是谁做的"那一栏变成 null，和"本来就没有人"（系统做的、旧数据、没登录成功的人）分得开：分成比例的设置人
// （created_by_deleted）、拉取记录的发起人（requested_by_deleted）、流水争议的裁决人（resolved_by_deleted）、审计的操作人
// （user_deleted）、结算期本期记录的操作人（actor_deleted）。删之前都是 false；系统、旧数据的那几条删之后照样是 false。
func TestDeletedAccountMarks(t *testing.T) {
	e := newUploadsEnv(t)
	op := e.makeUser("op", userOpts{roles: []string{"admin"}, totp: true})
	now := e.clock.Now().Unix()
	// 分成比例：op 设的、没记设置人的（旧数据）。
	e.exec(`INSERT INTO share_sets (id, component_id, effective_from, created_at, created_by) VALUES (1, ?, '2026-01-01', 0, NULL)`, e.comp)
	e.exec(`INSERT INTO share_sets (id, component_id, effective_from, created_at, created_by) VALUES (2, ?, '2026-06-01', 1, ?)`, e.comp, op.ID)
	e.exec(`INSERT INTO share_entries (set_id, member_id, ratio_bps) VALUES (1, ?, 10000), (2, ?, 10000)`, memberWalter, memberWalter)
	// 拉取记录：op 手动发起的、定时的。
	e.exec(`INSERT INTO sync_runs (id, kind, requested_by, started_at, finished_at, job_id) VALUES (1, 'manual', ?, ?, ?, 'job1')`, op.ID, now, now)
	e.exec(`INSERT INTO sync_runs (id, kind, started_at, finished_at) VALUES (2, 'schedule', ?, ?)`, now, now)
	// 流水争议：op 裁决的、系统了结的。
	listing := e.listingID(e.comp, "pe")
	for id, res := range map[int]string{1: "keep", 2: "superseded"} {
		by := any(nil)
		if res == "keep" {
			by = op.ID
		}
		e.exec(`INSERT INTO flow_disputes (id, listing_id, day, kind, batch, old_order_count, old_refund_count, old_gross_diamonds,
			old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds, new_refund_diamonds,
			new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at, resolution, resolved_by, resolved_at)
			VALUES (?, ?, ?, 'shrunk', 'b', 5, 0, 500, 0, 500, 1, 1, 0, 100, 0, 100, 1, 1, 1, ?, ?, 2)`,
			id, listing, "2026-11-0"+itoa(int64(id)), res, by)
	}
	// 结算期与它的本期记录：op 建的；审计里另有一条没登录成功的人（user_id 为 null、用户名是输入的）。
	e.exec(`INSERT INTO periods (id, year, month, start_day, end_day, settlement_day, created_at, created_by)
		VALUES (1, 2026, 11, '2026-10-23', '2026-11-21', 21, 0, ?)`, op.ID)
	e.exec(`INSERT INTO audit_log (user_id, username, action, target, created_at) VALUES (?, 'op', 'income.period_created', '2026-11', ?)`, op.ID, now)
	e.exec(`INSERT INTO audit_log (username, action, target, created_at) VALUES ('ghost', 'auth.login_failed', 'ghost', ?)`, now)

	type marks struct {
		share, shareOld, run, runSchedule, dispute, disputeSystem, audit, auditGhost, event bool
	}
	read := func() marks {
		t.Helper()
		var m marks
		var shares []struct {
			ID               int64   `json:"id"`
			CreatedBy        *int64  `json:"created_by"`
			CreatedByName    *string `json:"created_by_name"`
			CreatedByDeleted bool    `json:"created_by_deleted"`
		}
		e.b.get("/api/components/" + itoa(e.comp) + "/shares").wantStatus(http.StatusOK).decode(&shares)
		for _, s := range shares {
			switch s.ID {
			case 1:
				m.shareOld = s.CreatedByDeleted
			case 2:
				m.share = s.CreatedByDeleted
				if s.CreatedByDeleted != (s.CreatedBy == nil && s.CreatedByName == nil) {
					t.Fatalf("比例 2：%+v", s)
				}
			}
		}
		var runs []struct {
			ID                 int64  `json:"id"`
			RequestedBy        *int64 `json:"requested_by"`
			RequestedByDeleted bool   `json:"requested_by_deleted"`
		}
		e.b.get("/api/sync/runs").wantStatus(http.StatusOK).decode(&runs)
		for _, r := range runs {
			if r.ID == 1 {
				m.run = r.RequestedByDeleted
			} else {
				m.runSchedule = m.runSchedule || r.RequestedByDeleted
			}
		}
		var disputes []struct {
			ID                int64  `json:"id"`
			ResolvedBy        *int64 `json:"resolved_by"`
			ResolvedByDeleted bool   `json:"resolved_by_deleted"`
		}
		e.b.get("/api/flow/disputes?status=all").wantStatus(http.StatusOK).decode(&disputes)
		if len(disputes) != 2 {
			t.Fatalf("争议：%+v", disputes)
		}
		for _, d := range disputes {
			if d.ID == 1 {
				m.dispute = d.ResolvedByDeleted
			} else {
				m.disputeSystem = d.ResolvedByDeleted
			}
		}
		var page struct {
			Items []struct {
				Username    *string `json:"username"`
				UserDeleted bool    `json:"user_deleted"`
			} `json:"items"`
		}
		e.b.get("/api/admin/audit?limit=200").wantStatus(http.StatusOK).decode(&page)
		for _, it := range page.Items {
			if it.Username != nil && *it.Username == "ghost" {
				m.auditGhost = it.UserDeleted
			}
			if it.Username != nil && *it.Username == "op" {
				m.audit = m.audit || it.UserDeleted
			}
		}
		var events []struct {
			Kind         string  `json:"kind"`
			Actor        *string `json:"actor"`
			ActorDeleted bool    `json:"actor_deleted"`
		}
		e.b.get("/api/periods/1/events").wantStatus(http.StatusOK).decode(&events)
		for _, ev := range events {
			if ev.Kind == "created" {
				m.event = ev.ActorDeleted
				if ev.Actor == nil || *ev.Actor == "" {
					t.Fatalf("操作人：%+v", ev)
				}
			}
		}
		return m
	}
	if got := read(); got != (marks{}) {
		t.Fatalf("删之前都不该标：%+v", got)
	}

	e.b.reauth(e.boss)
	e.b.delete("/api/admin/users/" + itoa(op.ID)).wantStatus(http.StatusOK)
	want := marks{share: true, run: true, dispute: true, audit: true, event: true}
	if got := read(); got != want {
		t.Fatalf("删之后：%+v，应是 %+v", got, want)
	}
	for _, q := range []string{
		`SELECT COUNT(*) FROM share_sets WHERE created_by IS NULL AND created_by_deleted = 1`,
		`SELECT COUNT(*) FROM sync_runs WHERE requested_by IS NULL AND requested_by_deleted = 1`,
		`SELECT COUNT(*) FROM flow_disputes WHERE resolved_by IS NULL AND resolved_by_deleted = 1`,
	} {
		if n := e.count(q); n != 1 {
			t.Fatalf("%s：%d", q, n)
		}
	}
	// 他的审计（含建结算期那条）都标了；删账号这一条是删的人做的、不标。
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE username = 'op' AND (user_id IS NOT NULL OR user_deleted = 0)`); n != 0 {
		t.Fatalf("op 的审计没标全：%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'admin.user_deleted' AND user_deleted = 0 AND user_id = ?`, e.boss.ID); n != 1 {
		t.Fatalf("删账号这一条：%d", n)
	}
	e.fkClean()
}
