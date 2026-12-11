package notify

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"arris/internal/db"
	"arris/internal/statements"
)

// 网易出了新的结算单：类别是结算期，一行"网易已出 2026-11 的结算单（账号 1 · 手机版）"，不带任何金额，整条消息末尾一行「开票；
// 录入新结算期」（一条只出现一次），链到结算期列表；同一轮的几张合成一条；QQ 文字照样没有金额，末尾同样一行。
func TestStatementNotifications(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	e.channel("群")
	put := func(ev statements.Event) {
		t.Helper()
		if err := db.Tx(e.ctx, e.conn, func(tx *sql.Tx) error { return e.svc.StatementEvent(e.ctx, tx, ev) }); err != nil {
			t.Fatal(err)
		}
	}
	put(statements.Event{StatementID: 3, AccountID: 1, AccountLabel: "账号 1", Platform: "pe", Month: "2026-11"})
	e.evalAfter(2 * time.Minute)
	e.wantKinds("statement_new×1")
	n := e.last()
	if n.Category != CategoryPeriod {
		t.Fatalf("类别：%s", n.Category)
	}
	if got := rendered(n); got != "网易结算单\n网易已出 2026-11 的结算单（账号 1 · 手机版）\n开票；录入新结算期\nhttps://arris.example.com/periods\n" {
		t.Fatalf("排版：%q", got)
	}
	put(statements.Event{StatementID: 4, AccountID: 1, AccountLabel: "账号 1", Platform: "pc", Month: "2026-11"})
	put(statements.Event{StatementID: 5, AccountID: 2, AccountLabel: "账号 2", Platform: "pe", Month: "2026-11"})
	e.evalAfter(31 * time.Minute)
	e.wantKinds("statement_new×1 statement_new×2")
	got := rendered(e.last())
	if !strings.Contains(got, "网易结算单（共 2 件）") || !strings.Contains(got, "（账号 1 · 电脑版）") || !strings.Contains(got, "（账号 2 · 手机版）") {
		t.Fatalf("合并：%q", got)
	}
	if text := QQText(e.last()); !strings.Contains(text, "网易已出 2026-11 的结算单（账号 2 · 手机版）") || qqAmount(text) ||
		strings.Count(text, "开票；录入新结算期") != 1 || !strings.HasSuffix(text, "开票；录入新结算期") {
		t.Fatalf("QQ：%s", text)
	}
}
