package brand

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"arris/internal/apperr"
	"arris/internal/db"
)

// 审计动作（对象都是空串）。
const (
	// ActionUpdated：改了团队名称，详情 {from, to}（改前、改后；改前没设过是 ""）。
	ActionUpdated = "settings.brand_updated"
	// ActionIconUpdated：传了新图标，详情 {width, height, bytes, version}（规范化以后的），不记图片内容。
	ActionIconUpdated = "settings.brand_icon_updated"
	// ActionIconRemoved：回到默认图标，详情 {version}（去掉的那一份的版本号）。本来就是默认图标时不写。
	ActionIconRemoved = "settings.brand_icon_removed"
	// ActionAccentUpdated：改了界面主色，详情 {from, to}（"" 是默认那一套）。和现在一样时不写。
	ActionAccentUpdated = "settings.brand_accent_updated"
)

// AuditFunc 是审计回调（同 catalog.AuditFunc）：在修改所在的事务 q 里写一行审计，操作人取自 ctx。
type AuditFunc func(ctx context.Context, q db.Querier, action, target string, detail any) error

// Store 读写团队名称和图标。图标的字节按版本号缓存：每次取图标只读一下库里的版本号，版本没变就用缓存，别的进程（命令行）改了
// 也马上看得到。
type Store struct {
	DB    *sql.DB
	Now   func() time.Time
	Audit AuditFunc

	mu    sync.Mutex
	cache struct {
		version string
		data    []byte
	}
}

func (s *Store) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s *Store) audit(ctx context.Context, q db.Querier, action string, detail any) error {
	if s.Audit == nil {
		return nil
	}
	return s.Audit(ctx, q, action, "", detail)
}

// Info 是现在的名称、图标版本号和界面主色（没设过名称是 ""，没传过图标时 CustomIcon 为假、版本号是 DefaultIconVersion()，
// 没设过主色是 ""）。
func (s *Store) Info(ctx context.Context) (Info, error) { return infoIn(ctx, s.DB) }

func infoIn(ctx context.Context, q db.Querier) (Info, error) {
	var name, accent string
	var version sql.NullString
	err := q.QueryRowContext(ctx, `SELECT name, icon_version, accent FROM brand WHERE id = 1`).Scan(&name, &version, &accent)
	if errors.Is(err, sql.ErrNoRows) {
		return Info{IconVersion: DefaultIconVersion()}, nil
	}
	if err != nil {
		return Info{}, err
	}
	if !version.Valid {
		return Info{Name: name, IconVersion: DefaultIconVersion(), Accent: accent}, nil
	}
	return Info{Name: name, IconVersion: version.String, CustomIcon: true, Accent: accent}, nil
}

// Icon 是现在的图标（PNG）和它的版本号：没传过时是 DefaultIcon() 和 DefaultIconVersion()。返回的字节调用方不要改。
func (s *Store) Icon(ctx context.Context) (data []byte, version string, err error) {
	info, err := s.Info(ctx)
	if err != nil {
		return nil, "", err
	}
	if !info.CustomIcon {
		return DefaultIcon(), DefaultIconVersion(), nil
	}
	s.mu.Lock()
	if s.cache.version == info.IconVersion {
		data = s.cache.data
	}
	s.mu.Unlock()
	if data != nil {
		return data, info.IconVersion, nil
	}
	var stored sql.NullString
	err = s.DB.QueryRowContext(ctx, `SELECT icon_png, icon_version FROM brand WHERE id = 1`).Scan(&data, &stored)
	switch {
	case errors.Is(err, sql.ErrNoRows) || err == nil && (data == nil || !stored.Valid):
		return DefaultIcon(), DefaultIconVersion(), nil // 两次读之间被删掉了
	case err != nil:
		return nil, "", err
	}
	s.mu.Lock()
	s.cache.version, s.cache.data = stored.String, data
	s.mu.Unlock()
	return data, stored.String, nil
}

// byOf 是 updated_by 的值：0 表示不是某个账号做的。
func byOf(by int64) sql.NullInt64 { return sql.NullInt64{Int64: by, Valid: by != 0} }

// SetName 改团队名称（by 是操作人的账号编号）。名称先按 CheckName 检查，不合规 400 invalid_input。和现在的一样时什么都不写。
// 审计 settings.brand_updated。
func (s *Store) SetName(ctx context.Context, raw string, by int64) (Info, error) {
	name, problem := CheckName(raw)
	if problem != "" {
		return Info{}, apperr.BadRequest("invalid_input", "团队名称"+problem)
	}
	var out Info
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		before, err := infoIn(ctx, tx)
		if err != nil {
			return err
		}
		out = before
		out.Name = name
		if before.Name == name {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO brand (id, name, updated_at, updated_by) VALUES (1, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET name = excluded.name, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
			name, s.now().Unix(), byOf(by)); err != nil {
			return err
		}
		return s.audit(ctx, tx, ActionUpdated, map[string]any{"from": before.Name, "to": name})
	})
	return out, err
}

// SetIcon 换图标：raw 是上传的文件本身，按 Normalize 检查、重新编码成 PNG 后存库。审计 settings.brand_icon_updated（宽高、
// 规范化后的字节数、新版本号，不记图片内容）。和现在的是同一份（版本号一样）时照常写审计。
func (s *Store) SetIcon(ctx context.Context, raw []byte, by int64) (Info, error) {
	n, err := Normalize(raw)
	if err != nil {
		return Info{}, err
	}
	var out Info
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		before, err := infoIn(ctx, tx)
		if err != nil {
			return err
		}
		out = before
		out.IconVersion, out.CustomIcon = n.Version, true
		if _, err := tx.ExecContext(ctx, `INSERT INTO brand (id, icon_png, icon_version, icon_width, icon_height, updated_at, updated_by)
			VALUES (1, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET icon_png = excluded.icon_png, icon_version = excluded.icon_version,
				icon_width = excluded.icon_width, icon_height = excluded.icon_height,
				updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
			n.PNG, n.Version, n.Width, n.Height, s.now().Unix(), byOf(by)); err != nil {
			return err
		}
		return s.audit(ctx, tx, ActionIconUpdated, map[string]any{"width": n.Width, "height": n.Height, "bytes": len(n.PNG),
			"version": n.Version})
	})
	if err != nil {
		return Info{}, err
	}
	s.mu.Lock()
	s.cache.version, s.cache.data = n.Version, n.PNG
	s.mu.Unlock()
	return out, nil
}

// RemoveIcon 回到默认图标，审计 settings.brand_icon_removed（详情是去掉的版本号）；本来就是默认图标时照常回答，什么都不写。
func (s *Store) RemoveIcon(ctx context.Context, by int64) (Info, error) {
	var out Info
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		before, err := infoIn(ctx, tx)
		if err != nil {
			return err
		}
		out = before
		out.IconVersion, out.CustomIcon = DefaultIconVersion(), false
		if !before.CustomIcon {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE brand SET icon_png = NULL, icon_version = NULL, icon_width = NULL,
			icon_height = NULL, updated_at = ?, updated_by = ? WHERE id = 1`, s.now().Unix(), byOf(by)); err != nil {
			return err
		}
		return s.audit(ctx, tx, ActionIconRemoved, map[string]any{"version": before.IconVersion})
	})
	return out, err
}

// SetAccent 改界面主色（by 是操作人的账号编号）："" 回到默认那一套，"#RRGGBB" 大小写都收、存成小写；别的 400 invalid_input
// （CheckAccent）。和现在的一样时什么都不写。审计 settings.brand_accent_updated（{from, to}，"" 是默认）。
func (s *Store) SetAccent(ctx context.Context, raw string, by int64) (Info, error) {
	accent, problem := CheckAccent(raw)
	if problem != "" {
		return Info{}, apperr.BadRequest("invalid_input", "界面主色"+problem)
	}
	var out Info
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		before, err := infoIn(ctx, tx)
		if err != nil {
			return err
		}
		out = before
		out.Accent = accent
		if before.Accent == accent {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO brand (id, accent, updated_at, updated_by) VALUES (1, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET accent = excluded.accent, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
			accent, s.now().Unix(), byOf(by)); err != nil {
			return err
		}
		return s.audit(ctx, tx, ActionAccentUpdated, map[string]any{"from": before.Accent, "to": accent})
	})
	return out, err
}
