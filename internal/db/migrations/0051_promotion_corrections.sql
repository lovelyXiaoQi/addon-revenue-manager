-- 网易申请记录里要求更正的那些（状态 to_modify，记录页的「待更正」；b175）。推广位页面完整读到一个账号两端的申请记录时按账号
-- 整批替换：这次读到的写进来，这次已经没有的删掉。总览的待处理、侧栏「推广位」的角标读它，服务重启后照样在。
-- 只存给人看、定位用的几项，不存网易的原始回复。网易账号删掉时跟着删。
CREATE TABLE promotion_corrections (
    account_id     INTEGER NOT NULL REFERENCES netease_accounts(id) ON DELETE CASCADE,
    application_id TEXT NOT NULL CHECK (length(application_id) BETWEEN 1 AND 100),
    platform       TEXT NOT NULL CHECK (platform IN ('pe','pc')),
    item_id        TEXT NOT NULL CHECK (length(item_id) <= 32 AND item_id NOT GLOB '*[^0-9]*'),
    item_name      TEXT NOT NULL CHECK (length(item_name) <= 200),
    start_time     INTEGER NOT NULL,
    applied_at     INTEGER NOT NULL,
    seen_at        INTEGER NOT NULL,
    PRIMARY KEY (account_id, application_id)
) STRICT, WITHOUT ROWID;
