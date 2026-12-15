-- 单件推广位申请。一次人工确认对应一个随机编号，原始业务回复、上传凭证和签名不入库。
-- 素材版本不可变。上传回执只在同一笔申请等待继续时保留公开图片地址。
CREATE TABLE promotion_applications (
    id              TEXT PRIMARY KEY CHECK (length(id)=32 AND id NOT GLOB '*[^0-9a-f]*'),
    account_id      INTEGER NOT NULL REFERENCES netease_accounts(id),
    developer       TEXT NOT NULL CHECK (length(developer)=64),
    component_id    INTEGER NOT NULL,
    version         INTEGER NOT NULL,
    item_id         TEXT NOT NULL CHECK (length(item_id)=19 AND item_id NOT GLOB '*[^0-9]*'),
    item_name       TEXT NOT NULL,
    start_time      INTEGER NOT NULL CHECK (start_time>0),
    rule_version    INTEGER NOT NULL CHECK (rule_version>=0),
    fingerprint     TEXT NOT NULL CHECK (length(fingerprint)=64),
    baseline_ids    TEXT NOT NULL CHECK (json_valid(baseline_ids) AND json_type(baseline_ids)='array'),
    state           TEXT NOT NULL CHECK (state IN ('checking','uploading','submitting','verifying','confirm','unknown','done','failed','cancelled')),
    reason          TEXT NOT NULL DEFAULT '',
    image_url       TEXT NOT NULL DEFAULT '',
    request_digest  TEXT NOT NULL DEFAULT '' CHECK (length(request_digest) IN (0,64)),
    attempt         INTEGER NOT NULL DEFAULT 0 CHECK (attempt BETWEEN 0 AND 2),
    repeat_pending  INTEGER NOT NULL DEFAULT 0 CHECK (repeat_pending IN (0,1)),
    remote_id       TEXT NOT NULL DEFAULT '',
    receipt_conflict INTEGER NOT NULL DEFAULT 0 CHECK (receipt_conflict IN (0,1)),
    recent          INTEGER NOT NULL CHECK (recent IN (0,1)),
    expires_at      INTEGER NOT NULL,
    sent_at         INTEGER NOT NULL DEFAULT 0,
    started_by      INTEGER REFERENCES users(id) ON DELETE SET NULL,
    confirmed_by    INTEGER REFERENCES users(id) ON DELETE SET NULL,
    created_at      INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    FOREIGN KEY (component_id,account_id) REFERENCES components(id,account_id),
    FOREIGN KEY (component_id,version) REFERENCES promotion_materials(component_id,version),
    CHECK (state<>'confirm' OR (attempt=1 AND repeat_pending=1 AND image_url<>'')),
    CHECK (state<>'submitting' OR (attempt>0 AND length(request_digest)=64 AND image_url<>'')),
    CHECK (state<>'done' OR remote_id<>''),
    CHECK (state NOT IN ('done','failed','cancelled') OR image_url='')
) STRICT, WITHOUT ROWID;

-- 同一开发者只允许一笔未了结的操作。等待二次确认或回执不明时，也不能绕过占位再发。
CREATE UNIQUE INDEX promotion_active_developer ON promotion_applications(developer)
    WHERE state NOT IN ('done','failed','cancelled');
CREATE UNIQUE INDEX promotion_once_per_work ON promotion_applications(developer,start_time,item_id)
    WHERE state NOT IN ('failed','cancelled');
CREATE UNIQUE INDEX promotion_once_per_component ON promotion_applications(developer,start_time,component_id)
    WHERE state NOT IN ('failed','cancelled');
CREATE UNIQUE INDEX promotion_confirmed_receipt ON promotion_applications(developer,remote_id)
    WHERE state='done';
CREATE INDEX promotion_operations_by_account ON promotion_applications(account_id,created_at DESC,id);
