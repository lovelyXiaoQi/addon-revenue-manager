-- b83（r10 复查的修复，发往网易第二轮）。
--
-- submission_sends：
--   match_cache   核对时平台自己认过的"写之后新出现的作品"：作品编号 → {match, why}（same 就是这次建成的、different 认出来不是）。
--                 读不到的不记，下次再认
--   abandoned_at  结果不明 / 等确认排队之后由人"放弃"（不写网易）的时刻；提交随之结束（state cancelled）
--
-- uncertain_creates：网易账号名下"未了结的新建"——一份提交的新建写结果不明（或要排队确认）时记下它的基线（写之前作品列表里全部
-- 作品的编号、第一次写的时刻、作品名）和回执里认作品用的（资源包的 md5、别的文件的地址）。之后这个账号任何一份提交新建写之前
-- 都拿它再查一遍列表：有不在基线里、又认不出是别的作品的就不写。这份提交算成功（resolution sent）、或者核对时认出了它建成的那
-- 一件（matched）才了结；撤销、放弃都不了结。不删除。
--   excluded      认出来不是它的作品编号（JSON 数组，之后不再读）
ALTER TABLE submission_sends ADD COLUMN match_cache TEXT CHECK (match_cache IS NULL OR json_valid(match_cache));
ALTER TABLE submission_sends ADD COLUMN abandoned_at INTEGER;

CREATE TABLE uncertain_creates (
    id              INTEGER PRIMARY KEY,
    account_id      INTEGER NOT NULL REFERENCES netease_accounts(id),
    submission_id   INTEGER REFERENCES submissions(id) ON DELETE SET NULL,
    item_name       TEXT NOT NULL,
    items_before    TEXT NOT NULL CHECK (json_valid(items_before)),
    first_write_at  INTEGER,
    uncertain_at    INTEGER NOT NULL,
    marks           TEXT NOT NULL CHECK (json_valid(marks)),
    excluded        TEXT CHECK (excluded IS NULL OR json_valid(excluded)),
    created_at      INTEGER NOT NULL,
    resolved_at     INTEGER,
    resolution      TEXT CHECK (resolution IS NULL OR resolution IN ('sent', 'matched')),
    matched_item_id TEXT CHECK (matched_item_id IS NULL OR (length(matched_item_id) = 19 AND matched_item_id NOT GLOB '*[^0-9]*')),
    CHECK ((resolved_at IS NULL) = (resolution IS NULL))
) STRICT;

CREATE INDEX idx_uncertain_creates_open ON uncertain_creates(account_id) WHERE resolved_at IS NULL;
CREATE UNIQUE INDEX idx_uncertain_creates_submission ON uncertain_creates(submission_id)
    WHERE resolved_at IS NULL AND submission_id IS NOT NULL;
