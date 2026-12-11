-- 0021：个人访问令牌（给命令行和 AI 工具用，见 internal/iam 的 tokens.go）。从上一版的库原地升级：加一张表，审计日志加一列。
--
-- access_tokens：
--   token_hash    令牌的 SHA-256（64 位十六进制，同会话令牌的存法）；明文只在新建的那一次回答里出现，不落库
--   prefix        随机部分的前 8 位，只用来让人认出是哪一个（列表里显示 arris_pat_xxxxxxxx…）
--   scopes        范围，JSON 字符串数组（规整过：去重、去掉被别的范围包含的），如 ["uploads.write"]
--   expires_at    必填：不发永久令牌（新建时只能选 7、30、90 天）
--   last_used_*   最近一次认出这个令牌的时刻和来访地址；每分钟最多写一次
--   revoked_*     吊销的时刻、谁吊销的（自动吊销时是触发它的人；命令行、系统为空）、原因：self 本人、admin 管理员、
--                 password_changed 本人改密码、password_reset 重置密码、totp_reset 重置双因素身份认证、user_disabled 账号停用
-- 编号出现在审计（audit_log.token_id、对象）里，吊销的令牌也不删，用 AUTOINCREMENT（编号不复用）。账号删掉时连带删掉。
CREATE TABLE access_tokens (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name          TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 60),
    token_hash    TEXT NOT NULL UNIQUE CHECK (length(token_hash) = 64),
    prefix        TEXT NOT NULL CHECK (length(prefix) = 8),
    scopes        TEXT NOT NULL CHECK (json_valid(scopes) AND json_type(scopes) = 'array' AND json_array_length(scopes) >= 1),
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    last_used_at  INTEGER,
    last_used_ip  TEXT,
    revoked_at    INTEGER,
    revoked_by    INTEGER REFERENCES users(id) ON DELETE SET NULL,
    revoke_reason TEXT CHECK (revoke_reason IS NULL OR length(revoke_reason) BETWEEN 1 AND 32),
    CHECK (expires_at > created_at),
    CHECK ((revoked_at IS NULL) = (revoke_reason IS NULL)),
    CHECK (revoked_by IS NULL OR revoked_at IS NOT NULL),
    CHECK ((last_used_at IS NULL) = (last_used_ip IS NULL))
) STRICT;
CREATE INDEX idx_access_tokens_user ON access_tokens(user_id);

-- audit_log.token_id：带令牌的请求做的事，操作人仍是令牌的主人，另记是经哪个令牌（审计列表带出令牌的名字和前缀）。
-- 旧记录一律为空。令牌随账号删掉时置空，审计行留着。
ALTER TABLE audit_log ADD COLUMN token_id INTEGER REFERENCES access_tokens(id) ON DELETE SET NULL;
CREATE INDEX idx_audit_token ON audit_log(token_id) WHERE token_id IS NOT NULL;
