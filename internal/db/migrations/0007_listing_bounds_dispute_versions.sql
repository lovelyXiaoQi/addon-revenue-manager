-- 0007：上架下限只信亲眼确认过的"没上架"、流水争议的版本和关联日、网易身份不符后的取数暂停（账本与流水修复第五轮）。
-- 从 0006 的库原地升级，数据不丢。

-- ───────────────────── 上架下限 ─────────────────────
-- 网易的 online_time 会被后来的时间覆盖（下架再上架、平台侧的批量操作），不能用来说"那之前没有销售"；0003 的
-- listed_seen_day（看见上架的那一天）配合 online_time 定的下限也会因此往后挪。改成只看平台自己确认过的事实：
--   unlisted_seen_day  最后一次在网易作品列表（完整的或不完整的）里看到它、它还是"从未上架"的那一天（北京日期）。
--                      它还没上过架时每次镜像都换成那一次的；上架之后不再更新
--   listed_from_day    上架下限（北京日期）：亲眼看见它从"从未上架"变成上架的那一次，定格成那时的 unlisted_seen_day
--                      ——在确认它还没上架的那一天之前不可能有销售。定格之后永不改动；NULL = 没有下限，每天都要拉全
-- listed_seen_day 照旧记看见转变的那一天，只作记录，不再参与下限。
--
-- 已有的行：两列都是 NULL。已有 listed_seen_day 的行原来的下限可能偏晚，一律清掉、整段照常拉；还没上过架的，下一次
-- 镜像时记下 unlisted_seen_day。
ALTER TABLE listings ADD COLUMN unlisted_seen_day TEXT CHECK (unlisted_seen_day IS NULL OR date(unlisted_seen_day) IS unlisted_seen_day);
ALTER TABLE listings ADD COLUMN listed_from_day TEXT CHECK (listed_from_day IS NULL OR date(listed_from_day) IS listed_from_day);

-- ───────────────────── 流水争议的版本 ─────────────────────
--   version  上游候选值（new_*）每变一次加一。裁决时调用方带上它看到的版本，不一样就整组不做（flow.ResolveDisputesSeen）
-- 已有的行：1。
ALTER TABLE flow_disputes ADD COLUMN version INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1);

-- ───────────────────── 流水争议的关联日 ─────────────────────
-- 同一次拉取里有的日子比库里少（成了争议）、有的日子比库里多（照常写进了流水）：多出来的可能就是少掉的那几单挪过去的
-- （比如一笔订单从旧期最后一天挪到新期第一天），在这批争议裁决之前两边都可能算一次。多的那些日子记在这里，挂在这次
-- 拉取涉及的争议批次（flow_disputes.batch）上；批次里还有没裁决的争议时算数（flow.OpenDisputeLinks）。
--   old_* / new_*  这一天写入前、后的订单数和净钻石
-- 已有的库：一行都没有（升级之前没有记过）。
CREATE TABLE flow_dispute_links (
    batch            TEXT NOT NULL,
    listing_id       INTEGER NOT NULL REFERENCES listings(id),
    day              TEXT NOT NULL CHECK (date(day) IS day),
    old_order_count  INTEGER NOT NULL,
    old_net_diamonds INTEGER NOT NULL,
    new_order_count  INTEGER NOT NULL,
    new_net_diamonds INTEGER NOT NULL,
    created_at       INTEGER NOT NULL,
    PRIMARY KEY (batch, listing_id, day),
    CHECK (new_order_count > old_order_count)
) STRICT;
CREATE INDEX idx_flow_dispute_links_day ON flow_dispute_links(day);

-- ───────────────────── 网易身份不符之后暂停取数 ─────────────────────
--   identity_mismatch_at  发现这个账号的会话（或自动重新登录得到的会话）是另一个网易身份的时刻。不为 NULL 时刷新作品
--                         列表、拉流水一律拒绝（netease_identity_mismatch），直到用记下的身份（netease_user_id）核对成功
-- 已有的行：NULL。
ALTER TABLE netease_accounts ADD COLUMN identity_mismatch_at INTEGER;
