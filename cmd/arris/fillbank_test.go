package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/ledger"
	"arris/internal/netease"
)

// 启动时按库里已有的结算单填一次到账（不等下一次读结算单）：连着启动两次，第二次填 0 行。填了不发通知（到账已按结算单填入
// 不再往外发，b127）；升级前记下的到账未录（notify_conditions）启动时收掉，也不发。
func TestServeFillsBankFromStatementsOnStart(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "viewer", "--password-stdin").wantOK(t)
	// 账号没有会话（定时任务不读它的结算单，也不碰网易）；库里已经有它 2020-01 的一张能用的结算单，2020-01 期已经建了、没录到账。
	e.exec(`INSERT INTO netease_accounts (label, session_state, created_at, updated_at) VALUES ('账号 1', 'expired', 0, 0)`)
	start, end := ledger.PeriodRange(2020, 1)
	e.exec(`INSERT INTO periods (year, month, start_day, end_day, settlement_day, created_at) VALUES (2020, 1, ?, ?, ?, 0)`,
		string(start), string(end), ledger.SettlementDay(2020, 1))
	e.exec(`INSERT INTO netease_statement_reads (account_id, platform, first_ok_at, last_ok_at) VALUES (1, 'pe', 1, 10)`)
	e.exec(`INSERT INTO netease_statements (account_id, platform, netease_id, month, income_fen, tax_fen, play_plan_fen, incentive_fen,
		available_fen, tech_service_fee_fen, total_usage_fen, total_diamond, adjust_diamond, status, type, op_time, first_seen_at, last_seen_at)
		VALUES (1, 'pe', 's1', '2020-01', 700000, 36468, 0, 0, 0, 100, 0, 0, 0, 'pay_success', 'company_owned', '', 1, 10)`)
	nets := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer nets.Close()
	serveOnce := func() string {
		t.Helper()
		_, stop, logs := startServe(t, func(a *app) {
			a.syncTick, a.keepAliveEvery = time.Hour, time.Hour
			a.tuneAccounts = func(m *accounts.Manager) {
				m.Client = &netease.Client{HTTP: nets.Client(), APIBase: nets.URL, URSBase: nets.URL}
			}
		})
		deadline := time.Now().Add(20 * time.Second)
		for !strings.Contains(logs.String(), "启动时按结算单填到账") {
			if time.Now().After(deadline) {
				t.Fatalf("20 秒内没有按结算单填到账：\n%s", logs.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
		if code := stop(); code != exitOK {
			t.Fatalf("退出码 %d：%s", code, logs.String())
		}
		return logs.String()
	}
	// 升级前记下、还没发的到账未录。
	e.exec(`INSERT INTO notify_conditions (key, kind, payload, first_seen_at, last_seen_at, ready_at) VALUES
		('bank_missing:1', 'bank_missing', '{"period_id":1,"period_label":"2020-01"}', 1, 1, 1)`)
	retired := func() int {
		t.Helper()
		return e.count(`SELECT (SELECT COUNT(*) FROM notify_conditions WHERE kind IN ('bank_missing', 'bank_filled')) +
			(SELECT COUNT(*) FROM notifications WHERE kind IN ('bank_missing', 'bank_filled'))`)
	}

	if logs := serveOnce(); !strings.Contains(logs, "rows=1") {
		t.Fatalf("第一次启动：%s", logs)
	}
	if n := e.count(`SELECT COUNT(*) FROM period_accounts WHERE bank_amount_fen = 663432 AND bank_source = 'statement'`); n != 1 {
		t.Fatal("到账应按结算单填上")
	}
	if n := retired(); n != 0 {
		t.Fatalf("到账未录、到账已按结算单填入不再记、不再发：%d", n)
	}
	if logs := serveOnce(); !strings.Contains(logs, "rows=0") {
		t.Fatalf("第二次启动：%s", logs)
	}
	if n := retired(); n != 0 {
		t.Fatalf("第二次启动：%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'income.bank_amounts_set'`); n != 1 {
		t.Fatalf("到账只填一次：审计 %d 行", n)
	}
}
