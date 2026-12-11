-- 0002：身份确认与登录防爆破的补充（安全复查第二轮）。从 0001 建出来的库原地升级，数据不丢。

-- ───────────────────── 身份确认 ─────────────────────
-- 高危的管理操作（新建带权限的账号、改账号的权限、重置别人的密码或双因素身份认证、强制退出、停用、改角色的权限）要求
-- 这个会话在最近几分钟里确认过身份（登录密码 + 动态验证码或恢复码，见 internal/iam 的 StepUp）。reauth_at 是这个会话
-- 最近一次确认身份的时间；NULL = 没确认过（升级前的会话、登录、改密码和设置双因素身份认证换发的新会话都从 NULL 开始）。
ALTER TABLE sessions ADD COLUMN reauth_at INTEGER;

-- ───────────────────── 登录与重新验证的尝试 ─────────────────────
-- 多一种 scope：factor = 已登录后输入动态验证码或恢复码（按账号计数，只有它自己验证成功才清零，和密码的 reauth 分开）。
-- 多一种 outcome：3 = 登录时密码对了、还要动态验证码（不算失败也不算成功，按账号另有上限）。
-- 编号改成 AUTOINCREMENT：结算时删掉"进行中"的那一行、按完成时刻另插一行，编号是完成的先后，迟到的结算凭编号找
-- "仍在进行中的那一行"，编号不能被复用（普通的 INTEGER PRIMARY KEY 会重用删掉的最大编号）。
-- SQLite 改不了 CHECK，只能照原样重建这张表（编号、各列原样搬过去）。
--
-- user_key 从这一版起一律是带服务器密钥的摘要（"~" + 64 位十六进制），不再存输入的原文：没对上任何账号的输入可能是
-- 误填进用户名框的密码。以前记下的、没对上账号（user_id 为空）的一律换成 "~"（不看它长什么样）——它不等于任何摘要，
-- 这些记录照旧算进按来访地址的计数，只是不再和以后的输入对上（按用户名的计数在窗口内重新开始，最多影响 15 分钟）。
CREATE TABLE login_attempts_v2 (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    scope      TEXT NOT NULL CHECK (scope IN ('login', 'device', 'reauth', 'factor')),
    user_key   TEXT NOT NULL,
    user_id    INTEGER REFERENCES users(id) ON DELETE CASCADE,
    ip         TEXT NOT NULL,
    device     TEXT,
    outcome    INTEGER NOT NULL CHECK (outcome IN (0, 1, 2, 3)),
    created_at INTEGER NOT NULL
) STRICT;
INSERT INTO login_attempts_v2 (id, scope, user_key, user_id, ip, device, outcome, created_at)
SELECT id, scope, CASE WHEN user_id IS NULL THEN '~' ELSE user_key END, user_id, ip, device, outcome, created_at
  FROM login_attempts;
DROP TABLE login_attempts;
ALTER TABLE login_attempts_v2 RENAME TO login_attempts;
CREATE INDEX idx_login_attempts_key ON login_attempts(user_key, created_at);
CREATE INDEX idx_login_attempts_user ON login_attempts(user_id, created_at);
CREATE INDEX idx_login_attempts_ip ON login_attempts(ip, created_at);
CREATE INDEX idx_login_attempts_device ON login_attempts(device, created_at);

-- ───────────────────── 审计：抹掉以前记下的输入原文 ─────────────────────
-- 登录失败（以及被锁定）的那一行，以前把输入的用户名原样记在对象和操作人里；没对上任何账号的输入可能是误填进用户名框
-- 的密码。来源不明时宁可多抹：只认"库里现在有这个账号"（不分大小写，users.username 的排序规则是 NOCASE）。
--   ① 对象和操作人都对不上任何账号的：对象换成 "~"（界面上显示成"没有这个账号"），操作人、详情清空，操作人的账号 id
--     也清掉；事件、来访地址、时间留着。不看对象长什么样（"~" 开头的旧对象同样抹掉），也不看详情里有没有 user_id。
--   ② 只有一边对得上的：对不上的那一边单独抹掉（对象换成 "~"，操作人清空）。
--   ③ 已经删掉的账号对不上了，照 ① 抹掉。
UPDATE audit_log
   SET target   = CASE WHEN target IS NULL AND username IS NULL THEN NULL ELSE '~' END,
       username = NULL,
       user_id  = NULL,
       detail   = NULL
 WHERE action IN ('auth.login_failed', 'auth.user_locked')
   AND NOT EXISTS (SELECT 1 FROM users u WHERE u.username = audit_log.target)
   AND NOT EXISTS (SELECT 1 FROM users u WHERE u.username = audit_log.username);
UPDATE audit_log
   SET target = '~'
 WHERE action IN ('auth.login_failed', 'auth.user_locked')
   AND target IS NOT NULL AND target != '~'
   AND NOT EXISTS (SELECT 1 FROM users u WHERE u.username = audit_log.target);
UPDATE audit_log
   SET username = NULL
 WHERE action IN ('auth.login_failed', 'auth.user_locked')
   AND username IS NOT NULL
   AND NOT EXISTS (SELECT 1 FROM users u WHERE u.username = audit_log.username);
