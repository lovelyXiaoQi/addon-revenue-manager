-- 二期：评审复查（b49）。从上一版的库原地升级。
--
-- submissions.review_decision：最近一次审批动作——returned 退回、approved 批准、cancelled 审批人撤销；没有过时为空。再提交、
-- 撤回、提交人自己撤销都不清它。reviewed_by、reviewed_at、review_note 说的就是这一次。上一版的行按已有的列补上：
-- 有 reviewed_at 的，已批准的是 approved；已撤销、而且审批时刻不早于结束时刻的（审批人撤销时两者是同一刻）是 cancelled；
-- 别的（草稿、待审批、已退回，或者退回之后提交人自己撤销的）是 returned——只有退回会让提交回到能改的状态。
ALTER TABLE submissions ADD COLUMN review_decision TEXT
    CHECK (review_decision IS NULL OR review_decision IN ('returned', 'approved', 'cancelled'));
UPDATE submissions SET review_decision = CASE
    WHEN reviewed_at IS NULL THEN NULL
    WHEN state = 'approved' THEN 'approved'
    WHEN state = 'cancelled' AND ended_at IS NOT NULL AND reviewed_at >= ended_at THEN 'cancelled'
    ELSE 'returned' END;

-- submission_bases 照 0012 的做法重建（SQLite 改不了 CHECK）：
--   - 快照的原文（raw）随文件清理一起清空（提交结束满 14 天，或者提交人撤销自己的当场清），对照用的 form、extra 留着：
--     原文可以为空而 form 在；"读到过"看 form（fetched_at、extra 跟着它）。
--   - timeouts：连续读超时的次数（读成功、要求重读时清零）。超时的留着 pending 自动再读，连续 3 次才记 failed。
CREATE TABLE submission_bases_v2 (
    submission_id INTEGER PRIMARY KEY REFERENCES submissions(id),
    status        TEXT NOT NULL CHECK (status IN ('pending', 'ready', 'failed')),
    seed          TEXT CHECK (seed IS NULL OR (json_valid(seed) AND json_type(seed) = 'object')),
    raw           TEXT CHECK (raw IS NULL OR (json_valid(raw) AND json_type(raw) = 'object')),
    form          TEXT CHECK (form IS NULL OR (json_valid(form) AND json_type(form) = 'object')),
    extra         TEXT CHECK (extra IS NULL OR (json_valid(extra) AND json_type(extra) = 'object')),
    info_images   TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(info_images) AND json_type(info_images) = 'array'),
    fetched_at    INTEGER,
    requested_at  INTEGER NOT NULL,
    error         TEXT,
    error_at      INTEGER,
    prefilled_at  INTEGER,
    timeouts      INTEGER NOT NULL DEFAULT 0 CHECK (timeouts >= 0),
    CHECK ((form IS NULL) = (fetched_at IS NULL) AND (form IS NULL) = (extra IS NULL)),
    CHECK (raw IS NULL OR form IS NOT NULL),
    CHECK (status <> 'ready' OR form IS NOT NULL),
    CHECK ((status = 'failed') = (error IS NOT NULL)),
    CHECK ((error IS NULL) = (error_at IS NULL))
) STRICT;
INSERT INTO submission_bases_v2 (submission_id, status, seed, raw, form, extra, info_images, fetched_at, requested_at, error, error_at,
    prefilled_at)
SELECT submission_id, status, seed, raw, form, extra, info_images, fetched_at, requested_at, error, error_at, prefilled_at
  FROM submission_bases;
DROP TABLE submission_bases;
ALTER TABLE submission_bases_v2 RENAME TO submission_bases;
CREATE INDEX idx_submission_bases_pending ON submission_bases(requested_at) WHERE status = 'pending';
