-- Arris 组件管理平台：首版表结构。
--
-- 约定
--   *_at            Unix 秒（UTC）
--   day / *_day     北京日期，文本 YYYY-MM-DD
--   *_fen           人民币，单位分
--   *_bps           比例，万分比（4000 = 40%）
--   *_diamonds      钻石数
--   *_enc           用服务器密钥加密后的文本（见 internal/secret）
--   AUTOINCREMENT   编号不复用：删掉的编号（哪怕是当时最大的那个）不会再发给新行。审计日志、别的表的历史记录、
--                   前端拿在手里的列表都靠编号指认对象，编号复用就会指到别的对象上。用在会被删除、编号又被这些地方
--                   引用的表（roles、payments、share_sets、sessions、audit_log、sync_runs、notify_channels、
--                   notifications），以及旧库导入沿用旧库编号的
--                   表（members、users、roles、components、periods、payments：导入时接上旧库用过的最大编号，旧审计日志里
--                   提到的、在旧版里删掉了的编号也不会被新行占用）。没用它的：不会被删的 netease_accounts、listings，
--                   编号不出现在任何别处的 user_recovery_codes、login_attempts、period_shares，主键就是 listing_id
--                   的 sync_state、notify_listings，主键就是 account_id 的 notify_mail_accounts，主键是别的东西的
--                   notify_deliveries、notify_conditions、notify_mail_seen、notify_news_seen。

-- ───────────────────────── 成员 ─────────────────────────

CREATE TABLE members (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    name              TEXT NOT NULL UNIQUE,
    is_active         INTEGER NOT NULL DEFAULT 1,
    payout_cycle_days INTEGER,          -- 两次打款之间最多隔几天；NULL = 不提醒
    created_at        INTEGER NOT NULL,
    updated_at        INTEGER NOT NULL
) STRICT;

-- ───────────────────── 平台账号、角色、会话 ─────────────────────

CREATE TABLE users (
    id                   INTEGER PRIMARY KEY AUTOINCREMENT,
    username             TEXT NOT NULL UNIQUE COLLATE NOCASE,
    display_name         TEXT NOT NULL,
    password_hash        TEXT NOT NULL,
    member_id            INTEGER REFERENCES members(id) ON DELETE SET NULL,
    is_active            INTEGER NOT NULL DEFAULT 1,
    must_change_password INTEGER NOT NULL DEFAULT 1,
    password_changed_at  INTEGER,
    totp_secret_enc         TEXT,       -- 已启用的两步验证密钥
    totp_pending_secret_enc TEXT,       -- 绑定过程中、首个验证码通过之前的密钥
    totp_pending_session_id INTEGER,    -- 待绑定的密钥只对发起绑定的那个会话有效（sessions.id，编号不复用）
    totp_pending_expires_at INTEGER,    -- 待绑定的密钥过了这个时间就作废
    totp_last_step       INTEGER,       -- 上次接受的时间步，用来拒绝重放
    last_login_at        INTEGER,
    last_login_ip        TEXT,          -- 上次成功登录的来访地址（完整地址，不归并）
    created_at           INTEGER NOT NULL,
    updated_at           INTEGER NOT NULL
) STRICT;

CREATE TABLE user_recovery_codes (
    id        INTEGER PRIMARY KEY,
    user_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_hash TEXT NOT NULL,
    used_at   INTEGER
) STRICT;
CREATE INDEX idx_recovery_codes_user ON user_recovery_codes(user_id);

CREATE TABLE roles (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    name         TEXT NOT NULL UNIQUE COLLATE NOCASE,
    display_name TEXT NOT NULL,
    description  TEXT NOT NULL DEFAULT '',
    is_system    INTEGER NOT NULL DEFAULT 0,
    created_at   INTEGER NOT NULL
) STRICT;

CREATE TABLE role_permissions (
    role_id INTEGER NOT NULL REFERENCES roles(id) ON DELETE CASCADE,
    node    TEXT NOT NULL,
    PRIMARY KEY (role_id, node)
) STRICT, WITHOUT ROWID;

CREATE TABLE user_roles (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role_id INTEGER NOT NULL REFERENCES roles(id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, role_id)
) STRICT, WITHOUT ROWID;

CREATE TABLE user_permissions (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    node    TEXT NOT NULL,
    PRIMARY KEY (user_id, node)
) STRICT, WITHOUT ROWID;

CREATE TABLE sessions (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    token_hash   TEXT NOT NULL UNIQUE,  -- Cookie 值的 SHA-256；原始令牌不落库
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    csrf_token   TEXT NOT NULL,
    created_at   INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    expires_at   INTEGER NOT NULL,
    ip           TEXT,
    user_agent   TEXT
) STRICT;
CREATE INDEX idx_sessions_user ON sessions(user_id);

-- 登录与重新验证的尝试（防爆破的计数，见 internal/auth 的 Throttle）。
--   scope    login = 陌生设备的登录（按用户名、按来访地址计数）；device = 带着有效"已识别设备"标记的登录（只按标记计数）；
--            reauth = 已登录后的重新验证（密码、验证码；按账号计数）
--   user_key 用户名键：合用户名格式的输入转小写原样存；不合格式的（多半是把密码填进了用户名框）存带密钥的摘要
--   ip       计数用的来访地址：IPv6 按 /64 归并
--   device   已识别设备标记的摘要（scope = device 时）
--   outcome  0 失败，1 成功，2 进行中（算哈希之前就占下的名额，算完改成成功或失败；不计数的结果直接删掉）
CREATE TABLE login_attempts (
    id         INTEGER PRIMARY KEY,
    scope      TEXT NOT NULL CHECK (scope IN ('login', 'device', 'reauth')),
    user_key   TEXT NOT NULL,
    user_id    INTEGER REFERENCES users(id) ON DELETE CASCADE,
    ip         TEXT NOT NULL,
    device     TEXT,
    outcome    INTEGER NOT NULL CHECK (outcome IN (0, 1, 2)),
    created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_login_attempts_key ON login_attempts(user_key, created_at);
CREATE INDEX idx_login_attempts_user ON login_attempts(user_id, created_at);
CREATE INDEX idx_login_attempts_ip ON login_attempts(ip, created_at);
CREATE INDEX idx_login_attempts_device ON login_attempts(device, created_at);

-- 已识别设备：在某个浏览器上成功登录过某个账号，服务端就发给这个浏览器一个绑定这个账号的随机标记
-- （__Host- Cookie，见 internal/api 的 cookie.go）。带着它的登录不受"按用户名锁定"的影响，只按这个标记自己的失败次数限制。
-- 库里只存标记的 SHA-256。改密码、重置密码时这个账号的标记全部删掉。
CREATE TABLE login_devices (
    token_hash   TEXT PRIMARY KEY,
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at   INTEGER NOT NULL,
    last_used_at INTEGER NOT NULL,          -- 上次凭它成功登录
    expires_at   INTEGER NOT NULL,          -- 上次成功登录 + 有效期（每次成功登录顺延）
    ip           TEXT,
    user_agent   TEXT
) STRICT, WITHOUT ROWID;
CREATE INDEX idx_login_devices_user ON login_devices(user_id);

CREATE TABLE audit_log (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    INTEGER REFERENCES users(id) ON DELETE SET NULL,
    username   TEXT,                    -- 操作人；系统任务记 'system'，命令行记 'cli'
    action     TEXT NOT NULL,
    target     TEXT,
    detail     TEXT,                    -- JSON
    ip         TEXT,
    created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_audit_created ON audit_log(created_at);
CREATE INDEX idx_audit_action ON audit_log(action, created_at);
-- 按对象查（某个账号被锁了几次、某个来访地址被封）：筛选时不区分大小写，索引也用 NOCASE 才用得上。
CREATE INDEX idx_audit_target ON audit_log(target COLLATE NOCASE, created_at);

-- ───────────────────────── 网易开发者账号 ─────────────────────────

CREATE TABLE netease_accounts (
    id            INTEGER PRIMARY KEY,
    label         TEXT NOT NULL UNIQUE,     -- 平台里显示的名字，如"账号 1"
    email         TEXT,                     -- 登录邮箱；只导入 Cookie 时可为空
    password_enc  TEXT,                     -- 保存了密码才能自动续期
    cookies_enc   TEXT,                     -- 整个 Cookie 罐（会话 + 设备 Cookie）的 JSON
    session_state TEXT NOT NULL DEFAULT 'none'
                  CHECK (session_state IN ('none', 'ok', 'expired', 'error')),
    nickname      TEXT,                     -- 开发者平台上的昵称
    last_login_at INTEGER,                  -- 上次登录或导入 Cookie
    last_ok_at    INTEGER,                  -- 上次确认会话有效
    last_error    TEXT,
    last_error_at INTEGER,
    is_active     INTEGER NOT NULL DEFAULT 1,
    sort_order    INTEGER NOT NULL DEFAULT 0,
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
) STRICT;

-- ───────────────────────── 组件与分成 ─────────────────────────

-- 组件：某个网易账号下的一件作品。组件不是团队自己定义的：平台镜像各账号下的作品列表时自动建出来
-- （以后还有旧库导入），管理员不新建、不改名，只设负责人、拉取间隔、备注和分成比例（每个组件一套，
-- 两个平台共用）。一件作品在手机版（pe）和电脑版（pc）上是两个不同的作品 ID，电脑版那件用
-- relate_item_id 指向手机版的；镜像时据此把两者合成一个组件，各平台的上架情况和各自的作品 ID 见 listings。
-- 账号不级联删除：有组件的账号不能直接删，否则挂在组件上的流水历史会被悄悄清空。
CREATE TABLE components (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    account_id            INTEGER NOT NULL REFERENCES netease_accounts(id),
    item_id               TEXT NOT NULL,    -- 组件的主 ID：有手机版时是手机版的作品 ID，只在电脑版上架的是电脑版的
                                            -- （电脑版带关联时是它指向的手机版作品 ID）；19 位数字，按文本存
    name                  TEXT NOT NULL,    -- 网易侧的作品名，镜像时跟着更新（以手机版为准）；不同账号下可能重名
    owner_member_id       INTEGER REFERENCES members(id) ON DELETE SET NULL,  -- 负责人
    sync_interval_minutes INTEGER,          -- 流水拉取间隔；NULL = 跟随全局默认
    notes                 TEXT,
    created_at            INTEGER NOT NULL,
    updated_at            INTEGER NOT NULL,
    UNIQUE (account_id, item_id),
    UNIQUE (id, account_id)                 -- 给 listings 的复合外键用，保证 listing 的账号与组件的一致
) STRICT;

-- 组件在某个平台上的上架情况（内部表，界面上只体现为组件的平台标签）：每个组件每个平台最多一行，
-- 镜像作品列表时自动维护，从不删除，也不会换到别的组件（流水历史和结算记录挂在它上面）。
-- 上架了哪个平台就有哪个平台的流水：流水、拉取状态、结算定格都按这一行（listing_id）记。
CREATE TABLE listings (
    id            INTEGER PRIMARY KEY,
    component_id  INTEGER NOT NULL,
    account_id    INTEGER NOT NULL,         -- 就是所属组件的账号（复合外键保证），只为下面"同账号同平台一个作品 ID 一行"
    platform      TEXT NOT NULL CHECK (platform IN ('pe', 'pc')),
    item_id       TEXT NOT NULL,            -- 这个平台上的作品自己的 ID，拉订单用它（电脑版的和手机版的不同）
    skip_sync     INTEGER NOT NULL DEFAULT 0,   -- 这个平台不拉流水、不参与结算（免费作品、前置模组等）
    status        TEXT,                     -- 网易侧状态，如 online / reviewing
    price_type    TEXT,
    price         INTEGER,
    online_time   TEXT,
    first_seen_at INTEGER NOT NULL,
    last_seen_at  INTEGER NOT NULL,
    missing_since INTEGER,                  -- 这个平台的作品列表里已经看不到它的起始时间；重新出现时清空
    UNIQUE (component_id, platform),
    UNIQUE (account_id, platform, item_id),
    FOREIGN KEY (component_id, account_id) REFERENCES components(id, account_id) ON DELETE CASCADE
) STRICT;

-- 一组分成比例，从 effective_from（北京日期）起生效，直到同组件下一组开始。
-- 组件有分成比例时删不掉（比例的历史也是账目的一部分）。
CREATE TABLE share_sets (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    component_id   INTEGER NOT NULL REFERENCES components(id),
    effective_from TEXT NOT NULL CHECK (date(effective_from) IS effective_from),
    note           TEXT,
    created_at     INTEGER NOT NULL,
    created_by     INTEGER REFERENCES users(id) ON DELETE SET NULL,
    UNIQUE (component_id, effective_from)
) STRICT;

CREATE TABLE share_entries (
    set_id    INTEGER NOT NULL REFERENCES share_sets(id) ON DELETE CASCADE,
    member_id INTEGER NOT NULL REFERENCES members(id),
    ratio_bps INTEGER NOT NULL CHECK (ratio_bps > 0 AND ratio_bps <= 10000),
    PRIMARY KEY (set_id, member_id)
) STRICT, WITHOUT ROWID;
CREATE INDEX idx_share_entries_member ON share_entries(member_id);

-- 额外授权：账号除了"自己有分成或负责的组件"之外还能看哪些组件的流水。
CREATE TABLE user_components (
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    component_id INTEGER NOT NULL REFERENCES components(id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, component_id)
) STRICT, WITHOUT ROWID;

-- ───────────────────────── 流水 ─────────────────────────

-- 每个组件在每个平台（listing）每个北京日期的付费钻石订单汇总。不保存玩家 ID 和订单号。
-- listing 有流水时删不掉（连带的组件也删不掉）：流水历史不能被顺手清空。
CREATE TABLE flow_daily (
    listing_id      INTEGER NOT NULL REFERENCES listings(id),
    day             TEXT NOT NULL CHECK (date(day) IS day),
    order_count     INTEGER NOT NULL DEFAULT 0,   -- 含已退款
    refund_count    INTEGER NOT NULL DEFAULT 0,
    gross_diamonds  INTEGER NOT NULL DEFAULT 0,   -- 含已退款
    refund_diamonds INTEGER NOT NULL DEFAULT 0,
    net_diamonds    INTEGER NOT NULL DEFAULT 0,   -- gross - refund
    fetched_at      INTEGER NOT NULL,
    PRIMARY KEY (listing_id, day),
    CHECK (net_diamonds = gross_diamonds - refund_diamonds)
) STRICT, WITHOUT ROWID;
CREATE INDEX idx_flow_daily_day ON flow_daily(day);

CREATE TABLE sync_state (
    listing_id      INTEGER PRIMARY KEY REFERENCES listings(id) ON DELETE CASCADE,
    last_attempt_at INTEGER,
    last_success_at INTEGER,
    last_error      TEXT,
    failures        INTEGER NOT NULL DEFAULT 0,   -- 连续失败次数
    next_due_at     INTEGER,
    synced_from_day TEXT CHECK (synced_from_day IS NULL OR date(synced_from_day) IS synced_from_day),  -- 已拉取过的最早北京日期
    synced_to_day   TEXT CHECK (synced_to_day IS NULL OR date(synced_to_day) IS synced_to_day)        -- 已拉取到的最新北京日期
) STRICT;

CREATE TABLE sync_runs (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    kind         TEXT NOT NULL,              -- schedule / manual / backfill / listings
    account_id   INTEGER REFERENCES netease_accounts(id) ON DELETE SET NULL,
    requested_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
    started_at   INTEGER NOT NULL,
    finished_at  INTEGER,
    total        INTEGER NOT NULL DEFAULT 0,
    succeeded    INTEGER NOT NULL DEFAULT 0,
    failed       INTEGER NOT NULL DEFAULT 0,
    error        TEXT,
    -- 由人发起的拉取所属的后台任务编号（api 层 jobs.go 生成，16 位十六进制）；定时的、每日回补的为 NULL。
    job_id       TEXT CHECK (job_id IS NULL OR length(job_id) BETWEEN 1 AND 64)
) STRICT;
CREATE INDEX idx_sync_runs_started ON sync_runs(started_at);
CREATE INDEX idx_sync_runs_job ON sync_runs(job_id) WHERE job_id IS NOT NULL;

-- ───────────────────────── 结算 ─────────────────────────

-- 结算期里有到账、定格记录或应得时删不掉：账目不能被顺手清空。
CREATE TABLE periods (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    year           INTEGER NOT NULL,
    month          INTEGER NOT NULL CHECK (month BETWEEN 1 AND 12),
    start_day      TEXT NOT NULL CHECK (date(start_day) IS start_day),  -- 含
    end_day        TEXT NOT NULL CHECK (date(end_day) IS end_day),      -- 含，即结算日
    settlement_day INTEGER NOT NULL,
    notes          TEXT,
    created_at     INTEGER NOT NULL,
    created_by     INTEGER REFERENCES users(id) ON DELETE SET NULL,
    UNIQUE (year, month)
) STRICT;

-- 每个结算期里"账号 × 平台"一行：到账金额，以及计算分成时定格的数字。
-- 到账、公账留存不加"不为负"：旧版算完以后又改小到账时公账是负数，导入时原样保留了。
CREATE TABLE period_accounts (
    period_id           INTEGER NOT NULL REFERENCES periods(id),
    account_id          INTEGER NOT NULL REFERENCES netease_accounts(id),
    platform            TEXT NOT NULL CHECK (platform IN ('pe', 'pc')),
    bank_amount_fen     INTEGER,             -- 银行实际到账；NULL = 还没录入
    bank_set_at         INTEGER,
    bank_set_by         INTEGER REFERENCES users(id) ON DELETE SET NULL,
    total_diamonds      INTEGER,             -- 该账号该平台全部作品的净钻石
    registered_diamonds INTEGER,             -- 其中参与分成的净钻石
    distributable_fen   INTEGER,             -- 分给成员的部分
    company_fen         INTEGER,             -- 留在公账的部分
    calculated_at       INTEGER,
    calculated_by       INTEGER REFERENCES users(id) ON DELETE SET NULL,
    PRIMARY KEY (period_id, account_id, platform)
) STRICT, WITHOUT ROWID;

-- 计算分成时定格的每个"组件 × 平台"（listing）的数字；之后回补流水不会悄悄改动已结算的结果。
-- 属于哪个组件由 listing 决定（listing 不会换组件），所以这里不另存 component_id。
CREATE TABLE period_records (
    period_id       INTEGER NOT NULL REFERENCES periods(id),
    listing_id      INTEGER NOT NULL REFERENCES listings(id),
    order_count     INTEGER NOT NULL DEFAULT 0,
    refund_count    INTEGER NOT NULL DEFAULT 0,
    gross_diamonds  INTEGER NOT NULL DEFAULT 0,
    refund_diamonds INTEGER NOT NULL DEFAULT 0,
    net_diamonds    INTEGER NOT NULL DEFAULT 0,
    earned_fen      INTEGER,                 -- 这个组件在这个平台分到的金额；不参与分成时为 NULL
    PRIMARY KEY (period_id, listing_id)
) STRICT, WITHOUT ROWID;

-- 成员在某个结算期的应得。新数据细到"组件 × 平台 × 成员"（listing_id 指向组件在某个平台的那一行），
-- 并保存当时用的比例；从旧版导入的历史数据只有"成员 × 平台"，这时 listing_id、component_id、ratio_bps 为空。
-- 新版算出来的应得（带 listing_id）不为负、每个"结算期 × listing × 成员"只有一行；导入的历史应得不受这两条限制
-- （旧版补差在金额极小时会算出 -1 分，它已经算在旧版的结余里，原样导入）。
-- 账号、listing、组件被应得引用时删不掉（不再悄悄置空，那样新算的应得会变得像导入的历史数据）。
CREATE TABLE period_shares (
    id           INTEGER PRIMARY KEY,
    period_id    INTEGER NOT NULL REFERENCES periods(id),
    member_id    INTEGER NOT NULL REFERENCES members(id),
    account_id   INTEGER REFERENCES netease_accounts(id),
    platform     TEXT NOT NULL CHECK (platform IN ('pe', 'pc')),
    listing_id   INTEGER REFERENCES listings(id),
    component_id INTEGER REFERENCES components(id),
    ratio_bps    INTEGER,
    earned_fen   INTEGER NOT NULL,
    CHECK (listing_id IS NULL OR earned_fen >= 0)
) STRICT;
CREATE INDEX idx_period_shares_period ON period_shares(period_id);
CREATE INDEX idx_period_shares_member ON period_shares(member_id);
CREATE UNIQUE INDEX idx_period_shares_listing_member ON period_shares(period_id, listing_id, member_id)
    WHERE listing_id IS NOT NULL;

CREATE TABLE payments (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    member_id    INTEGER NOT NULL REFERENCES members(id),
    amount_fen   INTEGER NOT NULL CHECK (amount_fen <> 0),  -- 税前；负数是冲正
    post_tax_fen INTEGER,                    -- 税后，可不填
    payment_date TEXT NOT NULL CHECK (date(payment_date) IS payment_date),
    notes        TEXT,
    request_id   TEXT,                       -- 调用方给的请求编号：同一个编号重复提交只记一次；不带的为 NULL
    created_at   INTEGER NOT NULL,
    created_by   INTEGER REFERENCES users(id) ON DELETE SET NULL
) STRICT;
CREATE INDEX idx_payments_member ON payments(member_id);
CREATE INDEX idx_payments_date ON payments(payment_date);
CREATE UNIQUE INDEX idx_payments_request ON payments(request_id) WHERE request_id IS NOT NULL;

-- ───────────────────────── 设置 ─────────────────────────

CREATE TABLE settings (
    key        TEXT PRIMARY KEY,
    value      TEXT NOT NULL,                -- JSON
    updated_at INTEGER NOT NULL,
    updated_by INTEGER REFERENCES users(id) ON DELETE SET NULL
) STRICT, WITHOUT ROWID;

-- ───────────────────────── 通知 ─────────────────────────
-- 平台发现了要有人处理的事（网易账号登录失效、组件连续拉取失败、结算期结束了没录到账……），先在这里落库，
-- 再发到配置好的渠道（飞书群机器人；以后还有 QQ 机器人）。规则见 internal/notify 的包说明。
-- 全局设置（安静时段、每日汇总）在 settings 表的 notify 键。

-- 通知渠道。type 是渠道种类（feishu；以后加 qq，所以不加 CHECK）。地址、签名密钥这些凭据整个加密存在 config_enc 里
-- （用途 notify-channel），接口只给脱敏的样子。categories 是 JSON 数组：这个渠道收哪几类通知。
-- 删除渠道时它的送达记录一起删掉。
CREATE TABLE notify_channels (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    type       TEXT NOT NULL,
    name       TEXT NOT NULL UNIQUE,
    is_active  INTEGER NOT NULL DEFAULT 1,
    categories TEXT NOT NULL DEFAULT '[]',
    config_enc TEXT,                          -- NULL = 还没有配置（或者服务器密钥丢了、被 reset-encrypted 清掉）
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;

-- 一条通知：一种事，同类的几件合并成一条。payload 是结构化的内容（这是什么事、关于谁，JSON），每个渠道发送时
-- 各自排成自己的样子；里面没有任何金额。audience：group = 团队群；以后 member:<成员 id> 只发给这个人
-- （只有能单独发给某个人的渠道才收）。定期清理（见 internal/notify 的 Prune）。
CREATE TABLE notifications (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT NOT NULL,
    category   TEXT NOT NULL,
    audience   TEXT NOT NULL DEFAULT 'group',
    payload    TEXT NOT NULL,
    created_at INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_notifications_created ON notifications(created_at);
CREATE INDEX idx_notifications_kind ON notifications(kind, created_at);

-- 每条通知在每个渠道的送达情况。发通知时按渠道当时的设置建好；之后才配上的渠道补上最近没有任何渠道收的通知。
--   status  pending 等着发（含失败后等重试、安静时段推迟）；sending 正在发；sent 对方确认收到了；
--           failed 不再自动重试（次数用完，或者重试也没用的错误，如签名不对），可以手动重发；
--           held 渠道现在发不出去、先存着，等渠道有机会时带出（以后的 QQ：下次有人 @机器人 时）；
--           expired 过了 expires_at 还没发出去，不再发
--   manual  1 = 有人手动重发的：不等安静时段
CREATE TABLE notify_deliveries (
    notification_id INTEGER NOT NULL REFERENCES notifications(id) ON DELETE CASCADE,
    channel_id      INTEGER NOT NULL REFERENCES notify_channels(id) ON DELETE CASCADE,
    status          TEXT NOT NULL CHECK (status IN ('pending', 'sending', 'sent', 'failed', 'held', 'expired')),
    attempts        INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at INTEGER,
    last_attempt_at INTEGER,
    sent_at         INTEGER,
    last_error      TEXT,                     -- 最近一次失败的原因（给人看的中文，不含地址和密钥）
    note            TEXT,                     -- 现在的情况（安静时段推迟到几点、服务重启后重发……）
    expires_at      INTEGER NOT NULL,
    manual          INTEGER NOT NULL DEFAULT 0 CHECK (manual IN (0, 1)),
    PRIMARY KEY (notification_id, channel_id)
) STRICT, WITHOUT ROWID;
CREATE INDEX idx_notify_deliveries_due ON notify_deliveries(status, next_attempt_at);
CREATE INDEX idx_notify_deliveries_channel ON notify_deliveries(channel_id, status);

-- 通知去重、合并用的状态：持续存在的事（账号登录失效、拉取连续失败……），和还没发出去的单次的事（状态变了、
-- 新发现了作品……）。key 是"种类:对象"，如 account_expired:3、sync_failed:17。服务重启后照这张表接着判断：
-- 发过的不再发，重启期间出现的照常发。
CREATE TABLE notify_conditions (
    key             TEXT PRIMARY KEY,
    kind            TEXT NOT NULL,
    payload         TEXT NOT NULL,            -- JSON：最近一次看到的样子
    first_seen_at   INTEGER NOT NULL,
    last_seen_at    INTEGER NOT NULL,
    ready_at        INTEGER NOT NULL,         -- 从这时起可以发（持续够久，或者有事件确认）
    notified_at     INTEGER,                  -- 发过"开始"的通知；NULL = 还没发
    notification_id INTEGER,                  -- 那条通知（通知会被定期清理，所以不加外键）
    resolved_at     INTEGER                   -- 已经不在了，等着发"恢复"的通知
) STRICT, WITHOUT ROWID;

-- 通知看到过的组件上架情况：拿它和 listings 比较，找出新出现的作品和网易侧状态的变化。
CREATE TABLE notify_listings (
    listing_id INTEGER PRIMARY KEY REFERENCES listings(id) ON DELETE CASCADE,
    status     TEXT NOT NULL DEFAULT ''
) STRICT;

-- 通知看各个网易账号的站内消息的进度，每个账号一行（主键就是账号的编号，不自己发编号）。
--   baseline_at    第一次成功看过的时间：那时已经在的消息只记下、不发。没有这一行（或为 NULL）的账号——新加的、
--                  头一回启用的——下一次看到的都算已有的
--   checked_at     最近一次成功看过
--   failures       最近连续失败的次数（网易出错、回复格式不对；账号不可用时跳过，不算失败），成功一次清零
--   last_error / failing_since  最近一次失败的原因（不含消息标题）、这一串失败从什么时候开始
CREATE TABLE notify_mail_accounts (
    account_id    INTEGER NOT NULL REFERENCES netease_accounts(id) ON DELETE CASCADE,
    baseline_at   INTEGER,
    checked_at    INTEGER,
    failures      INTEGER NOT NULL DEFAULT 0 CHECK (failures >= 0),
    last_error    TEXT,
    failing_since INTEGER,
    PRIMARY KEY (account_id)
) STRICT, WITHOUT ROWID;

-- 通知看到过的站内消息：按"账号 + 网易给的消息编号"去重，重启后不重发。不存标题和正文。
-- dedupe_key 只给系统通知、重要通知：类别和标题的摘要（SHA-256，不是标题本身）。几个账号收到的同一条群发消息，
-- 靠它和 mail_time（网易给的发送时间，解析不了时为 NULL）认出是同一条、只发一次（规则见 internal/notify 的 mailbox.go）。
-- announced = 1：这一封记成了一件通知（只记下不发的——账号第一次看时已有的、不推的类别、太旧的——是 0）。
-- last_seen_at 是最近一次在列表里看到它；太久没看到的定期清理（见 internal/notify 的 Prune）。
CREATE TABLE notify_mail_seen (
    account_id    INTEGER NOT NULL REFERENCES netease_accounts(id) ON DELETE CASCADE,
    mail_id       TEXT NOT NULL,
    dedupe_key    TEXT,
    mail_time     INTEGER,
    announced     INTEGER NOT NULL DEFAULT 0 CHECK (announced IN (0, 1)),
    first_seen_at INTEGER NOT NULL,
    last_seen_at  INTEGER NOT NULL,
    PRIMARY KEY (account_id, mail_id)
) STRICT, WITHOUT ROWID;
CREATE INDEX idx_notify_mail_seen_dedupe ON notify_mail_seen(dedupe_key) WHERE dedupe_key IS NOT NULL;
CREATE INDEX idx_notify_mail_seen_last ON notify_mail_seen(last_seen_at);

-- 通知看到过的开发者平台首页新闻：key 是文章地址（没有地址时是标题）的 SHA-256。第一次看时已有的只记下、不发
-- （settings 表的 notify.news_since 记着从什么时候开始看）。太久没看到的定期清理。
CREATE TABLE notify_news_seen (
    key           TEXT PRIMARY KEY,
    first_seen_at INTEGER NOT NULL,
    last_seen_at  INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

-- ───────────────────────── 默认角色 ─────────────────────────
-- 除「管理员」外都能在后台修改。

INSERT INTO roles (name, display_name, description, is_system, created_at) VALUES
    ('admin',   '管理员', '全部权限', 1, unixepoch()),
    ('finance', '财务',   '打款、录入到账、计算分成、管理拉取', 0, unixepoch()),
    ('member',  '成员',   '只看自己的账', 0, unixepoch()),
    ('viewer',  '只读',   '只读', 0, unixepoch()),
    ('visitor', '访客',   '只看授权组件的流水', 0, unixepoch());

INSERT INTO role_permissions (role_id, node)
SELECT id, '*' FROM roles WHERE name = 'admin';

INSERT INTO role_permissions (role_id, node)
SELECT r.id, n.column1 FROM roles r, (VALUES
    ('balance.view.all'), ('payments.view.all'), ('payments.manage'),
    ('income.view.all'), ('income.manage'), ('sync.manage'),
    ('members.view'), ('items.view'), ('settings.netease')
) n WHERE r.name = 'finance';

INSERT INTO role_permissions (role_id, node)
SELECT r.id, n.column1 FROM roles r, (VALUES
    ('balance.view.own'), ('payments.view.own'), ('income.view.own')
) n WHERE r.name = 'member';

INSERT INTO role_permissions (role_id, node)
SELECT r.id, n.column1 FROM roles r, (VALUES
    ('balance.view.all'), ('payments.view.all'), ('income.view.all'),
    ('members.view'), ('items.view')
) n WHERE r.name = 'viewer';

INSERT INTO role_permissions (role_id, node)
SELECT id, 'income.view.own' FROM roles WHERE name = 'visitor';
