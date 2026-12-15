-- 每个账号默认关闭，只有人工核过时间及组件版本后才会有授权。
CREATE TABLE promotion_schedules (
    account_id      INTEGER PRIMARY KEY REFERENCES netease_accounts(id),
    revision        INTEGER NOT NULL CHECK(revision>0),
    developer       TEXT NOT NULL CHECK(length(developer)=64),
    enabled         INTEGER NOT NULL CHECK(enabled IN (0,1)),
    rule_version    INTEGER NOT NULL CHECK(rule_version>=0),
    end_time        TEXT NOT NULL CHECK(length(end_time)=5 AND strftime('%H:%M',end_time) IS end_time AND end_time<'24:00'),
    through_day     TEXT NOT NULL CHECK(date(through_day) IS through_day),
    materials       TEXT NOT NULL CHECK(json_valid(materials) AND json_type(materials)='array' AND json_array_length(materials)>0),
    recent_hash     TEXT NOT NULL DEFAULT '' CHECK(length(recent_hash) IN (0,64)),
    repeat_hash     TEXT NOT NULL DEFAULT '' CHECK(length(repeat_hash) IN (0,64)),
    approved_by     INTEGER REFERENCES users(id) ON DELETE SET NULL,
    approved_at     INTEGER NOT NULL,
    updated_at      INTEGER NOT NULL,
    reason          TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE UNIQUE INDEX promotion_schedule_active_developer ON promotion_schedules(developer) WHERE enabled=1;

-- 执行周、展示周都是北京周一零时。计划时刻和本段终点持久化，重启不重抽、不集中补发。
-- 调整授权只替换未用的未来时段。每个时段最多关联一次申请，共用单件申请的防重与回查。
CREATE TABLE promotion_slots (
    developer       TEXT NOT NULL CHECK(length(developer)=64),
    execution_week  INTEGER NOT NULL,
    ordinal         INTEGER NOT NULL CHECK(ordinal BETWEEN 1 AND 5),
    account_id      INTEGER NOT NULL REFERENCES netease_accounts(id),
    revision        INTEGER NOT NULL CHECK(revision>0),
    display_week    INTEGER NOT NULL,
    run_at          INTEGER NOT NULL,
    end_at          INTEGER NOT NULL,
    state           TEXT NOT NULL CHECK(state IN ('scheduled','checking','linked','missed','skipped','cancelled')),
    reason          TEXT NOT NULL DEFAULT '',
    operation_id    TEXT UNIQUE REFERENCES promotion_applications(id),
    updated_at      INTEGER NOT NULL,
    PRIMARY KEY(developer,execution_week,ordinal),
    CHECK((state='linked')=(operation_id IS NOT NULL)),
    CHECK(run_at>=execution_week AND end_at>run_at AND end_at<=execution_week+604800),
    CHECK(display_week-execution_week IN (1209600,1814400,2419200))
) STRICT, WITHOUT ROWID;
CREATE INDEX promotion_slots_due ON promotion_slots(state,run_at);
CREATE INDEX promotion_slots_account ON promotion_slots(account_id,execution_week,run_at);
ALTER TABLE promotion_applications ADD COLUMN automatic INTEGER NOT NULL DEFAULT 0 CHECK(automatic IN (0,1));
