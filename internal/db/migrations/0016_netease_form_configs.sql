-- 二期：宣传图图位接上网易的作品表单配置（mc_consts，见 internal/netease 的 FormConfig、internal/formconfig）。
-- 从上一版的库原地升级：加一张表；提交的文件、上传会话两张表的图位编号放宽。
--
-- netease_form_configs：每个网易账号最近一次读到的表单配置（网易给所有开发者的公开配置，整份几十 KB），由定时任务在
-- 没读过、或者读到已经超过 24 小时时去读（internal/flow 的 refreshDueFormConfigs）。一个账号一行，主键就是 account_id
-- （账号不删，不用级联）。
--   raw            最近一次读成功的 data 原文（JSON）；还没读成功过时为空
--   sha256         raw 的 SHA-256（十六进制）：内容没变时只更新 fetched_at，不重写原文
--   fetched_at     最近一次读成功的时刻；changed_at 原文最近一次变了的时刻（第一次读到也算）
--   failures       从最近一次读成功（没成功过就是从头）起连续失败的次数；读成功清零
--   last_error / last_error_at  最近一次失败的说明和时刻（读成功时清掉）
CREATE TABLE netease_form_configs (
    account_id    INTEGER PRIMARY KEY REFERENCES netease_accounts(id),
    raw           TEXT CHECK (raw IS NULL OR (json_valid(raw) AND json_type(raw) = 'object')),
    sha256        TEXT CHECK (sha256 IS NULL OR length(sha256) = 64),
    fetched_at    INTEGER,
    changed_at    INTEGER,
    failures      INTEGER NOT NULL DEFAULT 0 CHECK (failures >= 0),
    last_error    TEXT,
    last_error_at INTEGER,
    CHECK ((raw IS NULL) = (sha256 IS NULL) AND (raw IS NULL) = (fetched_at IS NULL) AND (raw IS NULL) = (changed_at IS NULL)),
    CHECK ((failures = 0) = (last_error_at IS NULL)),
    CHECK ((last_error IS NULL) = (last_error_at IS NULL)),
    CHECK (raw IS NOT NULL OR failures > 0)
) STRICT;

-- 图位编号：0015 写的是 0–1000，真机的轮播图是 1001–1005（手机版 1001–1003），放宽到 0–99999。SQLite 改不了 CHECK，
-- 照 0012 的做法原样重建这两张表：各列原样搬过去，submission_files 的自增计数接着原来的（编号不复用）。没有别的表引用它们。
CREATE TABLE submission_files_v2 (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    submission_id INTEGER NOT NULL REFERENCES submissions(id),
    role          TEXT NOT NULL CHECK (role IN ('package', 'image', 'video', 'video_cover', 'proof', 'detail_image')),
    slot          INTEGER CHECK (slot IS NULL OR slot BETWEEN 0 AND 99999),
    name          TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    size          INTEGER NOT NULL CHECK (size > 0),
    sha256        TEXT NOT NULL CHECK (length(sha256) = 64),
    content_type  TEXT NOT NULL,
    meta          TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(meta)),
    path          TEXT NOT NULL,
    uploaded_by   INTEGER REFERENCES users(id) ON DELETE SET NULL,
    uploaded_at   INTEGER NOT NULL,
    receipt       TEXT,
    purged_at     INTEGER,
    CHECK ((role = 'image') = (slot IS NOT NULL))
) STRICT;
INSERT INTO submission_files_v2 (id, submission_id, role, slot, name, size, sha256, content_type, meta, path, uploaded_by, uploaded_at,
    receipt, purged_at)
SELECT id, submission_id, role, slot, name, size, sha256, content_type, meta, path, uploaded_by, uploaded_at, receipt, purged_at
  FROM submission_files;
DELETE FROM sqlite_sequence WHERE name = 'submission_files_v2';
INSERT INTO sqlite_sequence (name, seq) SELECT 'submission_files_v2', seq FROM sqlite_sequence WHERE name = 'submission_files';
DROP TABLE submission_files;
ALTER TABLE submission_files_v2 RENAME TO submission_files;
CREATE INDEX idx_submission_files_submission ON submission_files(submission_id);
CREATE UNIQUE INDEX idx_submission_files_position ON submission_files(submission_id, role, COALESCE(slot, -1))
    WHERE role <> 'detail_image';

CREATE TABLE upload_sessions_v2 (
    id            TEXT PRIMARY KEY CHECK (length(id) = 64),
    submission_id INTEGER NOT NULL REFERENCES submissions(id),
    role          TEXT NOT NULL CHECK (role IN ('package', 'image', 'video', 'video_cover', 'proof', 'detail_image')),
    slot          INTEGER CHECK (slot IS NULL OR slot BETWEEN 0 AND 99999),
    name          TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    size          INTEGER NOT NULL CHECK (size > 0),
    sha256        TEXT CHECK (sha256 IS NULL OR length(sha256) = 64),
    received      INTEGER NOT NULL DEFAULT 0 CHECK (received >= 0 AND received <= size),
    hash_state    BLOB,
    user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    CHECK ((role = 'image') = (slot IS NOT NULL))
) STRICT, WITHOUT ROWID;
INSERT INTO upload_sessions_v2 (id, submission_id, role, slot, name, size, sha256, received, hash_state, user_id, created_at, updated_at,
    expires_at)
SELECT id, submission_id, role, slot, name, size, sha256, received, hash_state, user_id, created_at, updated_at, expires_at
  FROM upload_sessions;
DROP TABLE upload_sessions;
ALTER TABLE upload_sessions_v2 RENAME TO upload_sessions;
CREATE INDEX idx_upload_sessions_submission ON upload_sessions(submission_id);
CREATE INDEX idx_upload_sessions_expires ON upload_sessions(expires_at);
