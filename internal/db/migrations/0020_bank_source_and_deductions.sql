-- 结算期：到账从网易结算单自动填（记下来源和依据的结算单）；扣除项（税费、共有成本）。从上一版的库原地升级：给 period_accounts、
-- period_records、periods 加列，加三张表。旧数据的到账来源一律是"手动"，没有扣除项，结果不变。
--
-- 一期的计算顺序（internal/ledger 的 Settle）：到账 B → 扣税费（stage = tax）得税后 A → 扣范围是全部或某个"账号 × 平台"的共有成本
-- （stage = cost）得 A2 → A2 照原来的规则分到各"组件 × 平台"（没登记比例的留在公账）→ 扣范围是某个组件的共有成本（从这个组件
-- 分到的金额里扣）→ 每个"组件 × 平台"剩下的按成员比例分到人。逐"账号 × 平台"：到账 = 税费 + 共有成本（三种范围）+ 各成员应得 + 公账。
--
-- period_accounts：
--   bank_source         到账从哪来：manual 管理员录的（旧数据都是）、statement 按网易结算单填的
--   bank_statement_id   bank_source 是 statement 时依据的那张结算单（netease_statements.id）
--   tax_fen             计算时定格的税费合计；没算过、旧数据为空（按 0）
--   cost_fen            计算时定格的共有成本合计（范围是全部或这个"账号 × 平台"的；组件的不在这里）
--   component_cost_fen  计算时定格的、记在这个"账号 × 平台"的上架项上的组件成本合计
--   deductions_revision 计算时这一期扣除项的版本（periods.deductions_revision）；之后又改过的，详情里标出"计算之后改过"
--   distributable_fen、company_fen 的意思不变：A2 照原来的规则分出的可分配额和公账留存（可分配额里再扣组件成本才是成员应得之和）
ALTER TABLE period_accounts ADD COLUMN bank_source TEXT NOT NULL DEFAULT 'manual' CHECK (bank_source IN ('manual', 'statement'));
ALTER TABLE period_accounts ADD COLUMN bank_statement_id INTEGER REFERENCES netease_statements(id);
ALTER TABLE period_accounts ADD COLUMN tax_fen INTEGER CHECK (tax_fen IS NULL OR tax_fen >= 0);
ALTER TABLE period_accounts ADD COLUMN cost_fen INTEGER CHECK (cost_fen IS NULL OR cost_fen >= 0);
ALTER TABLE period_accounts ADD COLUMN component_cost_fen INTEGER CHECK (component_cost_fen IS NULL OR component_cost_fen >= 0);
ALTER TABLE period_accounts ADD COLUMN deductions_revision INTEGER CHECK (deductions_revision IS NULL OR deductions_revision >= 0);

-- period_records：
--   allotted_fen        计算时这个"组件 × 平台"分到的金额（扣组件成本之前）；没算过、旧数据为空（按 earned_fen）
--   component_cost_fen  从它分到的金额里扣的组件成本；没有为空（按 0）。earned_fen 仍是它的成员应得之和（= 分到 − 组件成本）
ALTER TABLE period_records ADD COLUMN allotted_fen INTEGER;
ALTER TABLE period_records ADD COLUMN component_cost_fen INTEGER CHECK (component_cost_fen IS NULL OR component_cost_fen >= 0);

-- periods.deductions_revision：这一期的扣除项改一次加一（整表替换时的并发保护，也用来判断"计算之后改过"）。
ALTER TABLE periods ADD COLUMN deductions_revision INTEGER NOT NULL DEFAULT 0 CHECK (deductions_revision >= 0);

-- period_deductions：一个结算期的扣除项，管理员填（新建结算期时照抄最近的上一期的税费、范围不是组件的共有成本）。整表替换。
--   stage    tax 税费（从到账里先扣）、cost 共有成本（从税后里扣）
--   kind     percent 按比例（value 是万分比 0–10000）；fixed 固定金额（value 是分，大于 0、小于 10 亿元）
--   范围     account_id、platform、component_id 都为空：全部"账号 × 平台"；account_id + platform：只这一个"账号 × 平台"；
--            component_id：只这个组件（只有共有成本能这样设，从这个组件分到的金额里扣，手机版、电脑版算在一起）
--   position 先后（从 0 起，连续）
-- 结算期、账号、组件不删，不用级联。
CREATE TABLE period_deductions (
    period_id    INTEGER NOT NULL REFERENCES periods(id),
    position     INTEGER NOT NULL CHECK (position BETWEEN 0 AND 39),
    name         TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 30),
    stage        TEXT NOT NULL CHECK (stage IN ('tax', 'cost')),
    kind         TEXT NOT NULL CHECK (kind IN ('percent', 'fixed')),
    value        INTEGER NOT NULL,
    account_id   INTEGER REFERENCES netease_accounts(id),
    platform     TEXT CHECK (platform IN ('pe', 'pc')),
    component_id INTEGER REFERENCES components(id),
    PRIMARY KEY (period_id, position),
    UNIQUE (period_id, stage, name),
    CHECK ((kind = 'percent' AND value BETWEEN 0 AND 10000) OR (kind = 'fixed' AND value > 0 AND value < 100000000000)),
    CHECK ((account_id IS NULL) = (platform IS NULL)),
    CHECK (component_id IS NULL OR (account_id IS NULL AND stage = 'cost'))
) STRICT, WITHOUT ROWID;

-- period_deduction_snapshot：最近一次计算时用的扣除项（period_deductions 当时的样子）。之后改扣除项不影响已算的结果。
CREATE TABLE period_deduction_snapshot (
    period_id    INTEGER NOT NULL REFERENCES periods(id),
    position     INTEGER NOT NULL CHECK (position BETWEEN 0 AND 39),
    name         TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 30),
    stage        TEXT NOT NULL CHECK (stage IN ('tax', 'cost')),
    kind         TEXT NOT NULL CHECK (kind IN ('percent', 'fixed')),
    value        INTEGER NOT NULL,
    account_id   INTEGER,
    platform     TEXT CHECK (platform IN ('pe', 'pc')),
    component_id INTEGER,
    PRIMARY KEY (period_id, position)
) STRICT, WITHOUT ROWID;

-- period_deduction_amounts：计算时定格的每一项在每个"账号 × 平台"上扣了多少；组件成本细到"组件 × 平台"（listing_id），别的
-- listing_id 是 0。随这一行的计算一起删。
CREATE TABLE period_deduction_amounts (
    period_id  INTEGER NOT NULL,
    position   INTEGER NOT NULL CHECK (position BETWEEN 0 AND 39),
    account_id INTEGER NOT NULL,
    platform   TEXT NOT NULL CHECK (platform IN ('pe', 'pc')),
    listing_id INTEGER NOT NULL DEFAULT 0,
    amount_fen INTEGER NOT NULL CHECK (amount_fen >= 0),
    PRIMARY KEY (period_id, account_id, platform, position, listing_id),
    FOREIGN KEY (period_id, account_id, platform) REFERENCES period_accounts (period_id, account_id, platform)
) STRICT, WITHOUT ROWID;
