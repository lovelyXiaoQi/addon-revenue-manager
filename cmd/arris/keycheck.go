package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"arris/internal/accounts"
	"arris/internal/auth"
	"arris/internal/config"
	"arris/internal/db"
	"arris/internal/notify"
	"arris/internal/qqai"
	"arris/internal/qqchan"
	"arris/internal/secret"
)

// 服务器密钥的核对。
//
// 库里用服务器密钥加密的数据（双因素身份认证密钥、网易的密码和会话、通知渠道的配置、QQ 机器人的 AppSecret 和长连接的
// 恢复点、模糊指令识别的 API 密钥）只有加密它们的那一把密钥解得开。密钥丢了（环境变量那一行被删、secret.key 被删、换了一台机器没带过来）时，
// 以前 serve 会悄悄生成一把新的：开了两步验证的人从此登录一律 500，网易账号全部失效，而且看不出原因。现在：
//
//   - serve：手上有密钥（ARRIS_SECRET_KEY 或 secret.key）时，拿库里已有的密文（每一种先抽 5 条；抽到的一条都解不开时
//     核对全部）试着解；一条都解不开就拒绝启动，说清楚怎么办。手上没有密钥时，库里有密文就拒绝启动；库里没有（全新的库）才生成一把。
//   - 核对不往库里存任何东西：不存密钥，也不存"密钥的指纹"——那会让人能离线试密钥。用的是库里本来就有的密文
//     （它们本身就能用来离线试密钥，核对没有多给任何东西）。库里还没有密文时没有什么要核对的，也没有什么会被锁住。
//   - user：不加密、不解密任何东西，密钥对不对都照常工作（reset-totp 正是密钥丢了时要用的），对不上时提醒一句；
//     手上没有密钥、库里又有密文时，不替它生成新的（用一把只在这个进程里的随机密钥）；全新的库照旧生成（建第一个管理员）。
//   - backup：不需要密钥，也不生成；顺带核对，对不上或者找不到密钥时提醒一句（这份备份里的密文要原来的密钥才恢复得出来）。
//   - reset-encrypted：密钥确实找不回来了，清掉库里所有用它加密的数据，之后 serve 才能用新密钥启动。
//     现在的密钥解得开库里的数据时拒绝（密钥没丢），服务开着库时拒绝。
//
// "一条都解不开"才算密钥不对：解得开一部分说明密钥是对的、只是那几条密文坏了（只记一条警告）。错把对的密钥当成错的，
// 后果是服务起不来；错把错的当成对的，后果就是以前那样——所以只在全部解不开时拒绝。

// encryptedColumn 是库里一列用服务器密钥加密的数据，以及它的用途名。
type encryptedColumn struct {
	table, column, purpose, what string
}

var encryptedColumns = []encryptedColumn{
	{"users", "totp_secret_enc", auth.TOTPSecretPurpose, "双因素身份认证密钥"},
	{"users", "totp_pending_secret_enc", auth.TOTPSecretPurpose, "待确认的双因素身份认证密钥"},
	{"netease_accounts", "password_enc", accounts.PurposePassword, "网易账号的密码"},
	{"netease_accounts", "cookies_enc", accounts.PurposeSession, "网易账号的会话"},
	{"notify_channels", "config_enc", notify.PurposeChannel, "通知渠道的地址和签名密钥"},
	{"qq_bot", "secret_enc", notify.PurposeChannel, "QQ 机器人的 AppSecret"},
	{"qq_gateway", "session_enc", qqchan.PurposeSession, "QQ 长连接的恢复点"},
	{"qq_ai", "key_enc", qqai.PurposeKey, "模糊指令识别的 API 密钥"},
}

// keySamples 是每一列先抽来核对的密文条数。抽到的一条都解不开时再核对全部（checkServerKeyIn）。
const keySamples = 5

// keyCheck 是用库里的密文核对密钥的结果。
type keyCheck struct {
	checked, ok int
}

// checkServerKey 用库里已有的密文核对 box 是不是加密它们的那一把。
func checkServerKey(ctx context.Context, q db.Querier, box *secret.Box) (keyCheck, error) {
	return checkServerKeyIn(ctx, q, box, encryptedColumns)
}

// checkServerKeyIn 同 checkServerKey，只看 cols 这几列。每一列先抽 keySamples 条；抽到的一条都解不开时不急着下结论，
// 再核对全部密文（抽到的恰好都是坏掉的几条时，密钥其实是对的）。返回的是最后那一轮的结果。
func checkServerKeyIn(ctx context.Context, q db.Querier, box *secret.Box, cols []encryptedColumn) (keyCheck, error) {
	kc, err := sampleServerKey(ctx, q, box, cols, keySamples)
	if err != nil || kc.ok > 0 || kc.checked == 0 {
		return kc, err
	}
	return sampleServerKey(ctx, q, box, cols, -1)
}

// sampleServerKey 用每一列最多 limit 条密文（limit < 0 时全部）核对 box。
func sampleServerKey(ctx context.Context, q db.Querier, box *secret.Box, cols []encryptedColumn, limit int) (keyCheck, error) {
	var kc keyCheck
	for _, c := range cols {
		rows, err := q.QueryContext(ctx,
			`SELECT `+c.column+` FROM `+c.table+` WHERE `+c.column+` IS NOT NULL LIMIT ?`, limit)
		if err != nil {
			return kc, err
		}
		var tokens []string
		for rows.Next() {
			var tok string
			if err := rows.Scan(&tok); err != nil {
				rows.Close()
				return kc, err
			}
			tokens = append(tokens, tok)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return kc, err
		}
		for _, tok := range tokens {
			kc.checked++
			if _, err := box.Decrypt(tok, c.purpose); err == nil {
				kc.ok++
			}
		}
	}
	return kc, nil
}

// hasEncryptedData 判断库里有没有用服务器密钥加密的数据。
func hasEncryptedData(ctx context.Context, q db.Querier) (bool, error) {
	return hasEncryptedDataIn(ctx, q, encryptedColumns)
}

// hasEncryptedDataIn 同 hasEncryptedData，只看 cols 这几列。
func hasEncryptedDataIn(ctx context.Context, q db.Querier, cols []encryptedColumn) (bool, error) {
	for _, c := range cols {
		var one int
		err := q.QueryRowContext(ctx, `SELECT 1 FROM `+c.table+` WHERE `+c.column+` IS NOT NULL LIMIT 1`).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// presentEncryptedColumns 是 encryptedColumns 里 q 这个库已经有的列。db-check 会检查比程序旧的库（升级之前用新程序检查
// 正在用的库）：以后新加的加密列在旧库里还没有，跳过它们（旧库里本来就不会有那种密文），而不是查询出错。
func presentEncryptedColumns(ctx context.Context, q db.Querier) ([]encryptedColumn, error) {
	var out []encryptedColumn
	for _, c := range encryptedColumns {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, c.table, c.column).
			Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			out = append(out, c)
		}
	}
	return out, nil
}

// errKeyMismatch、errKeyMissing 的文案说清楚怎么办。
func errKeyMismatch(cfg config.Config, source string, kc keyCheck) error {
	where := "环境变量 ARRIS_SECRET_KEY"
	if source == secret.FromFile {
		where = cfg.SecretKeyFile()
	}
	return fmt.Errorf("服务器密钥（来自 %s）解不开库里加密的数据（双因素身份认证密钥、网易凭据、通知渠道的地址和密钥、QQ 机器人的 AppSecret、"+
		"模糊指令识别的 API 密钥，"+
		"核对了 %d 条，一条都解不开），没有启动。\n"+
		"  · 把 ARRIS_SECRET_KEY 设回原来的密钥（/etc/arris/arris.env 里，或者原来数据目录里 secret.key 的内容），再启动；\n"+
		"  · 原来的密钥找不回来：先运行 arris reset-encrypted --yes 清掉用旧密钥加密的数据，再启动", where, kc.checked)
}

func errKeyMissing(cfg config.Config) error {
	return fmt.Errorf("没有找到服务器密钥（ARRIS_SECRET_KEY 没有设置，%s 也不存在），库里有用服务器密钥加密的数据，没有启动。\n"+
		"  · 把 ARRIS_SECRET_KEY 设回原来的密钥（/etc/arris/arris.env 里），或者把原来的 secret.key 放回数据目录，再启动；\n"+
		"  · 原来的密钥找不回来：先运行 arris reset-encrypted --yes 清掉用旧密钥加密的数据，再启动",
		cfg.SecretKeyFile())
}

// serverKeyForServe 是 serve 取服务器密钥的办法（见文件开头）。
func serverKeyForServe(ctx context.Context, cfg config.Config, conn *sql.DB, log *slog.Logger) (*secret.Box, error) {
	box, source, err := secret.Load(cfg.SecretKey, cfg.SecretKeyFile())
	if err != nil {
		return nil, err
	}
	if box == nil {
		has, err := hasEncryptedData(ctx, conn)
		if err != nil {
			return nil, err
		}
		if has {
			return nil, errKeyMissing(cfg)
		}
		log.Info("没有服务器密钥，库里也没有加密的数据：生成了新的密钥", "file", cfg.SecretKeyFile())
		return secret.Generate(cfg.SecretKeyFile())
	}
	kc, err := checkServerKey(ctx, conn, box)
	if err != nil {
		return nil, err
	}
	switch {
	case kc.checked > 0 && kc.ok == 0:
		return nil, errKeyMismatch(cfg, source, kc)
	case kc.ok < kc.checked:
		// 解得开一部分：密钥是对的，解不开的那几条密文本身有问题（从别处搬来的、手工改过的）。
		log.Warn("库里有几条加密的数据用现在的服务器密钥解不开（密钥本身是对的，多半是那几条数据坏了）",
			"checked", kc.checked, "ok", kc.ok)
	}
	return box, nil
}

// serverKeyForCLI 是不加密、不解密任何东西的命令行操作（user 子命令）取密钥的办法：有就用；没有时，库里没有密文
// （全新的库，比如建第一个管理员）就生成并保存，有密文就用一把只在这个进程里的随机密钥、不保存。
// 手上的密钥和库里的数据对不上、或者库里有密文却找不到密钥时，返回一句提醒（命令照常做）。
func serverKeyForCLI(ctx context.Context, cfg config.Config, conn *sql.DB) (*secret.Box, string, error) {
	box, _, err := secret.Load(cfg.SecretKey, cfg.SecretKeyFile())
	if err != nil {
		return nil, "", err
	}
	if box == nil {
		has, err := hasEncryptedData(ctx, conn)
		if err != nil {
			return nil, "", err
		}
		if has {
			return secret.Ephemeral(), keyMissingWarning, nil
		}
		box, err = secret.Generate(cfg.SecretKeyFile())
		return box, "", err
	}
	warning, err := keyWarning(ctx, conn, box)
	return box, warning, err
}

const (
	keyMissingWarning  = "没有找到服务器密钥，库里有用服务器密钥加密的数据；服务会拒绝启动"
	keyMismatchWarning = "现在的服务器密钥解不开库里加密的数据；服务会拒绝启动"
)

// keyWarning 核对 box，对不上时返回一句提醒，对得上（或者库里没有密文）时返回空。
func keyWarning(ctx context.Context, q db.Querier, box *secret.Box) (string, error) {
	kc, err := checkServerKey(ctx, q, box)
	if err != nil {
		return "", err
	}
	if kc.checked > 0 && kc.ok == 0 {
		return keyMismatchWarning, nil
	}
	return "", nil
}

// resetEncrypted 是 reset-encrypted 命令：服务器密钥确实找不回来时，清掉库里所有用它加密的数据，服务才能用新密钥启动。
// 不加 --yes 时只列出会清掉什么。现在的密钥解得开库里的数据时拒绝（那就不是密钥丢了）；服务开着库时拒绝。
func (a *app) resetEncrypted(ctx context.Context, args []string) error {
	fs := a.newFlagSet("reset-encrypted")
	yes := fs.Bool("yes", false, "确认清掉")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 0 {
		return errUsage
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := existingDatabase(ctx, cfg.DBPath()); err != nil {
		return err
	}
	if err := db.EnsureNotInUse(ctx, cfg.DBPath()); errors.Is(err, db.ErrInUse) {
		return errors.New("库正被别的程序打开着（服务是不是还在运行？）。请先停掉服务（systemctl stop arris）再清")
	} else if err != nil {
		return err
	}
	conn, err := openExistingDB(ctx, cfg.DBPath())
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := db.Migrate(ctx, conn); err != nil {
		return err
	}

	var lines []string
	total := 0
	for _, c := range encryptedColumns {
		var n int
		if err := conn.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM `+c.table+` WHERE `+c.column+` IS NOT NULL`).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			lines = append(lines, fmt.Sprintf("  · %s：%d 条", c.what, n))
			total += n
		}
	}
	if total == 0 {
		fmt.Fprintln(a.stdout, "库里没有用服务器密钥加密的数据，不用清。")
		return nil
	}
	box, _, err := secret.Load(cfg.SecretKey, cfg.SecretKeyFile())
	if err != nil {
		return err
	}
	if box != nil {
		kc, err := checkServerKey(ctx, conn, box)
		if err != nil {
			return err
		}
		if kc.ok > 0 {
			return fmt.Errorf("现在的服务器密钥解得开库里加密的数据（核对了 %d 条，解开 %d 条），密钥没有丢，不需要清。什么都没改", kc.checked, kc.ok)
		}
	}
	fmt.Fprintln(a.stdout, "库里用服务器密钥加密的数据：\n"+strings.Join(lines, "\n"))
	fmt.Fprintln(a.stdout, "清掉之后：这些账号的双因素身份认证和恢复码清掉、登录全部失效；"+
		"网易账号的密码和会话清掉、邮箱保留；通知渠道的 Webhook 地址和签名密钥清掉、渠道停用；"+
		"QQ 机器人的 AppSecret 清掉、机器人停用（AppID、目标群保留），长连接的恢复点清掉；"+
		"模糊指令识别的 API 密钥清掉、模糊指令识别停用（服务地址、模型保留，要重新填密钥、重新测试）。")
	if !*yes {
		fmt.Fprintln(a.stdout, "什么都没改。确认要清掉就加 --yes 再运行一次。")
		return nil
	}
	res, err := resetEncryptedData(ctx, conn, a.clock().Unix())
	if err != nil {
		return err
	}
	fmt.Fprintf(a.stdout, "已清掉 %d 个账号的双因素身份认证、%d 个网易账号的凭据", res.users, res.neteaseAccounts)
	if res.channels > 0 {
		fmt.Fprintf(a.stdout, "、%d 个通知渠道的地址和签名密钥", res.channels)
	}
	if res.qqBot > 0 {
		fmt.Fprint(a.stdout, "、QQ 机器人的 AppSecret（机器人已停用）")
	}
	if res.qqAI > 0 {
		fmt.Fprint(a.stdout, "、模糊指令识别的 API 密钥（模糊指令识别已停用）")
	}
	fmt.Fprint(a.stdout, "。")
	if box == nil {
		fmt.Fprintln(a.stdout, "现在可以启动服务了（会生成新的服务器密钥）。")
	} else {
		fmt.Fprintln(a.stdout, "现在可以用现在的服务器密钥启动服务了。")
	}
	return nil
}

// resetCounts 是 resetEncryptedData 清掉了多少。
type resetCounts struct {
	users, neteaseAccounts, channels, qqBot, qqSessions, qqAI int64
}

// resetEncryptedData 清掉库里所有用服务器密钥加密的数据：两步验证（密钥、待绑定的密钥、上次时间步、恢复码，
// 这些账号的会话一并作废，同 user reset-totp）、网易账号的密码和会话（邮箱保留，状态回到 none）、通知渠道的地址和
// 签名密钥（渠道停用，名字和订阅的类别保留）、QQ 机器人的 AppSecret（机器人停用，AppID 和目标群保留）和长连接的恢复点
// （会话编号和序号：下次上线是新建会话）、模糊指令识别的 API 密钥（模糊指令识别停用、要重新测试，服务地址和模型保留）。
// 写一行审计 cli.encrypted_data_reset：详情里 qq_ai 只在清掉了时出现（之前写下的这一行的样子不变）。
func resetEncryptedData(ctx context.Context, conn *sql.DB, now int64) (resetCounts, error) {
	var users, neteaseAccounts, channels, qqBot, qqSessions, qqAI int64
	err := db.Tx(ctx, conn, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM sessions WHERE user_id IN
			   (SELECT id FROM users WHERE totp_secret_enc IS NOT NULL OR totp_pending_secret_enc IS NOT NULL)`); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE users SET totp_secret_enc = NULL, totp_pending_secret_enc = NULL, totp_pending_session_id = NULL,
			                  totp_pending_expires_at = NULL, totp_last_step = NULL, updated_at = ?
			 WHERE totp_secret_enc IS NOT NULL OR totp_pending_secret_enc IS NOT NULL`, now)
		if err != nil {
			return err
		}
		if users, err = res.RowsAffected(); err != nil {
			return err
		}
		// 恢复码是带服务器密钥的摘要，换了密钥谁的都对不上了：全部清掉。
		if _, err := tx.ExecContext(ctx, `DELETE FROM user_recovery_codes`); err != nil {
			return err
		}
		res, err = tx.ExecContext(ctx,
			`UPDATE netease_accounts SET password_enc = NULL, cookies_enc = NULL, session_state = 'none',
			                             last_error = NULL, last_error_code = NULL, last_error_at = NULL, updated_at = ?
			 WHERE password_enc IS NOT NULL OR cookies_enc IS NOT NULL`, now)
		if err != nil {
			return err
		}
		if neteaseAccounts, err = res.RowsAffected(); err != nil {
			return err
		}
		// 通知渠道没有了地址发不出去：停用它，免得每条通知都在它上面记一次失败。重新填写地址后再启用。
		res, err = tx.ExecContext(ctx,
			`UPDATE notify_channels SET config_enc = NULL, is_active = 0, updated_at = ? WHERE config_enc IS NOT NULL`, now)
		if err != nil {
			return err
		}
		if channels, err = res.RowsAffected(); err != nil {
			return err
		}
		// QQ 机器人没有了 AppSecret 连不上：停用它（重新填 AppSecret 后再启用）。
		res, err = tx.ExecContext(ctx, `UPDATE qq_bot SET secret_enc = NULL, enabled = 0, updated_at = ? WHERE secret_enc IS NOT NULL`, now)
		if err != nil {
			return err
		}
		if qqBot, err = res.RowsAffected(); err != nil {
			return err
		}
		res, err = tx.ExecContext(ctx, `UPDATE qq_gateway SET session_enc = NULL, seq = NULL, updated_at = ? WHERE session_enc IS NOT NULL`, now)
		if err != nil {
			return err
		}
		if qqSessions, err = res.RowsAffected(); err != nil {
			return err
		}
		// 模糊指令识别没有了密钥调不了模型：停用；密钥换了，之前的测试不再算数（配置换代，版本号加 1）。
		res, err = tx.ExecContext(ctx, `UPDATE qq_ai SET key_enc = NULL, enabled = 0, profile = profile + 1, revision = revision + 1,
			updated_at = ?, updated_by = NULL WHERE key_enc IS NOT NULL`, now)
		if err != nil {
			return err
		}
		if qqAI, err = res.RowsAffected(); err != nil {
			return err
		}
		detail := fmt.Sprintf(`{"users":%d,"netease_accounts":%d,"notify_channels":%d,"qq_bot":%d,"qq_sessions":%d`, users, neteaseAccounts,
			channels, qqBot, qqSessions)
		if qqAI > 0 {
			detail += fmt.Sprintf(`,"qq_ai":%d`, qqAI)
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO audit_log (username, action, detail, ip, created_at) VALUES ('cli', 'cli.encrypted_data_reset', ?, 'cli', ?)`,
			detail+"}", now)
		return err
	})
	return resetCounts{users: users, neteaseAccounts: neteaseAccounts, channels: channels, qqBot: qqBot, qqSessions: qqSessions,
		qqAI: qqAI}, err
}
