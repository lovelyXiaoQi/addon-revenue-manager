package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// 库是不是这个平台的（应用标识）。
//
// SQLite 的 user_version 由应用自己定义，别的程序的库（哪怕表名和这里的几张一样）都可能有一个
// "看起来对"的结构版本；拿它当这个平台的库照常迁移，就把别人的库改成了一个混着两套表的库。迁移 0008 起库头写着这个
// 平台的应用标识（PRAGMA application_id = ApplicationID），init 新建的库直接带着它。打开已有的库之前（db-check、serve、
// user 各子命令、backup、reset-encrypted、init、迁移本身）都用 Identify 核对：
//
//   - 应用标识是 ApplicationID：这个平台的库；
//   - 应用标识是别的非 0 值：别的程序的库，拒绝；
//   - 应用标识是 0（0008 之前的库，或者别的程序的库）：结构版本 0 而且一张表都没有的是空库（新建用）；结构版本不是正数、
//     0 却已经有表、不小于 0008 的、或者那个版本该有的核心表（coreTables）不全的，拒绝。
//
// 拒绝时什么都不改（不迁移、不写应用标识）。

// ApplicationID 是这个平台的库头里的应用标识：ASCII 的 "ARRS"。
const ApplicationID = 0x41525253

// identityVersion 是写入应用标识的迁移编号（0008）：从它起这个平台的库一定带着应用标识。
const identityVersion = 8

// ErrForeignDatabase 表示库不是这个平台的（Identify）。
var ErrForeignDatabase = errors.New("不是这个平台的数据库")

// coreTables 是各结构版本起这个平台的库一定有的表（since 是加上它们的迁移编号）。没有应用标识的库按它核对。
var coreTables = []struct {
	since  int
	tables []string
}{
	{1, []string{"users", "sessions", "audit_log", "members", "netease_accounts", "components", "listings", "share_sets",
		"share_entries", "flow_daily", "sync_state", "periods", "period_accounts", "period_records", "period_shares", "payments",
		"settings"}},
	{3, []string{"flow_disputes"}},
	{4, []string{"payment_requests", "item_list_checks"}},
	{6, []string{"qq_bindings", "qq_bind_codes"}},
	{7, []string{"flow_dispute_links"}},
}

// ApplicationIDOf 读库头里的应用标识（PRAGMA application_id）。
func ApplicationIDOf(ctx context.Context, q Querier) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, "PRAGMA application_id").Scan(&id)
	return id, err
}

// Identify 核对 q 是不是这个平台的库（规则见文件开头），返回结构版本：0 是一张表都没有的空库。不是这个平台的库返回包着
// ErrForeignDatabase 的错误，说明里写着原因。只读，不改动库。
func Identify(ctx context.Context, q Querier) (int, error) {
	app, err := ApplicationIDOf(ctx, q)
	if err != nil {
		return 0, err
	}
	v, err := Version(ctx, q)
	if err != nil {
		return 0, err
	}
	foreign := func(format string, args ...any) error {
		return fmt.Errorf("%w（%s）", ErrForeignDatabase, fmt.Sprintf(format, args...))
	}
	if v < 0 {
		return v, foreign("结构版本 %d 不是正数", v)
	}
	switch {
	case app == ApplicationID:
		return v, nil
	case app != 0:
		return v, foreign("库头的应用标识是 %#x", uint32(app))
	}
	tables, err := tableNames(ctx, q)
	if err != nil {
		return v, err
	}
	switch {
	case v == 0 && len(tables) > 0:
		return v, foreign("结构版本是 0，库里已有 %d 张表", len(tables))
	case v == 0:
		return 0, nil
	case v >= identityVersion:
		return v, foreign("结构版本 %d，库头没有应用标识", v)
	}
	var missing []string
	for _, c := range coreTables {
		if c.since > v {
			break
		}
		for _, name := range c.tables {
			if !tables[name] {
				missing = append(missing, name)
			}
		}
	}
	if len(missing) > 0 {
		shown := missing
		if len(shown) > 3 {
			shown = shown[:3]
		}
		return v, foreign("结构版本 %d 该有的表缺 %d 张：%s", v, len(missing), strings.Join(shown, "、"))
	}
	return v, nil
}

// tableNames 是库里的表（不含 SQLite 自己的）。
func tableNames(ctx context.Context, q Querier) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}
