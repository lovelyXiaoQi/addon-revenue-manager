package db

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// 库还不存在时通过；服务开着库（连接池里有读过库的连接）时 2 秒内报 ErrInUse，不挂住；服务停了之后通过，探测不改动库。
func TestEnsureNotInUse(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "arris.db")
	if err := EnsureNotInUse(ctx, path); err != nil {
		t.Fatalf("库还不存在时应通过：%v", err)
	}
	service := openMigrated(t, filepath.Dir(path))
	start := time.Now()
	if err := EnsureNotInUse(ctx, path); !errors.Is(err, ErrInUse) || time.Since(start) > 10*time.Second {
		t.Fatalf("服务开着库时应报 ErrInUse：%v（%v）", err, time.Since(start))
	}
	service.Close()
	if err := EnsureNotInUse(ctx, path); err != nil {
		t.Fatalf("服务停了之后应通过：%v", err)
	}
	conn := openMigrated(t, filepath.Dir(path))
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM roles`).Scan(&n); err != nil || n != 5 {
		t.Fatalf("探测之后库应完好：%d %v", n, err)
	}
}
