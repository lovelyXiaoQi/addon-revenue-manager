package notify

import (
	"strings"
	"testing"
	"time"

	"arris/internal/catalog"
)

// 加固：停用很久（超过一天）的账号重新启用后，它的作品在重新启用之后第一次刷新带来的状态差异（作品状态变化、审核结果）
// 只记下、不发；之后的变化照常发。新出现的作品照常发。停用时间短的不受影响。
func TestLongPausedAccountsResumeQuietly(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	e.svc.Gather, e.svc.Cooldown = -1, -1
	acct := e.addAccount("账号 1")
	gear := e.addComponent(acct, "4600000000000003001", "齿轮工坊", "online", catalog.PlatformPE)
	e.addComponent(acct, "4600000000000003002", "旅行背包", "online", catalog.PlatformPE)
	e.eval()
	e.wantKinds("")

	// 停用三天：期间作品列表不刷新，库里的状态停在停用那天。
	e.setAccount(acct, "is_active = 0")
	e.eval()
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE key = ?`, condKey(kindPaused, acct)); n != 1 {
		t.Fatalf("记下停用：%d", n)
	}
	e.clock.Advance(3 * 24 * time.Hour)
	e.setAccount(acct, "is_active = 1")
	e.evalAfter(time.Minute)
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE key = ?`, condKey(kindResumed, acct)); n != 1 {
		t.Fatalf("记下重新启用：%d", n)
	}
	// 重新启用之后第一次刷新：攒下的差异只记不发；新出现的作品照常发。
	e.clock.Advance(time.Minute)
	e.addComponent(acct, "4600000000000003001", "齿轮工坊", "reject", catalog.PlatformPE)
	e.eval()
	e.wantKinds("") // 齿轮工坊记下了，旅行背包还没刷新到：记录还在
	e.addComponent(acct, "4600000000000003002", "旅行背包", "offline", catalog.PlatformPE)
	e.addComponent(acct, "4600000000000003003", "新作品", "online", catalog.PlatformPE)
	e.eval()
	e.wantKinds("listing_new×1")
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE kind = ?`, kindResumed); n != 0 {
		t.Fatalf("都记下了：重新启用的记录应已删掉：%d", n)
	}
	var status string
	if err := e.conn.QueryRow(`SELECT status FROM notify_listings WHERE listing_id = ?`, e.listingID(gear, catalog.PlatformPE)).Scan(&status); err != nil ||
		status != "reject" {
		t.Fatalf("差异记下了：%q %v", status, err)
	}
	// 之后的变化照常发。
	e.addComponent(acct, "4600000000000003001", "齿轮工坊", "reviewing", catalog.PlatformPE)
	e.eval()
	e.wantKinds("listing_new×1 listing_status×1")

	// 停用不到一天：重新启用后的变化照常发。
	e.setAccount(acct, "is_active = 0")
	e.evalAfter(time.Minute)
	e.clock.Advance(time.Hour)
	e.setAccount(acct, "is_active = 1")
	e.evalAfter(time.Minute)
	e.addComponent(acct, "4600000000000003001", "齿轮工坊", "online", catalog.PlatformPE)
	e.eval()
	e.wantKinds("listing_new×1 listing_status×1 listing_status×1")
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE kind IN (?, ?)`, kindPaused, kindResumed); n != 0 {
		t.Fatalf("%d", n)
	}
}

// 重新启用以后作品列表一直刷新不下来：最多一天只记不发，之后照常；账号删掉了，记录跟着删。
func TestResumeQuietHasALimit(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	e.svc.Gather, e.svc.Cooldown = -1, -1
	acct := e.addAccount("账号 1")
	e.addComponent(acct, "4600000000000003101", "齿轮工坊", "online", catalog.PlatformPE)
	e.eval()
	e.setAccount(acct, "is_active = 0")
	e.eval()
	e.clock.Advance(2 * 24 * time.Hour)
	e.setAccount(acct, "is_active = 1")
	e.eval()
	e.clock.Advance(resumeQuietMax + time.Minute)
	e.eval()
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE kind = ?`, kindResumed); n != 0 {
		t.Fatalf("过了上限应删掉：%d", n)
	}
	e.addComponent(acct, "4600000000000003101", "齿轮工坊", "offline", catalog.PlatformPE)
	e.eval()
	e.wantKinds("listing_status×1")
	if !strings.Contains(rendered(e.last()), "下架了（已上架 → 已下架）") {
		t.Fatal(rendered(e.last()))
	}

	gone := e.addAccount("账号 2")
	e.setAccount(gone, "is_active = 0")
	e.eval()
	e.exec(`DELETE FROM netease_accounts WHERE id = ?`, gone)
	e.eval()
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE key = ?`, condKey(kindPaused, gone)); n != 0 {
		t.Fatalf("账号删掉了，记录跟着删：%d", n)
	}
}
