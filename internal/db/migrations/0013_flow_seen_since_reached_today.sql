-- 0013：流水争议关联日的基准改用"库里这个值第一次被看到的时刻"；"保留库里的"之前要先拉到今天（账本与流水修复第七轮）。
-- 从 0012 的库原地升级，数据不丢。

-- ───────────────────── 库里这个值第一次被看到的时刻 ─────────────────────
-- flow_daily.seen_since：这一天现在的订单数第一次被看到的时刻（那一次取数开始的时刻，同 fetched_at 的口径）。订单数不变的
-- 重拉不动它（fetched_at 照常刷新）；订单数变了（照常写入、裁决采用上游的）才改。0 = 不明。
-- 以前关联日的基准取争议日"最后一次核对"的时刻（flow_disputes.old_fetched_at），值没变的重拉也会把它推后：上游来回挪单、
-- 同一单短暂出现在两天上时会漏挂。改用它就不会。
-- 已有的行：0012 以来变多的记录里有"涨到现在这个订单数"的，取最早的那一次；没有的记 0（不明：关联日看保留着的全部变多
-- 记录——宁可多挂，不漏挂）。
ALTER TABLE flow_daily ADD COLUMN seen_since INTEGER NOT NULL DEFAULT 0 CHECK (seen_since >= 0);
UPDATE flow_daily SET seen_since = COALESCE((SELECT MIN(g.at) FROM flow_growth g
    WHERE g.listing_id = flow_daily.listing_id AND g.day = flow_daily.day AND g.new_order_count = flow_daily.order_count), 0);

-- flow_disputes.old_seen_since：争议产生时库里那个值的 seen_since（同 old_* 一起记下，之后不变）。一批争议的关联日从这一批
-- 各条的 old_seen_since 里最早的那个时刻起算（见 flow.relink）。
-- 已有的行：库里那一天现在还是争议时的订单数的，取它的 seen_since；不是的（已经采用了上游的）记 0。
ALTER TABLE flow_disputes ADD COLUMN old_seen_since INTEGER NOT NULL DEFAULT 0 CHECK (old_seen_since >= 0);
UPDATE flow_disputes SET old_seen_since = COALESCE((SELECT f.seen_since FROM flow_daily f
    WHERE f.listing_id = flow_disputes.listing_id AND f.day = flow_disputes.day AND f.order_count = flow_disputes.old_order_count), 0)
 WHERE stored = 1;

-- ───────────────────── 拉到过今天 ─────────────────────
-- sync_state.reached_today_at：最近一次窗口拉到了"那一次取数开始时的北京今天"的拉取的开始时刻（存进库的才算，含产生了争议
-- 的）。裁决"保留库里的"之前，争议所在的"组件 × 平台"要在争议的候选值那一次之后、并且在裁决这一天拉到过今天（见
-- flow.ResolveDisputesSeenIn）：变少和别的日子的变多一起看见、关联日挂上了，再由人决定。
-- 已有的行：NULL（没记过；调度器下一次拉到今天就有了）。
ALTER TABLE sync_state ADD COLUMN reached_today_at INTEGER CHECK (reached_today_at IS NULL OR reached_today_at >= 0);
