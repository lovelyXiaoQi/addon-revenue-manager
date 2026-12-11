package catalog

import (
	"context"
	"database/sql"
	"testing"

	"arris/internal/bjtime"
)

// 设置人的显示名：取账号现在的显示名；没记设置人的、账号已经删掉的不在结果里；一次查询带出多套。
func TestShareCreatorNames(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	user := func(username, display string) int64 {
		t.Helper()
		res, err := conn.Exec(`INSERT INTO users (username, display_name, password_hash, created_at, updated_at)
			VALUES (?, ?, 'x', 0, 0)`, username, display)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	alice, bob := user("alice", "财务甲"), user("bob", "管理员乙")
	m, err := s.CreateMember(ctx, "成员", nil)
	if err != nil {
		t.Fatal(err)
	}
	component := ensure(t, s, addAccount(t, conn, "账号 1"), PlatformPE, itemGear, "齿轮工坊").ComponentID
	set := func(day string, by *int64) int64 {
		t.Helper()
		v, err := s.SetShares(ctx, component, bjtime.Day(day), []ShareInput{{MemberID: m.ID, RatioBps: 10000}}, "", by)
		if err != nil {
			t.Fatal(err)
		}
		return v.ID
	}
	byAlice, byBob, bySystem, byGone := set("2026-01-01", &alice), set("2026-02-01", &bob), set("2026-03-01", nil), set("2026-04-01", &bob)

	got, err := s.ShareCreatorNames(ctx, []int64{byAlice, byBob, bySystem, byGone, 99999})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[byAlice] != "财务甲" || got[byBob] != "管理员乙" || got[byGone] != "管理员乙" {
		t.Fatalf("%v", got)
	}
	if _, ok := got[bySystem]; ok {
		t.Fatal("没记设置人的不该有名字")
	}

	// 改了显示名就跟着变；账号删掉以后（created_by 置空）就没有名字了。
	if _, err := conn.Exec(`UPDATE users SET display_name = '财务甲（离职）' WHERE id = ?`, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`DELETE FROM users WHERE id = ?`, bob); err != nil {
		t.Fatal(err)
	}
	got, err = s.ShareCreatorNames(ctx, []int64{byAlice, byBob, byGone})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[byAlice] != "财务甲（离职）" {
		t.Fatalf("改名、删账号之后：%v", got)
	}
	var createdBy sql.NullInt64
	if err := conn.QueryRow(`SELECT created_by FROM share_sets WHERE id = ?`, byBob).Scan(&createdBy); err != nil || createdBy.Valid {
		t.Fatalf("删掉的账号应置空：%v %v", createdBy, err)
	}

	if got, err := s.ShareCreatorNames(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("没给 ID：%v %v", got, err)
	}
}
