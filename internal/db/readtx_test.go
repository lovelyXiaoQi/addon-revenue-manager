package db

import (
	"context"
	"database/sql"
	"testing"
)

// ReadTx 里的各次查询看到同一个快照：中途另一个连接写入并提交了，事务里看不到；写入也不被这个读事务挡住。
func TestReadTxSeesOneSnapshot(t *testing.T) {
	conn := openMigrated(t, t.TempDir())
	ctx := context.Background()
	count := func(q Querier) int {
		t.Helper()
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM members`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := conn.Exec(`INSERT INTO members (name, created_at, updated_at) VALUES ('甲', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	err := ReadTx(ctx, conn, func(tx *sql.Tx) error {
		if n := count(tx); n != 1 {
			t.Fatalf("事务里第一次读：%d", n)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO members (name, created_at, updated_at) VALUES ('乙', 0, 0)`); err != nil {
			t.Fatalf("读事务不该挡住写：%v", err)
		}
		if n := count(tx); n != 1 {
			t.Fatalf("事务里第二次读应仍是同一个快照：%d", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := count(conn); n != 2 {
		t.Fatalf("事务结束以后：%d", n)
	}
}
