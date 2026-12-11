package pending

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/db/dbtest"
	"arris/internal/flow"
)

// "没有分成比例"的累加：同一个组件两个平台各 2^62 钻，相加不回绕，照提
// （修之前合计回绕成负数，一件都不提）；设了跳过拉取的平台，库里已有的流水照算（结算里也照算，钱会进公账）。
func TestSharesMissingAddsPlatformsExactlyAndCountsSkipped(t *testing.T) {
	ctx := context.Background()
	conn := dbtest.New(t)
	cat := catalog.New(conn)
	fl := flow.NewStore(conn)
	f := &Finder{Catalog: cat, Flow: fl}
	if _, err := conn.Exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, 'A', 'ok', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	add := func(item, platform, relate string, net int64) catalog.Ensured {
		t.Helper()
		var e catalog.Ensured
		err := db.Tx(ctx, conn, func(tx *sql.Tx) error {
			var err error
			e, err = cat.EnsureListing(ctx, tx, 1, platform, catalog.RemoteItem{ItemID: item, Status: "online", RelateItemID: relate})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		d := bjtime.Day("2026-11-01")
		if err := fl.SaveRange(ctx, e.ListingID, d, d, map[bjtime.Day]flow.Totals{d: {OrderCount: 1, GrossDiamonds: net, NetDiamonds: net}}); err != nil {
			t.Fatal(err)
		}
		return e
	}
	huge := add("4600000000000000001", "pe", "", 1<<62)
	add("4690000000000000001", "pc", "4600000000000000001", 1<<62)
	skipped := add("4600000000000000002", "pe", "", 500)
	if err := cat.SetSkipSync(ctx, skipped.ComponentID, "pe", true); err != nil {
		t.Fatal(err)
	}
	components, err := cat.ListComponents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := f.SharesMissing(ctx, components, "2026-12-01")
	if err != nil || fmt.Sprint(ids) != fmt.Sprint([]int64{huge.ComponentID, skipped.ComponentID}) {
		t.Fatalf("%v %v", ids, err)
	}
}
