-- 作品操作（二期 2.5，internal/works）：对网易上一件作品的一次写操作。这一版只有提审（apply_review）、撤回提审（cancel_review）；
-- 种类只查写法（小写字母和下划线），以后加自测、上架、改价不用改表。
--
--   state           pending 已落库、等后台（先读列表看最新状态再判断）→ writing 请求在路上 → done 网易接受、读列表确认生效了 /
--                   rejected 网易明确拒绝（原文照存）/ unknown 结果不明（要人核对、定结论）/ queue_confirm 提审要排队确认（等人
--                   确认后带 is_check_apply: true 再发）/ failed 没生效（准备步骤失败、本地挡住、网易说没登录，什么都没改）/
--                   not_done 核对之后由人定成没生效。进程在 writing 时退出，重启后一律 unknown。
--   check_apply     最近一次（要）发的请求带 is_check_apply: true（确认排队之后）
--   attempts        发过几次写请求（确认排队再发算第二次）
--   request         最近一次发出去的正文；reply 是网易回复的原文（只存库，不进日志、审计详情和接口）
--   status_before、review_time_before   第一次发之前读到的列表里这件作品的状态、apply_review_time（核对拿它比）
--   status_after、review_time_after     最近一次写之后（或核对时）读到的
--   check_result    核对的结果（JSON）；resolution 是人定的结论
--   submission_id   从哪份"已传到网易"的提交上点的（可空）
-- 同一件作品同一时间只有一个没定结论的操作（下面的部分唯一索引）。
CREATE TABLE work_operations (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    listing_id         INTEGER NOT NULL REFERENCES listings(id),
    account_id         INTEGER NOT NULL REFERENCES netease_accounts(id),
    platform           TEXT NOT NULL CHECK (platform IN ('pe', 'pc')),
    item_id            TEXT NOT NULL CHECK (length(item_id) = 19 AND item_id NOT GLOB '*[^0-9]*'),
    kind               TEXT NOT NULL CHECK (length(kind) BETWEEN 1 AND 32 AND kind NOT GLOB '*[^a-z_]*'),
    state              TEXT NOT NULL CHECK (state IN ('pending', 'writing', 'done', 'rejected', 'unknown', 'queue_confirm', 'failed', 'not_done')),
    note               TEXT CHECK (note IS NULL OR length(note) <= 500),
    check_apply        INTEGER NOT NULL DEFAULT 0 CHECK (check_apply IN (0, 1)),
    attempts           INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    request            TEXT,
    http_status        INTEGER,
    netease_status     TEXT,
    netease_msg        TEXT,
    netease_errors     TEXT CHECK (netease_errors IS NULL OR json_valid(netease_errors)),
    reply              TEXT CHECK (reply IS NULL OR length(reply) <= 65536),
    error_code         TEXT,
    reason             TEXT,
    queue_length       INTEGER,
    status_before      TEXT,
    review_time_before TEXT CHECK (review_time_before IS NULL OR length(review_time_before) <= 64),
    status_after       TEXT,
    review_time_after  TEXT CHECK (review_time_after IS NULL OR length(review_time_after) <= 64),
    check_result       TEXT CHECK (check_result IS NULL OR json_valid(check_result)),
    checked_at         INTEGER,
    resolution         TEXT CHECK (resolution IS NULL OR resolution IN ('done', 'not_done')),
    resolved_by        INTEGER REFERENCES users(id) ON DELETE SET NULL,
    resolved_at        INTEGER,
    submission_id      INTEGER REFERENCES submissions(id) ON DELETE SET NULL,
    started_by         INTEGER REFERENCES users(id) ON DELETE SET NULL,
    created_at         INTEGER NOT NULL,
    updated_at         INTEGER NOT NULL,
    written_at         INTEGER,
    finished_at        INTEGER
) STRICT;

CREATE INDEX idx_work_operations_listing ON work_operations(listing_id, id);
CREATE UNIQUE INDEX idx_work_operations_open ON work_operations(listing_id)
    WHERE state IN ('pending', 'writing', 'unknown', 'queue_confirm');
CREATE INDEX idx_work_operations_account_busy ON work_operations(account_id) WHERE state IN ('pending', 'writing');
CREATE INDEX idx_work_operations_submission ON work_operations(submission_id) WHERE submission_id IS NOT NULL;
