package qqchan

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"time"

	"arris/internal/apperr"
	"arris/internal/audit"
	"arris/internal/db"
	"arris/internal/notify"
)

// errNotRunning：机器人停用了，或者 AppSecret 用不了（运行时没在用这份配置）。
func errNotRunning() error {
	return apperr.New(http.StatusConflict, "qq_not_running", "QQ 机器人未运行")
}

// 目标群：见包说明。群确认码和 qqcmd 的绑定码一样：密码学随机的 TargetCodeDigits 位数字、TargetCodeTTL 内有效、库里只存
// 带服务器密钥的摘要、用一次就删；同一时间只有一个（重新生成就替换）；猜错 TargetCodeFailures 次作废（不管是谁猜的：
// 码在网页上生成、本来就只该有一个人在用）。只认完整的"确认群 <8 位数字>"：别的说法（"确认群里……"、码的位数不对）不是
// 确认群的指令，不算猜错。机器人停用、AppSecret 用不了（运行时没在用这份配置）时不生成：那时码不可能被确认。码在群里是明文，别的群的人看到后抢先发出去也只能把那个群（他得是群主或管理员）
// 确认成目标群——网页上看得到目标群换了、什么时候换的，可以重新确认。

// 目标群的状态（Status.Target.State）。
const (
	TargetNone        = "none"        // 没确认过
	TargetConfirmed   = "confirmed"   // 已确认
	TargetUnavailable = "unavailable" // 腾讯说机器人不在群里、被禁言（再有一次成功的回复就回到已确认）
	TargetRemoved     = "removed"     // 机器人被移出了群：等于未确认，要重新确认
)

// 群里"确认群"的回复：要人做下一步的写明去哪做、发什么（平台网页上的叫法同「通知设置」页的「QQ 机器人」区块）。
const (
	textTargetConfirmed = "已确认为通知群；成员发「帮助」看怎么绑定平台账号"
	// textTargetRouted：确认成功、有启用的 QQ 渠道（这次自动建的，或原来就有的）时的那一句。
	textTargetRouted    = "已确认为通知群，平台的通知会发到本群；成员发「帮助」看怎么绑定平台账号"
	textTargetBadCode   = "确认码无效（不对、过期或已用过，5 分钟内有效）。在平台网页「通知设置」的「QQ 机器人」里重新生成群确认码" // 不对、过期、用过：同一句
	textTargetNeedAdmin = "需要群主或管理员＠机器人发「确认群 码」"
)

// TargetCode 是刚生成的群确认码：明文只在这里出现一次。
type TargetCode struct {
	Code      string
	ExpiresAt int64 // Unix 秒
}

// target 是 qq_target 的一行。
type target struct {
	group       string
	state       string
	confirmedAt int64
	problem     string
	problemCode int64
	problemAt   int64
	// 主动发言授权最近一次确定的结果（grant.go；迁移 0011）：grantState 为空是没查到过。
	grantState       string
	grantCheckedAt   int64
	grantDeniedSince int64
}

func loadTarget(ctx context.Context, q db.Querier, appID string) (*target, error) {
	var t target
	var problem, grant sql.NullString
	var code, at, checked, denied sql.NullInt64
	err := q.QueryRowContext(ctx,
		`SELECT group_id, state, confirmed_at, problem, problem_code, problem_at, grant_state, grant_checked_at, grant_denied_since
		 FROM qq_target WHERE app_id = ?`, appID).
		Scan(&t.group, &t.state, &t.confirmedAt, &problem, &code, &at, &grant, &checked, &denied)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t.problem, t.problemCode, t.problemAt = problem.String, code.Int64, at.Int64
	t.grantState, t.grantCheckedAt, t.grantDeniedSince = grant.String, checked.Int64, denied.Int64
	return &t, nil
}

// routes：群 group 是不是目标群（已确认或暂时不可用；被移出的不算）。
func (t *target) routes(group string) bool {
	return t != nil && t.group == group && (t.state == TargetConfirmed || t.state == TargetUnavailable)
}

// NewTargetCode 给 actor（有 settings.notify 的人，由接口层检查）生成一个群确认码，替换掉之前的。审计 ActionTargetCodeCreated
// （详情只有到期时刻）。错误：409 qq_not_configured（还没配置机器人）、qq_not_running（停用了，或者 AppSecret 用不了：这时码
// 不可能被确认；检查在任何写入之前）。
func (r *Runtime) NewTargetCode(ctx context.Context, actor Actor) (*TargetCode, error) {
	now := r.now()
	expires := now.Add(TargetCodeTTL).Unix()
	var out *TargetCode
	err := db.Tx(ctx, r.d.DB, func(tx *sql.Tx) error {
		var appID string
		var enabled bool
		var enc sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT app_id, enabled, secret_enc FROM qq_bot WHERE id = 1`).Scan(&appID, &enabled, &enc)
		if errors.Is(err, sql.ErrNoRows) {
			return errNotConfigured()
		}
		if err != nil {
			return err
		}
		if !enabled || !enc.Valid {
			return errNotRunning()
		}
		if raw, err := r.d.Box.Decrypt(enc.String, notify.PurposeChannel); err != nil || len(raw) == 0 {
			return errNotRunning()
		}
		code, err := newDigits(TargetCodeDigits)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM qq_target_codes`); err != nil { // 同一时间只有一个
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO qq_target_codes (app_id, user_id, digest, failures, created_at, expires_at) VALUES (?, ?, ?, 0, ?, ?)`,
			appID, actor.UserID, r.d.Box.Digest(code, purposeTargetCode), now.Unix(), expires); err != nil {
			return err
		}
		out = &TargetCode{Code: code, ExpiresAt: expires}
		return audit.Record(ctx, tx, audit.Entry{UserID: nullable(actor.UserID), Username: actor.Username, Action: ActionTargetCodeCreated,
			Detail: map[string]int64{"expires_at": expires}, IP: actor.IP, At: now})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// confirmTarget 处理"确认群 <码>"（code 是格式正确的 8 位数字）：码对、发送者是群主或管理员时，这个群成为目标群。码不对的算
// 一次失败（到上限作废）；码对了而发送者不是群主或管理员时不算失败、码不作废。换成了别的群时，这个群的授权状态从头查。
// 确认成功时还没有 QQ 渠道的，在同一个事务里建一个（notify.EnsureQQChannel：启用、默认类别；已经有的不动；只在这一刻建，
// 启动时不补建）。返回群里的回复、确认成没成、这次建没建渠道。
func (r *Runtime) confirmTarget(ctx context.Context, appID string, t task, code string) (reply string, confirmed, created bool, err error) {
	now := r.now()
	err = db.Tx(ctx, r.d.DB, func(tx *sql.Tx) error {
		reply, confirmed, created = textTargetBadCode, false, false
		if _, err := tx.ExecContext(ctx, `DELETE FROM qq_target_codes WHERE expires_at <= ?`, now.Unix()); err != nil {
			return err
		}
		var userID, failures int64
		var digest string
		err := tx.QueryRowContext(ctx, `SELECT user_id, digest, failures FROM qq_target_codes WHERE app_id = ?`, appID).
			Scan(&userID, &digest, &failures)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if r.d.Box.Digest(code, purposeTargetCode) != digest {
			if failures+1 >= TargetCodeFailures {
				_, err = tx.ExecContext(ctx, `DELETE FROM qq_target_codes WHERE app_id = ?`, appID)
			} else {
				_, err = tx.ExecContext(ctx, `UPDATE qq_target_codes SET failures = failures + 1 WHERE app_id = ?`, appID)
			}
			return err
		}
		if t.role != "owner" && t.role != "admin" {
			reply = textTargetNeedAdmin
			return nil
		}
		prev, err := loadTarget(ctx, tx, appID)
		if err != nil {
			return err
		}
		replaced := prev != nil && prev.group != t.group
		if replaced {
			// 换成了别的群：旧群的锚点不再用，旧积压不转到新的群。
			if _, err := tx.ExecContext(ctx, `UPDATE qq_anchors SET pushable = 0 WHERE app_id = ? AND group_id <> ?`, appID, t.group); err != nil {
				return err
			}
			if _, err := r.d.Notify.ExpireQQHeld(ctx, tx); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO qq_target (app_id, group_id, state, confirmed_at, confirmed_by) VALUES (?, ?, 'confirmed', ?, ?)
			 ON CONFLICT (app_id) DO UPDATE SET group_id = excluded.group_id, state = 'confirmed', confirmed_at = excluded.confirmed_at,
			   confirmed_by = excluded.confirmed_by, problem = NULL, problem_code = NULL, problem_at = NULL,
			   grant_state = CASE WHEN qq_target.group_id = excluded.group_id THEN qq_target.grant_state END,
			   grant_checked_at = CASE WHEN qq_target.group_id = excluded.group_id THEN qq_target.grant_checked_at END,
			   grant_denied_since = CASE WHEN qq_target.group_id = excluded.group_id THEN qq_target.grant_denied_since END`,
			appID, t.group, now.Unix(), userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM qq_target_codes WHERE app_id = ?`, appID); err != nil {
			return err
		}
		_, active, made, err := r.d.Notify.EnsureQQChannel(ctx, tx, notify.QQChannelAutoSource)
		if err != nil {
			return err
		}
		reply, confirmed, created = textTargetConfirmed, true, made
		if active {
			reply = textTargetRouted
		}
		// 审计：谁的码、换没换群、顺带建没建 QQ 渠道；没有群的编号和码。
		return audit.Record(ctx, tx, audit.Entry{UserID: &userID, Action: ActionTargetConfirmed,
			Detail: map[string]bool{"replaced": replaced, "channel_created": made}, IP: "qq", At: now})
	})
	if err != nil {
		return "", false, false, err
	}
	return reply, confirmed, created, nil
}

// setTargetProblem 把目标群标成不可用（腾讯说机器人不在群里、被禁言）。只改还是这个群的那一行。
func (r *Runtime) setTargetProblem(ctx context.Context, q db.Querier, appID, group, problem string, code int64) error {
	_, err := q.ExecContext(ctx,
		`UPDATE qq_target SET state = 'unavailable', problem = ?, problem_code = ?, problem_at = ?
		 WHERE app_id = ? AND group_id = ? AND state IN ('confirmed', 'unavailable')`,
		problem, sql.NullInt64{Int64: code, Valid: code != 0}, r.now().Unix(), appID, group)
	return err
}

// targetWorks 是在目标群里有一次成功的回复：不可用的回到已确认。
func targetWorks(ctx context.Context, q db.Querier, appID, group string) error {
	_, err := q.ExecContext(ctx,
		`UPDATE qq_target SET state = 'confirmed', problem = NULL, problem_code = NULL, problem_at = NULL
		 WHERE app_id = ? AND group_id = ? AND state = 'unavailable'`, appID, group)
	return err
}

// removed 是机器人被移出了群：是目标群时变成未确认（要重新确认），它的锚点不再用。
func (r *Runtime) removed(ctx context.Context, tx *sql.Tx, appID, group string) error {
	if _, err := tx.ExecContext(ctx,
		`UPDATE qq_target SET state = 'removed', problem = ?, problem_code = NULL, problem_at = ? WHERE app_id = ? AND group_id = ?`,
		"机器人被移出群", r.now().Unix(), appID, group); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE qq_anchors SET pushable = 0 WHERE app_id = ? AND group_id = ?`, appID, group)
	return err
}

// confirmPattern 是完整的"确认群 <码>"：可省开头的 /（半角、全角），"确认群"后面至少一个空白，再是正好 8 位数字（可以是全角），
// 前后的空白不算。
var confirmPattern = regexp.MustCompile(`^[/／]?\s*确认群[\s　]+([0-9０-９]{8})$`)

// parseConfirm 认"确认群 <码>"：只认完整的形式，返回半角的码；别的说法（"确认群里……"、位数不对、带了别的字）ok 为假，
// 当普通的话处理，不算一次猜错。
func parseConfirm(text string) (code string, ok bool) {
	m := confirmPattern.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return "", false
	}
	var b strings.Builder
	for _, c := range m[1] {
		if c >= '０' && c <= '９' {
			c = c - '０' + '0'
		}
		b.WriteRune(c)
	}
	return b.String(), true
}

// newDigits 生成 n 位随机数字（crypto/rand，均匀分布）。
func newDigits(n int) (string, error) {
	limit := big.NewInt(1)
	for range n {
		limit.Mul(limit, big.NewInt(10))
	}
	v, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%0*d", n, v.Int64()), nil
}

// targetSince 是时刻的 time 形式（0 → 零值）。
func unixTime(sec int64) time.Time {
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0)
}
