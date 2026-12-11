package notify

import (
	"context"
	"strings"
	"testing"
	"time"

	"arris/internal/catalog"
	"arris/internal/netease"
)

// 提审时间（网易作品列表的 apply_review_time 原文）认审核轮次：同一个状态又审了一轮的结果也要通知。

const (
	roundItem = "4600000000000007001"
	applyA    = "2026-12-08T18:12:47.203000+00:00"
	applyB    = "2026-12-09T03:00:00.000001+00:00"
	applyC    = "2026-12-09T04:00:00.000002+00:00"
	applyD    = "2026-12-09T05:00:00.000003+00:00"
)

// roundEnv 是不取原因（审核结果马上发）的环境，作品"齿轮工坊"在账号 1 的手机版上，已经过了第一次对照（底数）。
func roundEnv(t *testing.T, status, apply string) (*env, int64) {
	t.Helper()
	e, _ := inboxEnv(t)
	e.svc.Netease = nil
	acct := e.addAccount("账号 1")
	e.seen(acct, status, apply)
	e.eval()
	e.evalAfter(time.Hour)
	e.wantKinds("")
	return e, acct
}

// seen 是这一次作品列表里"齿轮工坊"的状态和提审时间（经 catalog 的镜像入口）。
func (e *env) seen(acct int64, status, apply string) {
	e.t.Helper()
	e.addItem(acct, catalog.PlatformPE, catalog.RemoteItem{ItemID: roundItem, Name: "齿轮工坊", Status: status, PriceType: "diamond",
		Price: 300, OnlineTime: listedSince, ApplyReviewTime: apply})
}

// recorded 是 notify_listings 里记下的提审时间（NULL 为空串）。
func (e *env) recorded() string {
	e.t.Helper()
	var v string
	if err := e.conn.QueryRow(`SELECT COALESCE(n.apply_review_time, '') FROM notify_listings n JOIN listings l ON l.id = n.listing_id
		WHERE l.item_id = ?`, roundItem).Scan(&v); err != nil {
		e.t.Fatal(err)
	}
	return v
}

// 真机这一例：上一轮 reject、提审时间 A，这一轮 reject、提审时间 B → 一条审核未通过（走等原因那条路），记成 B；再下一轮还是
// B 不再发。
func TestReviewRoundRejectedAgain(t *testing.T) {
	e, r := inboxEnv(t)
	acct := e.addAccount("账号 1")
	e.seen(acct, "reject", applyA)
	e.eval()
	e.evalAfter(time.Hour)
	e.wantKinds("")
	at := time.Date(2027, 1, 15, 16, 30, 0, 0, time.UTC)
	r.set(func(f *fakeReader) {
		f.feedback[roundItem] = func(context.Context) ([]netease.ReviewNote, error) {
			return []netease.ReviewNote{{HTML: "<p>贴图缺失</p>", OpTime: at, OpTimeOK: true, PackErrorCode: 41}}, nil
		}
	})
	e.seen(acct, "reject", applyB)
	e.evalAfter(time.Minute)
	e.wantKinds("") // 等着取原因
	if got := e.recorded(); got != applyB {
		t.Fatalf("应记成 B：%q", got)
	}
	e.svc.fillReasons(e.ctx)
	e.eval()
	e.wantKinds("review_rejected×1")
	wantContains(t, rendered(e.last()), "齿轮工坊（手机版，账号 1）：审核中 → 审核未通过。原因（01-16 00:30）：贴图缺失（打包错误码 41）\n")
	if it := e.last().Items[0]; it.StatusFrom != "reviewing" || it.Status != "reject" {
		t.Fatalf("%+v", it)
	}
	e.seen(acct, "reject", applyB)
	e.evalAfter(time.Hour)
	e.wantKinds("review_rejected×1")
}

// 两轮都是审核通过、提审时间变了：一条审核通过。
func TestReviewRoundApprovedAgain(t *testing.T) {
	e, acct := roundEnv(t, "accept", applyA)
	e.seen(acct, "accept", applyB)
	e.evalAfter(time.Minute)
	e.wantKinds("review_approved×1")
	wantContains(t, rendered(e.last()), "齿轮工坊（手机版，账号 1）：审核中 → 审核通过，待上架\n")
	e.evalAfter(time.Hour)
	e.wantKinds("review_approved×1")
}

// 别的状态只是提审时间变了（撤回再提审……）：不发，记下新的提审时间。
func TestReviewRoundOtherStatesQuiet(t *testing.T) {
	for _, status := range []string{"reviewing", "online", "init", "preparing", "self_test", "system_offline", "offline"} {
		t.Run(status, func(t *testing.T) {
			e, acct := roundEnv(t, status, applyA)
			e.seen(acct, status, applyB)
			e.evalAfter(time.Minute)
			e.wantKinds("")
			if got := e.recorded(); got != applyB {
				t.Fatalf("%q", got)
			}
		})
	}
}

// 状态变了的照改之前的规则（reject → reviewing 是状态变化，reviewing → reject、online → reject 是审核未通过），同时记下
// 新的提审时间；之后同一轮（提审时间不变）不再发。
func TestReviewRoundStatusChangesUnchanged(t *testing.T) {
	e, acct := roundEnv(t, "reject", applyA)
	e.seen(acct, "reviewing", applyB)
	e.evalAfter(time.Minute)
	e.wantKinds("listing_status×1")
	if got := e.recorded(); got != applyB {
		t.Fatalf("%q", got)
	}
	e.seen(acct, "reject", applyB)
	e.evalAfter(time.Minute)
	e.wantKinds("listing_status×1 review_rejected×1")
	wantContains(t, rendered(e.last()), "齿轮工坊（手机版，账号 1）：审核中 → 审核未通过\n")
	e.seen(acct, "reject", applyB)
	e.evalAfter(time.Hour)
	e.wantKinds("listing_status×1 review_rejected×1")
	e.seen(acct, "online", applyB)
	e.evalAfter(time.Minute)
	e.seen(acct, "reject", applyC) // 已上架的作品提交更新被驳回（两次刷新之间没看到审核中）
	e.evalAfter(time.Minute)
	e.wantKinds("listing_status×1 review_rejected×1 listing_status×1 review_rejected×1")
	wantContains(t, rendered(e.last()), "齿轮工坊（手机版，账号 1）：已上架 → 审核未通过\n")
	if got := e.recorded(); got != applyC {
		t.Fatalf("%q", got)
	}
}

// 底数：升级前就有的行（notify_listings 的提审时间是 NULL）第一轮只记下、不发，之后按变化算。第一次发现的作品照旧（记下它的
// 提审时间、不发审核结果）。
func TestReviewRoundBaseline(t *testing.T) {
	e, acct := roundEnv(t, "reject", "") // 网易这件作品没给提审时间：记成 NULL（同升级前的行）
	if got := e.recorded(); got != "" {
		t.Fatalf("%q", got)
	}
	e.seen(acct, "reject", applyA)
	e.evalAfter(time.Minute)
	e.wantKinds("") // 第一次看到：只记下
	if got := e.recorded(); got != applyA {
		t.Fatalf("%q", got)
	}
	e.seen(acct, "reject", applyB)
	e.evalAfter(time.Minute)
	e.wantKinds("review_rejected×1")

	// 升级前就有的行：直接把记下的清成 NULL（0014 加列后的样子）
	e.exec(`UPDATE notify_listings SET apply_review_time = NULL`)
	e.seen(acct, "reject", applyC)
	e.evalAfter(time.Minute)
	e.wantKinds("review_rejected×1")
	if got := e.recorded(); got != applyC {
		t.Fatalf("%q", got)
	}

	// 第一次发现的作品（notify_listings 里还没有）：照旧，带着提审时间记下
	e.addItem(acct, catalog.PlatformPE, catalog.RemoteItem{ItemID: "4600000000000007002", Name: "新作品", Status: "reject",
		OnlineTime: listedSince, ApplyReviewTime: applyA})
	e.evalAfter(time.Minute)
	if n := e.count(`SELECT COUNT(*) FROM notify_listings n JOIN listings l ON l.id = n.listing_id WHERE l.item_id = ? AND n.apply_review_time = ?`,
		"4600000000000007002", applyA); n != 1 {
		t.Fatal("第一次发现的作品没记下提审时间")
	}
	if strings.Count(e.kinds(), "review_rejected") != 1 {
		t.Fatalf("%s", e.kinds())
	}
}

// 提审时间有 → 没有 → 有（同一个值）：不算又审了一轮；之后变成另一个值才算。库里的列被清成 NULL（不经过镜像）也一样。
func TestReviewRoundMissingApplyTime(t *testing.T) {
	e, acct := roundEnv(t, "reject", applyA)
	e.seen(acct, "reject", "") // 网易这一次没给：镜像保留之前的
	e.evalAfter(time.Minute)
	e.exec(`UPDATE listings SET apply_review_time = NULL WHERE item_id = ?`, roundItem) // 就算库里真的没有了
	e.evalAfter(time.Minute)
	e.wantKinds("")
	if got := e.recorded(); got != applyA {
		t.Fatalf("没有时不该冲掉记下的：%q", got)
	}
	e.seen(acct, "reject", applyA)
	e.evalAfter(time.Minute)
	e.wantKinds("")
	e.seen(acct, "reject", applyB)
	e.evalAfter(time.Minute)
	e.wantKinds("review_rejected×1")
}

// 上一条审核未通过还在等原因时又驳回一轮：照"换成新的那次"只发一条；已经发过之后又驳回一轮：再发一条。
func TestReviewRoundRejectedTwice(t *testing.T) {
	e, _ := inboxEnv(t) // 取原因：先等着
	acct := e.addAccount("账号 1")
	e.seen(acct, "reject", applyA)
	e.eval()
	e.evalAfter(time.Hour)
	e.seen(acct, "reject", applyB)
	e.evalAfter(time.Minute)
	e.seen(acct, "reject", applyC)
	e.evalAfter(time.Minute)
	e.wantKinds("")
	e.evalAfter(DefaultReasonWait) // 读网易的 goroutine 没来：过了 ReasonWait 不带原因发
	e.wantKinds("review_rejected×1")
	e.seen(acct, "reject", applyD)
	e.evalAfter(time.Minute)
	e.wantKinds("review_rejected×1")
	e.evalAfter(DefaultReasonWait)
	e.wantKinds("review_rejected×1 review_rejected×1")
}

// 不在用的账号、停用很久重新启用后第一次刷新：只记下、不发；之后照常。
func TestReviewRoundQuietAccounts(t *testing.T) {
	e, acct := roundEnv(t, "reject", applyA)
	e.setAccount(acct, "is_active = 0")
	e.seen(acct, "reject", applyB)
	e.evalAfter(time.Minute)
	e.wantKinds("")
	if got := e.recorded(); got != applyB {
		t.Fatalf("%q", got)
	}

	// 停用三天后重新启用：第一次刷新带来的又一轮只记下
	e.clock.Advance(3 * 24 * time.Hour)
	e.setAccount(acct, "is_active = 1")
	e.evalAfter(time.Minute)
	e.clock.Advance(time.Minute)
	e.seen(acct, "reject", applyC)
	e.eval()
	e.wantKinds("")
	if got := e.recorded(); got != applyC {
		t.Fatalf("%q", got)
	}
	e.seen(acct, "reject", applyD)
	e.evalAfter(time.Minute)
	e.wantKinds("review_rejected×1")
}
