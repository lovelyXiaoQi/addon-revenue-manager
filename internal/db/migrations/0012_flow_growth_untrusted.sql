-- 0012：流水争议的关联日不再依赖"同一次拉取"、"相邻日不可信"的日子成为可裁决的争议（账本与流水修复第六轮）。
-- 从 0011 的库原地升级，数据不丢。

-- ───────────────────── 变多的记录 ─────────────────────
-- 一个"组件 × 平台"的某一天订单数比库里多（照常写进了流水）的每一次：什么时候（at，那一次取数开始的时刻，同
-- flow_daily.fetched_at）、从多少（old_*，写入前；库里原来没有这一天时是 0）涨到多少（new_*）。
--
-- 订单从 X 天挪到 Y 天时，Y 天的变多和 X 天的变少常常不在同一次拉取里（平时的短窗口先看到 Y 天变多，回补才看到 X 天
-- 变少）。X 天成了争议时，同一个"组件 × 平台"在 X 天上一次核对无误（flow_disputes.old_fetched_at）之后（同一秒开始的也算）
-- 变多过的日子都要挂成这批争议的关联日（flow_dispute_links），关联日的 old_* 是那个时刻的值——就从这里取：那之后第一次变多
-- 之前的值。
-- 保留 flow.GrowthRetention（清理随拉取记录的定期清理一起做）。
-- 已有的库：一行都没有（升级之前没有记过），已有的关联日照旧。
CREATE TABLE flow_growth (
    listing_id       INTEGER NOT NULL REFERENCES listings(id),
    day              TEXT NOT NULL CHECK (date(day) IS day),
    at               INTEGER NOT NULL,
    old_order_count  INTEGER NOT NULL CHECK (old_order_count >= 0),
    old_net_diamonds INTEGER NOT NULL,
    new_order_count  INTEGER NOT NULL,
    new_net_diamonds INTEGER NOT NULL,
    PRIMARY KEY (listing_id, at, day),
    CHECK (new_order_count > old_order_count)
) STRICT, WITHOUT ROWID;
CREATE INDEX idx_flow_growth_at ON flow_growth(at);

-- ───────────────────── 流水争议：相邻日不可信 ─────────────────────
-- 新的一种争议 untrusted：同一段零单回复里有一天的上游值被裁决"保留库里的"否掉过（这段回复仍然不可信），这一段里没拉全的
-- 日子（库里没有，或者有一行但没拉全）的回复没被采信、不写。以前它们就这样一直没拉全、又没有可裁决的东西；现在记成争议：
--   stored    1 = 库里有这一天（old_* 是库里的值）；0 = 库里没有（old_* 都是 0、old_fetched_at 是 0）。只有 untrusted 会是 0
--   new_*     上游给的值（常常是 0 单）
-- 裁决只能"采用上游的"（写进去、算拉全）；"保留库里的"对它不成立（库里没有可保留的，留着就是永远没拉全），表上挡住。
-- 别的种类照旧：上游比库里少（new_order_count < old_order_count）。
--
-- SQLite 改不了 CHECK，照原样重建这张表：编号、各列（含 0007 的 version）原样搬过去，自增的计数接着原来的（编号不复用）。
-- 已有的行 stored 都是 1。
CREATE TABLE flow_disputes_v2 (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    listing_id          INTEGER NOT NULL REFERENCES listings(id),
    day                 TEXT NOT NULL CHECK (date(day) IS day),
    kind                TEXT NOT NULL CHECK (kind IN ('lead_zero', 'empty', 'shrunk', 'untrusted')),
    batch               TEXT NOT NULL,
    stored              INTEGER NOT NULL DEFAULT 1 CHECK (stored IN (0, 1)),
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
    version             INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    CHECK ((resolution IS NULL) = (resolved_at IS NULL)),
    CHECK (kind = 'untrusted' OR new_order_count < old_order_count),
    CHECK (stored = 1 OR (kind = 'untrusted' AND old_order_count = 0 AND old_refund_count = 0 AND old_gross_diamonds = 0
                          AND old_refund_diamonds = 0 AND old_net_diamonds = 0 AND old_fetched_at = 0)),
    CHECK (kind <> 'untrusted' OR resolution IS NULL OR resolution <> 'keep')
) STRICT;
INSERT INTO flow_disputes_v2 (id, listing_id, day, kind, batch, stored, old_order_count, old_refund_count, old_gross_diamonds,
    old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds,
    new_refund_diamonds, new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at, resolution, resolved_by, resolved_at, version)
SELECT id, listing_id, day, kind, batch, 1, old_order_count, old_refund_count, old_gross_diamonds,
    old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds,
    new_refund_diamonds, new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at, resolution, resolved_by, resolved_at, version
  FROM flow_disputes;
-- 自增的计数接着原来的（删掉过最大编号的那一行时，计数比现有的最大编号大）。
DELETE FROM sqlite_sequence WHERE name = 'flow_disputes_v2';
INSERT INTO sqlite_sequence (name, seq) SELECT 'flow_disputes_v2', seq FROM sqlite_sequence WHERE name = 'flow_disputes';
DROP TABLE flow_disputes;
ALTER TABLE flow_disputes_v2 RENAME TO flow_disputes;
CREATE UNIQUE INDEX idx_flow_disputes_open ON flow_disputes(listing_id, day) WHERE resolution IS NULL;
CREATE INDEX idx_flow_disputes_listing ON flow_disputes(listing_id, day);
CREATE INDEX idx_flow_disputes_batch ON flow_disputes(batch);
