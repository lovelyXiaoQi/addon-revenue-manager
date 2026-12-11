-- 账号删除之后，"是谁做的"那一列由外键置空（ON DELETE SET NULL），和"本来就没有人"（系统做的、旧数据、没登录成功的人）分不清，
-- 界面没法显示"已删除的账号"。给对外给出操作人的四处各加一个标记：删账号的事务里（internal/iam/delete.go）把指向他的那一列
-- 置空、同时把标记写成 1；读的地方据此给出 *_deleted。
--
--   share_sets.created_by_deleted      分成比例的设置人
--   sync_runs.requested_by_deleted     拉取记录的发起人
--   flow_disputes.resolved_by_deleted  流水争议的裁决人
--   audit_log.user_deleted             审计的操作人（用户名照旧留着）
--
-- 标记是 1 时那一列一定是空的（表上挡住）。这次升级之前删过的账号没法追认：标记都是 0。
ALTER TABLE share_sets ADD COLUMN created_by_deleted INTEGER NOT NULL DEFAULT 0
    CHECK (created_by_deleted IN (0, 1) AND (created_by_deleted = 0 OR created_by IS NULL));
ALTER TABLE sync_runs ADD COLUMN requested_by_deleted INTEGER NOT NULL DEFAULT 0
    CHECK (requested_by_deleted IN (0, 1) AND (requested_by_deleted = 0 OR requested_by IS NULL));
ALTER TABLE flow_disputes ADD COLUMN resolved_by_deleted INTEGER NOT NULL DEFAULT 0
    CHECK (resolved_by_deleted IN (0, 1) AND (resolved_by_deleted = 0 OR resolved_by IS NULL));
ALTER TABLE audit_log ADD COLUMN user_deleted INTEGER NOT NULL DEFAULT 0
    CHECK (user_deleted IN (0, 1) AND (user_deleted = 0 OR user_id IS NULL));
