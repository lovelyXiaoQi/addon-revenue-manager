-- 二期：同步生成电脑版——提交里多一种文件用途 pc_image（电脑版宣传图，带图位编号；图位表是表单配置的 channel.comp，和手机版
-- 的 image 分开：同一个编号在两边是不同的图位）。SQLite 改不了 CHECK，照 0016 的做法原样重建两张表：各列原样搬过去，
-- submission_files 的自增计数接着原来的（编号不复用）。没有别的表引用它们。
CREATE TABLE submission_files_v3 (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    submission_id INTEGER NOT NULL REFERENCES submissions(id),
    role          TEXT NOT NULL CHECK (role IN ('package', 'image', 'video', 'video_cover', 'proof', 'detail_image', 'pc_image')),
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
    CHECK ((role IN ('image', 'pc_image')) = (slot IS NOT NULL))
) STRICT;
INSERT INTO submission_files_v3 (id, submission_id, role, slot, name, size, sha256, content_type, meta, path, uploaded_by, uploaded_at,
    receipt, purged_at)
SELECT id, submission_id, role, slot, name, size, sha256, content_type, meta, path, uploaded_by, uploaded_at, receipt, purged_at
  FROM submission_files;
DELETE FROM sqlite_sequence WHERE name = 'submission_files_v3';
INSERT INTO sqlite_sequence (name, seq) SELECT 'submission_files_v3', seq FROM sqlite_sequence WHERE name = 'submission_files';
DROP TABLE submission_files;
ALTER TABLE submission_files_v3 RENAME TO submission_files;
CREATE INDEX idx_submission_files_submission ON submission_files(submission_id);
CREATE UNIQUE INDEX idx_submission_files_position ON submission_files(submission_id, role, COALESCE(slot, -1))
    WHERE role <> 'detail_image';

CREATE TABLE upload_sessions_v3 (
    id            TEXT PRIMARY KEY CHECK (length(id) = 64),
    submission_id INTEGER NOT NULL REFERENCES submissions(id),
    role          TEXT NOT NULL CHECK (role IN ('package', 'image', 'video', 'video_cover', 'proof', 'detail_image', 'pc_image')),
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
    CHECK ((role IN ('image', 'pc_image')) = (slot IS NOT NULL))
) STRICT, WITHOUT ROWID;
INSERT INTO upload_sessions_v3 (id, submission_id, role, slot, name, size, sha256, received, hash_state, user_id, created_at, updated_at,
    expires_at)
SELECT id, submission_id, role, slot, name, size, sha256, received, hash_state, user_id, created_at, updated_at, expires_at
  FROM upload_sessions;
DROP TABLE upload_sessions;
ALTER TABLE upload_sessions_v3 RENAME TO upload_sessions;
CREATE INDEX idx_upload_sessions_submission ON upload_sessions(submission_id);
CREATE INDEX idx_upload_sessions_expires ON upload_sessions(expires_at);
