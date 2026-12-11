-- b87（r11 评审的修复）。
--
-- uncertain_creates 照 0018 的做法重建（SQLite 改不了 CHECK），多两样：
--   resolution    多一种 not_created：人手动了结（离那次写至少 24 小时、刚读的作品列表完整、基线之后新出现的作品里没有同名的、
--                 请求带 confirmed_not_on_netease；审计记下当时列出的全部作品编号）。matched 也可以由人手动选中（基线之后新出现的
--                 一件），或者由另一份提交核对时"算成功并选中认出来的那件" / "这是另一件作品"了结
--   resolved_by   手动了结的人（自动了结时为空；删账号时置空）
--
-- submission_sends.uncertain_create_id：新建写之前被账号名下那条未了结的新建挡住（uncertain_create_found、
-- uncertain_create_unresolved）时是哪一条，页面好引过去；重新发送时清空。
CREATE TABLE uncertain_creates_v2 (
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
    resolution      TEXT CHECK (resolution IS NULL OR resolution IN ('sent', 'matched', 'not_created')),
    matched_item_id TEXT CHECK (matched_item_id IS NULL OR (length(matched_item_id) = 19 AND matched_item_id NOT GLOB '*[^0-9]*')),
    resolved_by     INTEGER REFERENCES users(id) ON DELETE SET NULL,
    CHECK ((resolved_at IS NULL) = (resolution IS NULL))
) STRICT;

INSERT INTO uncertain_creates_v2 (id, account_id, submission_id, item_name, items_before, first_write_at, uncertain_at, marks, excluded,
    created_at, resolved_at, resolution, matched_item_id)
SELECT id, account_id, submission_id, item_name, items_before, first_write_at, uncertain_at, marks, excluded, created_at, resolved_at,
    resolution, matched_item_id FROM uncertain_creates;

DROP TABLE uncertain_creates;
ALTER TABLE uncertain_creates_v2 RENAME TO uncertain_creates;

CREATE INDEX idx_uncertain_creates_open ON uncertain_creates(account_id) WHERE resolved_at IS NULL;
CREATE UNIQUE INDEX idx_uncertain_creates_submission ON uncertain_creates(submission_id)
    WHERE resolved_at IS NULL AND submission_id IS NOT NULL;

ALTER TABLE submission_sends ADD COLUMN uncertain_create_id INTEGER REFERENCES uncertain_creates(id);
