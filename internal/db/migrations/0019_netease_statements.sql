-- 收益预估：存网易的结算单（GET incomes/?platform=pe|pc，见 internal/netease 的 Statements、internal/statements），网易账号的
-- 结算类型（users/me 的 pay_type）。从上一版的库原地升级：加一列、两张表。
--
-- netease_accounts.pay_type：开发者平台的结算类型原文（见过 company_owned 公司自备税票、individual_withhold 个人代扣代缴、
-- individual_owned 个人自备税票），每次调 users/me 成功时更新；还没读到时为空。预估只在 individual_withhold 时估税。
ALTER TABLE netease_accounts ADD COLUMN pay_type TEXT CHECK (pay_type IS NULL OR length(pay_type) BETWEEN 1 AND 64);

-- netease_statements：每个"网易账号 × 平台"的结算单，按网易的编号（_id）一张一行。由定时任务每 6 小时读一次（internal/flow 的
-- refreshDueStatements），按网易的编号更新：状态会变（applying → pay_success），金额理论上也可能变（变了记审计）。网易后来
-- 不再列出的不删（last_seen_at 停在最后一次看到的时刻）。账号不删，不用级联。
--   netease_id      网易的编号（_id）
--   month           data_month 规整成 YYYY-MM
--   *_fen           金额，整数分（网易给的是两位小数的元）：income 税前收益、tax 税、play_plan 畅玩计划收益、incentive 激励收益、
--                   available 可提现、tech_service_fee 技术服务费、total_usage 使用费合计
--   total_diamond / adjust_diamond  网易给的钻石数（整数）
--   status / type   原文（不认识的也原样存）；op_time 原文
--   first_seen_at / last_seen_at   第一次、最近一次读到它的时刻
CREATE TABLE netease_statements (
    id                   INTEGER PRIMARY KEY,
    account_id           INTEGER NOT NULL REFERENCES netease_accounts(id),
    platform             TEXT NOT NULL CHECK (platform IN ('pe', 'pc')),
    netease_id           TEXT NOT NULL CHECK (length(netease_id) BETWEEN 1 AND 64),
    month                TEXT NOT NULL CHECK (length(month) = 7 AND month GLOB '[0-9][0-9][0-9][0-9]-[0-1][0-9]'),
    income_fen           INTEGER NOT NULL,
    tax_fen              INTEGER NOT NULL,
    play_plan_fen        INTEGER NOT NULL,
    incentive_fen        INTEGER NOT NULL,
    available_fen        INTEGER NOT NULL,
    tech_service_fee_fen INTEGER NOT NULL,
    total_usage_fen      INTEGER NOT NULL,
    total_diamond        INTEGER NOT NULL,
    adjust_diamond       INTEGER NOT NULL,
    status               TEXT NOT NULL CHECK (length(status) <= 64),
    type                 TEXT NOT NULL CHECK (length(type) <= 64),
    op_time              TEXT NOT NULL CHECK (length(op_time) <= 64),
    first_seen_at        INTEGER NOT NULL,
    last_seen_at         INTEGER NOT NULL CHECK (last_seen_at >= first_seen_at),
    UNIQUE (account_id, platform, netease_id)
) STRICT;
CREATE INDEX idx_netease_statements_month ON netease_statements(account_id, platform, month);

-- netease_statement_reads：每个"网易账号 × 平台"读结算单的进度。
--   first_ok_at     第一次读成功的时刻：这一次读到的那一批算底数、不通知；之后第一次出现的才通知
--   last_ok_at      最近一次读成功的时刻（过了 6 小时再读）
--   failures        从最近一次读成功（没成功过就是从头）起连续失败的次数；读成功清零
--   last_error / last_error_at  最近一次失败的说明和时刻（读成功时清掉）
--   skipped         最近一次读成功时网易列出、却解析不了而跳过的张数
CREATE TABLE netease_statement_reads (
    account_id    INTEGER NOT NULL REFERENCES netease_accounts(id),
    platform      TEXT NOT NULL CHECK (platform IN ('pe', 'pc')),
    first_ok_at   INTEGER,
    last_ok_at    INTEGER,
    failures      INTEGER NOT NULL DEFAULT 0 CHECK (failures >= 0),
    last_error    TEXT,
    last_error_at INTEGER,
    skipped       INTEGER NOT NULL DEFAULT 0 CHECK (skipped >= 0),
    PRIMARY KEY (account_id, platform),
    CHECK ((first_ok_at IS NULL) = (last_ok_at IS NULL)),
    CHECK ((failures = 0) = (last_error_at IS NULL)),
    CHECK ((last_error IS NULL) = (last_error_at IS NULL)),
    CHECK (first_ok_at IS NOT NULL OR failures > 0)
) STRICT, WITHOUT ROWID;
