-- 0023：审计里存下"经哪个访问令牌"的快照（评审 r9 M1）。从上一版的库原地升级：audit_log 加两列，已有的行从 access_tokens 回填。
--
-- 以前审计只存 token_id（0021），列表连 access_tokens 取名字和前缀。删账号时他的令牌行跟着删掉（access_tokens.user_id
-- ON DELETE CASCADE），token_id 被置空（ON DELETE SET NULL），他凭令牌做过的事从此看起来和网页上做的一样。现在写入时就把
-- 令牌的名字和前缀存下来（同 username 的做法），列表用存下的值：token_id 还在时两者一致；令牌没了时照样认得出是哪个令牌。
--   token_name    令牌的名字（写入时的；令牌不能改名）
--   token_prefix  令牌随机部分的前 8 位（同 access_tokens.prefix，列表里拼上 arris_pat_ 显示）
-- 两列要么都有、要么都没有；不是经令牌做的事都为空。
ALTER TABLE audit_log ADD COLUMN token_name TEXT CHECK (token_name IS NULL OR length(token_name) BETWEEN 1 AND 60);
ALTER TABLE audit_log ADD COLUMN token_prefix TEXT CHECK (token_prefix IS NULL OR length(token_prefix) = 8);

UPDATE audit_log
   SET token_name = (SELECT t.name FROM access_tokens t WHERE t.id = audit_log.token_id),
       token_prefix = (SELECT t.prefix FROM access_tokens t WHERE t.id = audit_log.token_id)
 WHERE token_id IS NOT NULL;
