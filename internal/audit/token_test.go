package audit

import (
	"testing"
	"time"

	"arris/internal/db/dbtest"
)

// 经个人访问令牌做的事：记下 token_id，写入时一起存下令牌的名字和前缀；列表带出名字和前缀（arris_pat_ 加存下的 8 位），筛选、
// 翻页照常。不是经令牌的三项都是 null。令牌随账号删掉之后 token_id 置空，名字和前缀照样有（评审 r9 M1）。只给 token_id、不给
// 名字和前缀的写不进去。
func TestRecordAndListTokenID(t *testing.T) {
	conn := dbtest.New(t)
	at := time.Unix(1_800_000_000, 0)
	if _, err := conn.Exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at)
		VALUES (1, 'walter', '小明', 'x', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO access_tokens (id, user_id, name, token_hash, prefix, scopes, created_at, expires_at)
		VALUES (5, 1, '命令行', printf('%064d', 0), 'abcdefgh', '["uploads.write"]', 1, 2)`); err != nil {
		t.Fatal(err)
	}
	uid, tid := int64(1), int64(5)
	if err := Record(t.Context(), conn, Entry{UserID: &uid, Username: "walter", Action: "x", TokenID: &tid, At: at}); err == nil {
		t.Fatal("经令牌的缺名字和前缀应写不进去")
	}
	mustRecord(t, conn, Entry{UserID: &uid, Username: "walter", Action: "uploads.submission_created", Target: "3", TokenID: &tid,
		TokenName: "命令行", TokenShown: "abcdefgh", At: at})
	mustRecord(t, conn, Entry{UserID: &uid, Username: "walter", Action: "uploads.submission_created", Target: "4",
		TokenName: "不该写", TokenShown: "zzzzzzzz", At: at}) // 没有 token_id：名字和前缀不写
	p := list(t, conn, Filter{Action: "uploads.", From: at.Unix(), To: at.Unix() + 1})
	if p.Total != 2 || len(p.Items) != 2 {
		t.Fatalf("列表：%+v", p)
	}
	web, via := p.Items[0], p.Items[1]
	if via.TokenID == nil || *via.TokenID != 5 || *via.TokenName != "命令行" || *via.TokenPrefix != "arris_pat_abcdefgh" || *via.Target != "3" {
		t.Fatalf("经令牌：%+v", via)
	}
	if web.TokenID != nil || web.TokenName != nil || web.TokenPrefix != nil {
		t.Fatalf("网页：%+v", web)
	}
	if p := list(t, conn, Filter{BeforeID: web.ID}); len(p.Items) != 1 || p.Items[0].ID != via.ID {
		t.Fatalf("翻页：%+v", p)
	}
	if _, err := conn.Exec(`DELETE FROM users WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	gone := list(t, conn, Filter{}).Items[1]
	if gone.TokenID != nil || gone.UserID != nil || gone.TokenName == nil || *gone.TokenName != "命令行" ||
		*gone.TokenPrefix != "arris_pat_abcdefgh" || *gone.Username != "walter" {
		t.Fatalf("令牌随账号删掉之后：%+v", gone)
	}
}
