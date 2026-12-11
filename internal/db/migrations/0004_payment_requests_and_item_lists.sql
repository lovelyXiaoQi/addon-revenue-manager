-- 0004：打款请求编号的独立记录、作品列表最近一次完整拿到的时刻（后端第二部分 A）。从 0003 的库原地升级，数据不丢。

-- ───────────────────── 打款的请求编号 ─────────────────────
-- 记打款时带的请求编号（payments.request_id）在打款删除时跟着没了，迟到的同一个请求会把删掉的打款再记一遍。这里独立保留
-- 每个用过的编号和它当时记下的内容：打款删了，这一行还在；同一个编号再来时按它回答（内容一样、打款还在：原样回答那一笔；
-- 打款已经删了：409 payment_deleted；内容不一样：409 request_id_conflict），不再新记。
--   payment_id  当时记下的那一笔（打款的编号不复用，删了也不会被别的打款占用）
-- 已有的行：带请求编号的打款各补一行。
CREATE TABLE payment_requests (
    request_id   TEXT PRIMARY KEY,
    payment_id   INTEGER NOT NULL,
    member_id    INTEGER NOT NULL,
    amount_fen   INTEGER NOT NULL,
    post_tax_fen INTEGER,
    payment_date TEXT NOT NULL,
    notes        TEXT,
    created_at   INTEGER NOT NULL
) STRICT;
INSERT INTO payment_requests (request_id, payment_id, member_id, amount_fen, post_tax_fen, payment_date, notes, created_at)
SELECT request_id, id, member_id, amount_fen, post_tax_fen, payment_date, notes, created_at FROM payments WHERE request_id IS NOT NULL;

-- ───────────────────── 作品列表最近一次完整拿到的时刻 ─────────────────────
-- 按"网易账号 × 平台"记最近一次拿到完整作品列表（catalog.MirrorListings）的时刻（Unix 秒，只往后走）。只用于计算分成前的
-- 检查：某个"账号 × 平台"在结算期结束之后一次完整的列表都没拿到过时，可能有没发现的作品，默认计算要确认。作品的连续缺席
-- 另按上架项记（listings.absent_count），与它无关。
-- 已有的库：一行都没有（升级之前没有记过）；下一次完整刷新作品列表时写上。
CREATE TABLE item_list_checks (
    account_id  INTEGER NOT NULL REFERENCES netease_accounts(id) ON DELETE CASCADE,
    platform    TEXT NOT NULL CHECK (platform IN ('pe', 'pc')),
    complete_at INTEGER NOT NULL,
    PRIMARY KEY (account_id, platform)
) STRICT;
