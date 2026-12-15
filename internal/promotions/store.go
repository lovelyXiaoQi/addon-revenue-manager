package promotions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"arris/internal/apperr"
	"arris/internal/db"
)

const (
	ActionMaterialSaved = "promotions.material_saved"
	ActionRuleSaved     = "promotions.rule_saved"
)

// Store 只接本地数据库，素材修改和预演都没有网易写入口。
type Store struct {
	DB    *sql.DB
	Now   func() time.Time
	Audit func(context.Context, db.Querier, string, string, any) error
	// Images 限制同时处理宣传图的数量；不填用进程内共享的一个（ImageSlots 个位子）。
	Images *ImageGate
}

type Editor struct {
	UserID   int64
	All      bool
	MemberID *int64
}

type Account struct {
	ID    int64  `json:"id"`
	Label string `json:"label"`
}

// 只有负责人素材权限的用户只列出自己实际能维护的账号。查询权限另由 API 判断。
func (s *Store) Accounts(ctx context.Context, all bool, member *int64) ([]Account, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT a.id,a.label FROM netease_accounts a
		WHERE a.is_active=1 AND (? OR EXISTS(
		  SELECT 1 FROM components c JOIN listings pe ON pe.component_id=c.id AND pe.platform='pe'
		  WHERE c.account_id=a.id AND c.owner_member_id=?))
		ORDER BY a.sort_order,a.id`, all, member)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		var a Account
		if err := rows.Scan(&a.ID, &a.Label); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

type entry struct {
	Material
	pc     string
	absent bool
}

// 用同一个查询读取素材列表、编辑器和预演。先按账号、组件、负责人过滤，再取版本和图片元数据。
// 不拉取图片字节。没有素材的组件给出版本 0、不参与的空白草稿。
func entries(ctx context.Context, q db.Querier, e Editor, account, component, version int64) ([]entry, error) {
	rows, err := q.QueryContext(ctx, `SELECT c.id, c.name, pe.item_id, COALESCE(pc.item_id,''), pe.missing_since IS NOT NULL,
		COALESCE(m.version,0), COALESCE(m.item_id,pe.item_id), COALESCE(m.updated_at,0),
		COALESCE(m.mode,'off'), COALESCE(m.feature,''), COALESCE(m.activity,''), COALESCE(m.update_text,''),
		COALESCE(m.extra,''), COALESCE(m.regular,0), COALESCE(m.valid_from,''), COALESCE(m.valid_until,''),
		COALESCE(m.overrides,'[]'), COALESCE(m.image_confirmed,0), COALESCE(i.sha256,''), COALESCE(i.format,''),
		COALESCE(i.width,0),COALESCE(i.height,0),COALESCE(i.size,0),COALESCE(i.normalized,0),
		COALESCE(src.sha256,''),COALESCE(src.format,''),COALESCE(src.width,0),COALESCE(src.height,0),COALESCE(src.size,0),
		COALESCE(src.normalized,0),COALESCE(m.crop,'')
	FROM components c
	JOIN netease_accounts a ON a.id=c.account_id AND a.is_active=1
	JOIN listings pe ON pe.component_id=c.id AND pe.platform='pe'
	LEFT JOIN listings pc ON pc.component_id=c.id AND pc.platform='pc'
	LEFT JOIN promotion_materials m ON m.component_id=c.id AND m.version=COALESCE(NULLIF(?,0),
		(SELECT MAX(v.version) FROM promotion_materials v WHERE v.component_id=c.id))
	LEFT JOIN promotion_images i ON i.sha256=m.image_sha256
	LEFT JOIN promotion_images src ON src.sha256=m.source_sha256
	WHERE c.account_id=? AND (?=0 OR c.id=?) AND (? OR c.owner_member_id=?)
	ORDER BY c.id`, version, account, component, component, e.All, e.MemberID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []entry{}
	for rows.Next() {
		var r entry
		var item, overrides string
		var info, source ImageInfo
		var crop string
		if err := rows.Scan(&r.ComponentID, &r.Name, &r.ItemID, &r.pc, &r.absent, &r.Version, &item, &r.UpdatedAt,
			&r.Mode, &r.Feature, &r.Activity, &r.Update, &r.Extra, &r.Regular, &r.ValidFrom, &r.ValidUntil, &overrides, &r.ImageConfirmed,
			&info.SHA256, &info.Format, &info.Width, &info.Height, &info.Size, &info.Normalized,
			&source.SHA256, &source.Format, &source.Width, &source.Height, &source.Size, &source.Normalized, &crop); err != nil {
			return nil, err
		}
		if version != 0 && r.Version != version {
			return nil, apperr.NotFound("素材版本")
		}
		if r.ItemID != item {
			return nil, apperr.New(http.StatusConflict, "promotion_item_changed", "素材对应的手机版作品已变更")
		}
		if err := json.Unmarshal([]byte(overrides), &r.Overrides); err != nil {
			return nil, err
		}
		r.WeekScope = r.scope()
		r.Regular = r.WeekScope != "selected"
		if info.SHA256 != "" {
			r.Image = &info
		}
		if source.SHA256 != "" {
			r.Source = &source
			if err := json.Unmarshal([]byte(crop), &r.Crop); err != nil {
				return nil, err
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func one(ctx context.Context, q db.Querier, e Editor, account, component, version int64) (*Material, error) {
	if account <= 0 || component <= 0 || version < 0 {
		return nil, apperr.NotFound("推广组件")
	}
	rows, err := entries(ctx, q, e, account, component, version)
	if err != nil {
		return nil, err
	}
	if len(rows) != 1 {
		return nil, apperr.NotFound("推广组件")
	}
	return &rows[0].Material, nil
}

func (s *Store) List(ctx context.Context, e Editor, account int64) ([]MaterialSummary, error) {
	rows, err := entries(ctx, s.DB, e, account, 0, 0)
	if err != nil {
		return nil, err
	}
	out := make([]MaterialSummary, 0, len(rows))
	for _, r := range rows {
		m := r.summary()
		if r.absent {
			m.Missing = append(m.Missing, "手机版上架项已失联")
			m.BaseReady = false
			m.ReadyWeeks = []string{}
		}
		out = append(out, m)
	}
	return out, nil
}

func (s *Store) Get(ctx context.Context, e Editor, account, component, version int64) (*Material, error) {
	return one(ctx, s.DB, e, account, component, version)
}

// Picture 是素材编辑器里的一张宣传图：成图，original 为真时是源图（没有源图时也是成图）。权限同读素材。
func (s *Store) Picture(ctx context.Context, e Editor, account, component, version int64, original bool, skip func(string) bool) (*Picture, error) {
	m, err := one(ctx, s.DB, e, account, component, version)
	if err != nil {
		return nil, err
	}
	if m.Image == nil {
		return nil, apperr.NotFound("宣传图")
	}
	if original && m.Source != nil {
		return s.picture(ctx, *m.Source, false, skip)
	}
	return s.picture(ctx, *m.Image, true, skip)
}

// ReviewPicture 是核对单里那一版的成图：给有申请权限的人看，不按素材负责人过滤（核对单本来就列着这一版的图文）。
func (s *Store) ReviewPicture(ctx context.Context, account, component, version int64, skip func(string) bool) (*Picture, error) {
	if version <= 0 {
		return nil, apperr.NotFound("宣传图")
	}
	m, err := one(ctx, s.DB, Editor{All: true}, account, component, version)
	if err != nil {
		return nil, err
	}
	if m.Image == nil {
		return nil, apperr.NotFound("宣传图")
	}
	return s.picture(ctx, *m.Image, true, skip)
}

func (s *Store) Save(ctx context.Context, e Editor, account, component int64, in SaveInput, file *Upload) (*Material, error) {
	if in.Version < 0 || in.ImageVersion < 0 || in.ImageVersion > in.Version {
		return nil, badInput("素材版本不对")
	}
	if err := in.prepare(); err != nil {
		return nil, err
	}
	var prepared *preparedImage
	var err error
	if (in.ImageAction == "replace") != (file != nil) || in.ImageAction != "keep" && in.ImageVersion != 0 {
		return nil, badInput("宣传图操作与文件不一致")
	}
	switch in.ImageAction {
	case "replace":
		prepared, err = file.prepare(ctx, s.gate(), in.Crop)
	case "keep":
		if in.Crop != nil {
			version := in.ImageVersion
			if version == 0 {
				version = in.Version
			}
			prepared, err = s.recrop(ctx, e, account, component, version, in.Crop)
		}
	case "remove":
		if in.Crop != nil {
			return nil, badInput("移除图片时不能裁剪")
		}
	default:
		return nil, badInput("宣传图操作不对")
	}
	if err != nil {
		return nil, err
	}
	weeks, err := json.Marshal(in.Overrides)
	if err != nil {
		return nil, err
	}
	var out *Material
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		// 负责人、上架项和版本在写事务中重查，修改过的表单不会被旧页面覆盖。
		m, err := one(ctx, tx, e, account, component, 0)
		if err != nil {
			return err
		}
		if m.Version != in.Version || m.ItemID != in.ItemID {
			return conflict()
		}
		now := s.Now().Unix()
		var info, source *ImageInfo
		var crop *Crop
		if prepared != nil {
			info, source, crop = &prepared.banner.info, &prepared.source.info, &prepared.crop
			if err := prepared.banner.save(ctx, tx, now); err != nil {
				return err
			}
			if err := prepared.source.save(ctx, tx, now); err != nil {
				return err
			}
		} else if in.ImageAction == "keep" {
			// 历史图片只能通过同一件作品的历史版本引用。客户端不能提交其他组件的图片哈希。
			src := m
			if in.ImageVersion > 0 && in.ImageVersion != m.Version {
				src, err = one(ctx, tx, e, account, component, in.ImageVersion)
				if err != nil {
					return err
				}
			}
			info, source, crop = src.Image, src.Source, src.Crop
		}
		var hash *string
		if info != nil {
			hash = &info.SHA256
		} else if in.ImageConfirmed {
			return badInput("还没有宣传图")
		}
		var srcHash, cropJSON *string
		if source != nil && crop != nil {
			raw, err := json.Marshal(crop)
			if err != nil {
				return err
			}
			saved := string(raw)
			srcHash, cropJSON = &source.SHA256, &saved
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO promotion_materials (component_id,account_id,version,item_id,
			mode,feature,activity,update_text,extra,regular,valid_from,valid_until,overrides,image_sha256,image_confirmed,updated_by,updated_at,source_sha256,crop)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, component, account, m.Version+1, m.ItemID, in.Mode, in.Feature, in.Activity, in.Update,
			in.Extra, in.Regular, in.ValidFrom, in.ValidUntil, string(weeks), hash, in.ImageConfirmed, e.UserID, now, srcHash, cropJSON)
		if err != nil {
			return err
		}
		m.Version++
		m.Draft, m.Image, m.UpdatedAt = in.Draft, info, now
		m.Source, m.Crop = source, crop
		out = m
		return s.Audit(ctx, tx, ActionMaterialSaved, strconv.FormatInt(component, 10), map[string]any{
			"account_id": account, "version": m.Version, "mode": m.Mode, "has_image": m.Image != nil, "weeks": len(m.Overrides),
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func ruleFor(ctx context.Context, q db.Querier, account int64) (Rule, error) {
	var r Rule
	err := q.QueryRowContext(ctx, `SELECT version,weekly_cap,lead_weeks,weekday,run_time FROM promotion_rules WHERE account_id=?`, account).
		Scan(&r.Version, &r.WeeklyCap, &r.LeadWeeks, &r.Weekday, &r.RunTime)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultRule(), nil
	}
	if err != nil {
		return Rule{}, err
	}
	if err := r.validate(); err != nil {
		return Rule{}, fmt.Errorf("排期参数不正确: %w", err)
	}
	return r, nil
}

func (s *Store) SaveRule(ctx context.Context, e Editor, account int64, r Rule) (Rule, error) {
	if !e.All {
		return Rule{}, apperr.Forbidden()
	}
	if err := r.validate(); err != nil {
		return Rule{}, err
	}
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var active bool
		err := tx.QueryRowContext(ctx, `SELECT is_active FROM netease_accounts WHERE id=?`, account).Scan(&active)
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("网易账号")
		}
		if err != nil {
			return err
		}
		if !active {
			return apperr.New(http.StatusConflict, "netease_unavailable", "网易账号已停用")
		}
		if err := s.saveRuleIn(ctx, tx, e.UserID, account, &r); err != nil {
			return err
		}
		// 单独修改预演参数时，旧授权不得跟着新规则自动发送。
		return s.pauseIn(ctx, tx, account, "排期规则已修改，请重新授权")
	})
	if err != nil {
		return Rule{}, err
	}
	return r, nil
}

func (s *Store) saveRuleIn(ctx context.Context, tx *sql.Tx, userID, account int64, r *Rule) error {
	current, err := ruleFor(ctx, tx, account)
	if err != nil {
		return err
	}
	if current.Version != r.Version {
		return conflict()
	}
	r.Version++
	_, err = tx.ExecContext(ctx, `INSERT INTO promotion_rules(account_id,version,weekly_cap,lead_weeks,weekday,run_time,updated_by,updated_at)
			VALUES (?,?,?,?,?,?,?,?) ON CONFLICT(account_id) DO UPDATE SET version=excluded.version,weekly_cap=excluded.weekly_cap,
			lead_weeks=excluded.lead_weeks,weekday=excluded.weekday,run_time=excluded.run_time,
			updated_by=excluded.updated_by,updated_at=excluded.updated_at`, account, r.Version, r.WeeklyCap, r.LeadWeeks, r.Weekday, r.RunTime, userID, s.Now().Unix())
	if err != nil {
		return err
	}
	return s.Audit(ctx, tx, ActionRuleSaved, strconv.FormatInt(account, 10), *r)
}
