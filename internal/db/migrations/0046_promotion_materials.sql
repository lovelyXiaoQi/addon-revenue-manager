-- 推广位排期预演。只保存本地素材和预演参数，不建执行任务，不改变网易申请记录。
-- 原图单独按内容存放，随数据库备份/恢复。换文案不复制图片，上传提交单的临时文件清理不涉及这里。
CREATE TABLE promotion_images (
    sha256      TEXT PRIMARY KEY CHECK (length(sha256) = 64 AND sha256 NOT GLOB '*[^0-9a-f]*'),
    format      TEXT NOT NULL CHECK (format IN ('png', 'jpeg')),
    width       INTEGER NOT NULL CHECK (width = 940),
    height      INTEGER NOT NULL CHECK (height = 450),
    size        INTEGER NOT NULL CHECK (size BETWEEN 1 AND 10485760),
    data        BLOB NOT NULL CHECK (length(data) = size),
    created_at  INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

-- 每次保存生成一个完整版本。item_id 是当时对应的手机版作品号，和组件及账号一起核对。
-- overrides 是按北京周一标记的活动、更新文案。未设适用期时，只有经确认的常规文案可以跨周复用。
CREATE TABLE promotion_materials (
    component_id    INTEGER NOT NULL,
    account_id      INTEGER NOT NULL,
    version         INTEGER NOT NULL CHECK (version > 0),
    item_id         TEXT NOT NULL CHECK (length(item_id) BETWEEN 1 AND 32 AND item_id NOT GLOB '*[^0-9]*'),
    mode            TEXT NOT NULL CHECK (mode IN ('off', 'priority', 'rotate')),
    feature         TEXT NOT NULL CHECK (length(feature) <= 2000),
    activity        TEXT NOT NULL CHECK (length(activity) <= 2000),
    update_text     TEXT NOT NULL CHECK (length(update_text) <= 2000),
    extra           TEXT NOT NULL CHECK (length(extra) <= 2000),
    regular         INTEGER NOT NULL CHECK (regular IN (0,1)),
    valid_from      TEXT NOT NULL,
    valid_until     TEXT NOT NULL,
    overrides       TEXT NOT NULL CHECK (json_valid(overrides) AND json_type(overrides) = 'array' AND json_array_length(overrides) <= 26),
    image_sha256    TEXT REFERENCES promotion_images(sha256),
    image_confirmed INTEGER NOT NULL CHECK (image_confirmed IN (0,1) AND (image_confirmed = 0 OR image_sha256 IS NOT NULL)),
    updated_by      INTEGER REFERENCES users(id) ON DELETE SET NULL,
    updated_at      INTEGER NOT NULL,
    PRIMARY KEY (component_id, version),
    FOREIGN KEY (component_id, account_id) REFERENCES components(id, account_id),
    CHECK ((valid_from = '' AND valid_until = '') OR
           (length(valid_from) = 10 AND length(valid_until) = 10 AND date(valid_from) IS valid_from AND
            date(valid_until) IS valid_until AND valid_until >= valid_from))
) STRICT, WITHOUT ROWID;

-- 仅用于预演。没有配置时按每周 5 件、提前两周、周一 10 点（北京时间）预演。
CREATE TABLE promotion_rules (
    account_id  INTEGER PRIMARY KEY REFERENCES netease_accounts(id),
    version     INTEGER NOT NULL CHECK (version > 0),
    weekly_cap  INTEGER NOT NULL CHECK (weekly_cap BETWEEN 1 AND 5),
    lead_weeks  INTEGER NOT NULL CHECK (lead_weeks BETWEEN 2 AND 4),
    weekday     INTEGER NOT NULL CHECK (weekday BETWEEN 1 AND 7),
    run_time    TEXT NOT NULL CHECK (length(run_time) = 5 AND strftime('%H:%M', run_time) IS run_time AND run_time < '24:00'),
    updated_by  INTEGER REFERENCES users(id) ON DELETE SET NULL,
    updated_at  INTEGER NOT NULL
) STRICT;
