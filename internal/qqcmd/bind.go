package qqcmd

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"arris/internal/apperr"
	"arris/internal/audit"
	"arris/internal/db"
	"arris/internal/iam"
	"arris/internal/secret"
)

// 绑定：成员在网页上（完整登录的会话）生成一次性码，在群里 @机器人 发"绑定 <码>"，这条消息的发送者（机器人 + 场景 + 群 +
// 匿名编号）就记到生成码的账号下。之后这个发送者在群里的查询都按那个账号此刻的状态和权限回答。
//
//   - 码是 CodeDigits 位数字（crypto/rand，均匀分布），CodeTTL 内有效，用一次就作废；同一个账号重新生成，旧的立即作废
//     （每个账号最多一个码）。库里只存带服务器密钥的摘要（用途 codePurpose），明文只在生成的那一次回复里给出；
//   - 同一个发送者只归一个账号，同一个账号在同一个"机器人 + 场景 + 群"里只有一个发送者。冲突时拒绝、码不作废、不覆盖：
//     要换，先在网页上解绑；
//   - 消费码时在同一个事务里重读账号：停用、要改初始密码、该设置双因素身份认证而没设的拒绝（码不作废，到期自然失效）；
//   - 绑定、解绑、生成码写审计，详情里没有码、群的编号和匿名编号（只有绑定的编号和场景）。
//
// 一步绑定的代价：码在群里是明文，别人看到以后抢在本人之前发出去，就会把他自己绑到本人的账号上。码用一次就作废、5 分钟
// 过期；成功时群里回"已绑定｜显示名"，本人自己再发会得到"绑定码无效"，网页上看得到这条绑定（绑定时的群昵称），可以解绑。

// codePurpose 是绑定码摘要的用途名。
const codePurpose = "qq-bind-code"

// auditSource 是群里发起的操作在审计"来源"一列记的值（网页上的操作记来访 IP）。
const auditSource = "qq"

// Bindings 是绑定和一次性码的存取。网页上的接口（列出、生成码、解绑）和群里的"绑定 <码>"都用它。
type Bindings struct {
	DB  *sql.DB
	Box *secret.Box // 码的摘要
	Now func() time.Time
}

// Actor 是在网页上发起操作的人（审计用）。
type Actor struct {
	UserID   int64
	Username string
	IP       string
}

// Binding 是一个账号的一条绑定（网页上看的）。
type Binding struct {
	ID        int64
	Scene     string // SceneGroup
	Nickname  string // 绑定那一刻的群内昵称，只作显示
	CreatedAt int64
}

// Code 是刚生成的一次性码：明文只在这里出现一次。
type Code struct {
	Code      string
	ExpiresAt int64 // Unix 秒
}

func (b *Bindings) now() time.Time { return b.Now() }

// List 返回 userID 的绑定，按绑定时间、编号。
func (b *Bindings) List(ctx context.Context, userID int64) ([]Binding, error) {
	rows, err := b.DB.QueryContext(ctx,
		`SELECT id, scene, nickname, created_at FROM qq_bindings WHERE user_id = ? ORDER BY created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Binding{}
	for rows.Next() {
		var x Binding
		if err := rows.Scan(&x.ID, &x.Scene, &x.Nickname, &x.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// NewCode 给 actor 生成一个一次性码，作废它之前的码。审计动作 qq.bind_code_created（详情只有到期时刻）。
func (b *Bindings) NewCode(ctx context.Context, actor Actor) (*Code, error) {
	now := b.now()
	expires := now.Add(CodeTTL).Unix()
	var out *Code
	err := db.Tx(ctx, b.DB, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM qq_bind_codes WHERE user_id = ? OR expires_at <= ?`, actor.UserID, now.Unix()); err != nil {
			return err
		}
		// 摘要撞上别人还有效的码（10^8 里撞一个，几乎不会）时换一个再试。
		for range 5 {
			code, err := newCode()
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO qq_bind_codes (user_id, digest, created_at, expires_at) VALUES (?, ?, ?, ?)`,
				actor.UserID, b.Box.Digest(code, codePurpose), now.Unix(), expires)
			if isUniqueViolation(err) {
				continue
			}
			if err != nil {
				return err
			}
			out = &Code{Code: code, ExpiresAt: expires}
			return audit.Record(ctx, tx, audit.Entry{UserID: &actor.UserID, Username: actor.Username, Action: "qq.bind_code_created",
				Detail: map[string]int64{"expires_at": expires}, IP: actor.IP, At: now})
		}
		return errors.New("qqcmd: 连续 5 次生成的绑定码都撞上了别人的码")
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Unbind 删掉 actor 自己的一条绑定。不是自己的、不存在的：404 not_found。审计动作 qq.binding_deleted，对象是绑定的编号。
func (b *Bindings) Unbind(ctx context.Context, actor Actor, id int64) error {
	now := b.now()
	return db.Tx(ctx, b.DB, func(tx *sql.Tx) error {
		var scene string
		err := tx.QueryRowContext(ctx, `DELETE FROM qq_bindings WHERE id = ? AND user_id = ? RETURNING scene`, id, actor.UserID).Scan(&scene)
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("绑定")
		}
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Entry{UserID: &actor.UserID, Username: actor.Username, Action: "qq.binding_deleted",
			Target: strconv.FormatInt(id, 10), Detail: map[string]string{"scene": scene}, IP: actor.IP, At: now})
	})
}

// userOf 返回发送者绑定的账号；没绑定时第二个返回值为假。
func (b *Bindings) userOf(ctx context.Context, m Message) (int64, bool, error) {
	var id int64
	err := b.DB.QueryRowContext(ctx,
		`SELECT user_id FROM qq_bindings WHERE app_id = ? AND scene = ? AND group_id = ? AND openid = ?`,
		m.AppID, m.Scene, m.GroupID, m.SenderID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}

// bindResult 是一次"绑定 <码>"的结果。
type bindResult struct {
	outcome   string
	userID    int64
	name      string // 账号的显示名（绑上了、已经绑着时）
	bindingID int64
}

// consume 用码把 m 的发送者绑到生成码的账号上（见文件开头）。码不对、过期、用过一律 OutcomeBadCode，不区分。
func (b *Bindings) consume(ctx context.Context, m Message, code string) (bindResult, error) {
	now := b.now()
	var res bindResult
	err := db.Tx(ctx, b.DB, func(tx *sql.Tx) error {
		res = bindResult{}
		if _, err := tx.ExecContext(ctx, `DELETE FROM qq_bind_codes WHERE expires_at <= ?`, now.Unix()); err != nil {
			return err
		}
		digest := b.Box.Digest(code, codePurpose)
		err := tx.QueryRowContext(ctx, `SELECT user_id FROM qq_bind_codes WHERE digest = ? AND expires_at > ?`, digest, now.Unix()).
			Scan(&res.userID)
		if errors.Is(err, sql.ErrNoRows) {
			res.outcome = OutcomeBadCode
			return nil
		}
		if err != nil {
			return err
		}
		v, err := iam.LoadViewer(ctx, tx, res.userID)
		if err != nil {
			return err
		}
		if v == nil || !v.Usable() {
			res.outcome = OutcomeUnusable
			return nil
		}
		res.name = v.DisplayName
		var boundTo, existing int64
		err = tx.QueryRowContext(ctx, `SELECT id, user_id FROM qq_bindings WHERE app_id = ? AND scene = ? AND group_id = ? AND openid = ?`,
			m.AppID, m.Scene, m.GroupID, m.SenderID).Scan(&existing, &boundTo)
		switch {
		case err == nil && boundTo == res.userID:
			res.outcome, res.bindingID = OutcomeAlreadyBound, existing
			_, err := tx.ExecContext(ctx, `DELETE FROM qq_bind_codes WHERE digest = ?`, digest)
			return err
		case err == nil:
			res.outcome = OutcomeSenderTaken
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		err = tx.QueryRowContext(ctx, `SELECT id FROM qq_bindings WHERE app_id = ? AND scene = ? AND group_id = ? AND user_id = ?`,
			m.AppID, m.Scene, m.GroupID, res.userID).Scan(&existing)
		switch {
		case err == nil:
			res.outcome = OutcomeUserTaken
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		row := tx.QueryRowContext(ctx, `INSERT INTO qq_bindings (app_id, scene, group_id, openid, user_id, nickname, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id`, m.AppID, m.Scene, m.GroupID, m.SenderID, res.userID, cleanNickname(m.Nickname), now.Unix())
		if err := row.Scan(&res.bindingID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM qq_bind_codes WHERE digest = ?`, digest); err != nil {
			return err
		}
		res.outcome = OutcomeBound
		return audit.Record(ctx, tx, audit.Entry{UserID: &res.userID, Username: v.Username, Action: "qq.binding_created",
			Target: strconv.FormatInt(res.bindingID, 10), Detail: map[string]string{"scene": m.Scene}, IP: auditSource, At: now})
	})
	return res, err
}

// newCode 生成 CodeDigits 位的随机数字（crypto/rand，均匀分布）。
func newCode() (string, error) {
	limit := big.NewInt(1)
	for range CodeDigits {
		limit.Mul(limit, big.NewInt(10))
	}
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%0*d", CodeDigits, n.Int64()), nil
}

// maxNicknameRunes：群昵称只作显示，存的时候截短。
const maxNicknameRunes = 32

// cleanNickname 是存进库的群昵称：去掉控制字符和零宽字符，空白合一，截短。
func cleanNickname(s string) string {
	return clip(plain(s), maxNicknameRunes)
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}
