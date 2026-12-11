-- b106（作品的审核状态与审核意见）。
--
-- review_rounds：平台观察到的每一轮审核的结果（internal/reviews）。同一件作品同一个 apply_review_time（列表行的原文，UTC）是同一轮：
-- 结果变了（审核中 → 驳回）更新这一行、last_seen_at 跟着变；新的一轮新开一行。
--   status            最后一次看到时作品列表里的状态原文
--   op_time / op_at   审核反馈的 op_time 原文 / 换成的 Unix 秒（这一轮最近一次审核动作的时刻）
--   pack_error_code   打包错误码（机审驳回见过 41）
--   feedback          审核意见原文（rich_feedback、feedback、content 里第一个不空的；可能是 HTML；最多 64 KiB）。网易给作者看的
--                     文字：只存库，只经需要权限的接口给出，不进日志、不进审计详情
--   source            最后一次是从哪里读到的：notify 通知取驳回原因时顺带、refresh 人点的刷新、operation 作品操作写完之后安排的
-- review_reads：每件作品最近一次读审核反馈的时刻和结果（ok 读到了、none 网易说没有——从未提审、failed 没读成），due_at 是作品
-- 操作写完之后安排的下一次读（works 的后台到点读，读完清空）。
CREATE TABLE review_rounds (
    id                INTEGER PRIMARY KEY,
    listing_id        INTEGER NOT NULL REFERENCES listings(id),
    apply_review_time TEXT NOT NULL CHECK (length(apply_review_time) <= 64),
    status            TEXT NOT NULL CHECK (length(status) <= 64),
    op_time           TEXT CHECK (op_time IS NULL OR length(op_time) <= 64),
    op_at             INTEGER,
    pack_error_code   INTEGER,
    feedback          TEXT CHECK (feedback IS NULL OR length(CAST(feedback AS BLOB)) <= 65536),
    source            TEXT NOT NULL CHECK (source IN ('notify', 'refresh', 'operation')),
    first_seen_at     INTEGER NOT NULL,
    last_seen_at      INTEGER NOT NULL,
    UNIQUE (listing_id, apply_review_time)
) STRICT;

CREATE TABLE review_reads (
    listing_id INTEGER PRIMARY KEY REFERENCES listings(id),
    fetched_at INTEGER,
    outcome    TEXT CHECK (outcome IS NULL OR outcome IN ('ok', 'none', 'failed')),
    due_at     INTEGER
) STRICT;
CREATE INDEX idx_review_reads_due ON review_reads(due_at) WHERE due_at IS NOT NULL;
