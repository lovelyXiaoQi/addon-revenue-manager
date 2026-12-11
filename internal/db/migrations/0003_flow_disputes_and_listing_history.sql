-- 0003：流水争议、上架的历史事实、作品连续缺席的次数、网易身份（账目与流水修复第四轮）。从 0002 的库原地升级，数据不丢。

-- ───────────────────── 上架的历史事实 ─────────────────────
-- 网易作品列表里的 status、online_time 每次刷新都会被覆盖成最新值，不能代表历史。这里记两件不会回退的事：
--   ever_listed      曾经确认上架过：见过一次 status = 'online' 或非空的上架时间，或者库里有过它的订单，就永久为 1。
--                    之后网易把上架时间清空、状态改掉，也不再算"从未上架"。
--   listed_seen_day  亲眼看见它从"从未上架"变成上架的那一天（北京日期 YYYY-MM-DD）；没看见过就是 NULL。
--                    "上架之前的日子不用拉、不算缺口"只对有这一天的作品成立。
--   absent_count     连续几次完整的作品列表里没有它（真的见到——哪怕是在不完整的列表里——就清零），到 2 才记消失。
--
-- 已有的行：有上架时间（去掉首尾空白后不为空，空白字符同 catalog.NeverListed）、状态是 online、或者有过订单的，
-- ever_listed 记 1；listed_seen_day 一律留空（升级之前没有亲眼看见过转变）；absent_count 从 0 开始。
ALTER TABLE listings ADD COLUMN ever_listed INTEGER NOT NULL DEFAULT 0 CHECK (ever_listed IN (0, 1));
ALTER TABLE listings ADD COLUMN listed_seen_day TEXT CHECK (listed_seen_day IS NULL OR date(listed_seen_day) IS listed_seen_day);
ALTER TABLE listings ADD COLUMN absent_count INTEGER NOT NULL DEFAULT 0 CHECK (absent_count >= 0);
UPDATE listings SET ever_listed = 1
 WHERE trim(COALESCE(online_time, ''), char(9, 10, 11, 12, 13, 32, 160, 5760, 8192, 8193, 8194, 8195, 8196, 8197, 8198, 8199,
                                             8200, 8201, 8202, 8232, 8233, 8239, 8287, 12288, 65279)) <> ''
    OR COALESCE(status, '') = 'online'
    OR EXISTS (SELECT 1 FROM flow_daily f WHERE f.listing_id = listings.id AND f.order_count > 0);

-- 连续缺席改按每个上架项自己记（上面的 absent_count），"上一次完整列表的时刻"不再使用。
DELETE FROM settings WHERE key LIKE 'catalog.complete_list.%';

-- ───────────────────── 流水争议 ─────────────────────
-- 重拉时网易给的某一天比库里少（开头一段变成零单、整段为空、某天订单数变少）：库里的值保留，这一天记成没拉全
-- （flow_daily.fetched_at 清成 0），并在这里记一条，等人裁决。同一个"组件 × 平台"同一天最多一条没裁决的；之后
-- 网易再给少的，更新这一条的上游值、所属的那次拉取和最近一次看到的时刻。
--   kind        lead_zero（开头一段变成零单）/ empty（整段为空）/ shrunk（某天变少）
--   batch       属于哪一次拉取（同一次拉回来的争议可以整组裁决：跨日的更正要整组采用，不然会重复计入）
--   old_*       库里的值和它原来的取数时刻（裁决"保留库里的"时用来恢复）
--   new_*       上游这次给的值和这次的取数开始时刻（裁决"采用上游的"时写进流水）
--   resolution  NULL 没裁决；keep 保留库里的（上游以后还给同一个值不再报、也不覆盖）；accept 采用上游的；
--               superseded 没裁决之前，上游又给了不少于库里的数（照常写进流水，这一条自动了结，resolved_by 为空）
CREATE TABLE flow_disputes (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    listing_id          INTEGER NOT NULL REFERENCES listings(id),
    day                 TEXT NOT NULL CHECK (date(day) IS day),
    kind                TEXT NOT NULL CHECK (kind IN ('lead_zero', 'empty', 'shrunk')),
    batch               TEXT NOT NULL,
    old_order_count     INTEGER NOT NULL,
    old_refund_count    INTEGER NOT NULL,
    old_gross_diamonds  INTEGER NOT NULL,
    old_refund_diamonds INTEGER NOT NULL,
    old_net_diamonds    INTEGER NOT NULL,
    old_fetched_at      INTEGER NOT NULL,
    new_order_count     INTEGER NOT NULL,
    new_refund_count    INTEGER NOT NULL,
    new_gross_diamonds  INTEGER NOT NULL,
    new_refund_diamonds INTEGER NOT NULL,
    new_net_diamonds    INTEGER NOT NULL,
    new_fetched_at      INTEGER NOT NULL,
    first_seen_at       INTEGER NOT NULL,
    last_seen_at        INTEGER NOT NULL,
    resolution          TEXT CHECK (resolution IN ('keep', 'accept', 'superseded')),
    resolved_by         INTEGER REFERENCES users(id) ON DELETE SET NULL,
    resolved_at         INTEGER,
    CHECK ((resolution IS NULL) = (resolved_at IS NULL)),
    CHECK (new_order_count < old_order_count)
) STRICT;
CREATE UNIQUE INDEX idx_flow_disputes_open ON flow_disputes(listing_id, day) WHERE resolution IS NULL;
CREATE INDEX idx_flow_disputes_listing ON flow_disputes(listing_id, day);
CREATE INDEX idx_flow_disputes_batch ON flow_disputes(batch);

-- ───────────────────── 网易身份 ─────────────────────
-- 网易 users/me 回复里的 user_id：第一次登录、导入 Cookie、检查成功时记下；之后换成另一个网易身份的凭据一律拒绝、
-- 不保存（同一个本地账号的作品、流水、作品列表的缺席记录都按它记，混进别人的会算错账）。NULL = 还没记过。
ALTER TABLE netease_accounts ADD COLUMN netease_user_id TEXT;
