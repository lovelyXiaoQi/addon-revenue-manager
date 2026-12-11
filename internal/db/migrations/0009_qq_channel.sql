-- 0009：QQ 通知渠道（运行时这一侧，internal/qqchan）。从 0008 的库原地升级，只加表和列，不动已有的数据。
--
-- 真实探测（2026-12-08）：主动消息三次都被拒（40034105），被动回复（对群里 @机器人 的消息，60 分钟内、每条 @ 有限的几个
-- 序号）都成功。所以 QQ 渠道的通知一律先存着（notify_deliveries 里 status = 'held'），等有人 @ 时合进回复里带出，或者
-- 最近一小时有可用的回复锚点时马上作为对它的被动回复发出；设置里打开了"主动发送"、又没有可用的锚点时，才试主动发送。
-- 一个部署一个机器人、一个目标群、纯文本。
--
-- qq_bot（单行）
--   app_id       机器人的 AppID（不是秘密，用作隔离键：qq_bindings、qq_target 都按它区分；换 AppID 时旧的自然失效）
--   secret_enc   AppSecret，secret.Box 加密（用途 notify-channel，同飞书渠道的配置）；NULL = 被 reset-encrypted 清掉了
--   enabled      启用：启用且有 AppSecret 时运行时才连长连接
--   max_replies  每条 @ 消息最多用几个回复序号（腾讯：普通群 5，机器人的开发者是群主或管理员的群 50；实测第 6 条也成功）
--   active_send  主动发送（默认关）。打开时没有可用的回复锚点的新通知先试主动发送
--   active_state 主动发送的状态：unknown 还没试过或刚恢复尝试；ok 最近一次成功（active_ok_at）；restricted 被拒（40034105、
--                40034102：没有权限），暂停后续的主动尝试，直到有人在设置里手动重试、或者收到目标群的 GROUP_MSG_RECEIVE；
--                backoff 超频（40034100），active_retry_at 之后再试。active_code、active_at 是最近一次被拒的码和时刻
--
-- qq_target（每个 AppID 至多一行）：目标群。由有 settings.notify 的人在网页上生成一次性的群确认码（qq_target_codes），
-- 群主或管理员在群里 @机器人 发"确认群 <码>"，这个群就成为目标群。
--   state  confirmed 已确认；unavailable 腾讯说机器人不在群里或被禁言（再有一次成功的回复就回到 confirmed）；
--          removed 机器人被移出了群（GROUP_DEL_ROBOT）：等于未确认，要重新确认
--   problem / problem_code / problem_at  不可用的原因（本包写好的说法、腾讯的错误码、时刻）
--   confirmed_by  生成确认码的平台账号
--
-- qq_target_codes（每个 AppID 至多一行）：群确认码。同一时间只有一个（重新生成就替换），只存带服务器密钥的摘要（用途 qq-target-code），
-- 5 分钟有效、用一次就删；猜错 failures 次（上限见 qqchan）就作废。
--
-- qq_inbox：收到过的群 @ 消息（按 d.id 去重；断线恢复补发的、腾讯重投的不再处理）。保留 48 小时。
--
-- qq_anchors：回复锚点（每一条收到的 @ 消息一行）。base_at 是回复时效的起点（消息时间和收到时刻里早的那个），
--   expires_at = base_at + 55 分钟（腾讯 60 分钟，留余量）；next_seq 是下一个可用的回复序号，到 max_seq 为止；
--   pushable：这条 @ 来自已确认的目标群里已绑定、账号可用的人，可以拿它在之后发新通知；disabled_*：腾讯说这个锚点
--   过期或超次了，不再用。
--
-- qq_replies：发送账本。被动回复每个"锚点 + 序号"一行；主动发送（purpose = active）没有锚点（anchor_id NULL、seq 0）。
--   text 是冻结的报文：被动回复结果不明时只用同一个锚点、同一个序号重试同一段文字，不换锚点、不换序号；主动发送结果不明时
--   不重试（可能已经发出去了），记结果待核。status：sending 发出中（进程重启时还是它的，按结果不明处理）、sent 有成功的
--   回执（receipt）、rejected 腾讯明确拒绝了（code、http_status）、unknown 结果不明（带出的通知记成结果待核）。
--   notify_deliveries.qq_reply_id 指向它：被哪一条回复占着（status 还是 held），或者是哪一条回复带出的（status 是 sent）。
--   编号出现在送达记录的说明里（"在 QQ 回复 #12 中带出"），清理后也不复用（AUTOINCREMENT）；锚点的编号只在这两张表之间用。
--
-- qq_gateway（每个 AppID 一行）：长连接的会话记账（qqbot.QuotaLedger 的 JSON：腾讯给的配额、本机最近 24 小时的拨号时刻）、
--   恢复点（session_enc 用 secret.Box 加密，用途 qq-gateway-session；seq 已处理完的 s）、可能漏收的时段（gap_from、gap_to：
--   断开到重新上线；腾讯恢复连接时不补发漏掉的 @，见真实探测）、长连接的终态（terminal*：凭据不对、封禁、下线……，人处理后清掉）。
--
-- notify_deliveries 新增的列：qq_reply_id（见上）；needs_review 结果待核（不再自动带出、不过期，等人核实）；provider_code
-- 腾讯最近一次给的错误码。飞书渠道的行这三列永远是 NULL / 0 / NULL。
CREATE TABLE qq_bot (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    app_id      TEXT NOT NULL CHECK (app_id <> ''),
    secret_enc  TEXT,
    enabled     INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    max_replies INTEGER NOT NULL DEFAULT 5 CHECK (max_replies BETWEEN 1 AND 50),
    active_send INTEGER NOT NULL DEFAULT 0 CHECK (active_send IN (0, 1)),
    active_state TEXT NOT NULL DEFAULT 'unknown' CHECK (active_state IN ('unknown', 'ok', 'restricted', 'backoff')),
    active_code INTEGER,
    active_at   INTEGER,
    active_ok_at INTEGER,
    active_retry_at INTEGER,
    updated_at  INTEGER NOT NULL,
    updated_by  INTEGER REFERENCES users(id) ON DELETE SET NULL
) STRICT;

CREATE TABLE qq_target (
    app_id       TEXT PRIMARY KEY CHECK (app_id <> ''),
    group_id     TEXT NOT NULL CHECK (group_id <> ''),
    state        TEXT NOT NULL CHECK (state IN ('confirmed', 'unavailable', 'removed')),
    confirmed_at INTEGER NOT NULL,
    confirmed_by INTEGER REFERENCES users(id) ON DELETE SET NULL,
    problem      TEXT,
    problem_code INTEGER,
    problem_at   INTEGER
) STRICT;

CREATE TABLE qq_target_codes (
    app_id     TEXT PRIMARY KEY CHECK (app_id <> ''),
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    digest     TEXT NOT NULL,
    failures   INTEGER NOT NULL DEFAULT 0 CHECK (failures >= 0),
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    CHECK (expires_at > created_at)
) STRICT;

CREATE TABLE qq_inbox (
    app_id  TEXT NOT NULL,
    msg_id  TEXT NOT NULL CHECK (msg_id <> ''),
    seen_at INTEGER NOT NULL,
    PRIMARY KEY (app_id, msg_id)
) STRICT, WITHOUT ROWID;
CREATE INDEX idx_qq_inbox_seen ON qq_inbox(seen_at);

CREATE TABLE qq_anchors (
    id            INTEGER PRIMARY KEY,
    app_id        TEXT NOT NULL CHECK (app_id <> ''),
    group_id      TEXT NOT NULL CHECK (group_id <> ''),
    msg_id        TEXT NOT NULL CHECK (msg_id <> ''),
    base_at       INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    max_seq       INTEGER NOT NULL CHECK (max_seq BETWEEN 1 AND 50),
    next_seq      INTEGER NOT NULL DEFAULT 1 CHECK (next_seq >= 1),
    pushable      INTEGER NOT NULL DEFAULT 0 CHECK (pushable IN (0, 1)),
    disabled_at   INTEGER,
    disabled_code INTEGER,
    created_at    INTEGER NOT NULL,
    UNIQUE (app_id, msg_id)
) STRICT;
CREATE INDEX idx_qq_anchors_usable ON qq_anchors(app_id, group_id, pushable, expires_at);

CREATE TABLE qq_replies (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id      TEXT NOT NULL CHECK (app_id <> ''),
    group_id    TEXT NOT NULL CHECK (group_id <> ''),
    anchor_id   INTEGER REFERENCES qq_anchors(id) ON DELETE CASCADE,
    seq         INTEGER NOT NULL CHECK (seq BETWEEN 0 AND 50),
    purpose     TEXT NOT NULL CHECK (purpose IN ('reply', 'push', 'active')),
    text        TEXT NOT NULL,
    status      TEXT NOT NULL CHECK (status IN ('sending', 'sent', 'rejected', 'unknown')),
    attempts    INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    receipt     TEXT,
    code        INTEGER,
    http_status INTEGER,
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL,
    CHECK ((purpose = 'active' AND anchor_id IS NULL AND seq = 0) OR (purpose <> 'active' AND anchor_id IS NOT NULL AND seq >= 1)),
    UNIQUE (anchor_id, seq)
) STRICT;
CREATE INDEX idx_qq_replies_status ON qq_replies(status);

CREATE TABLE qq_gateway (
    app_id        TEXT PRIMARY KEY CHECK (app_id <> ''),
    quota         TEXT NOT NULL DEFAULT '{}',
    session_enc   TEXT,
    seq           INTEGER,
    intents       INTEGER,
    point_at      INTEGER,
    gap_from      INTEGER,
    gap_to        INTEGER,
    terminal      TEXT,
    terminal_code INTEGER,
    terminal_at   INTEGER,
    updated_at    INTEGER NOT NULL
) STRICT;

ALTER TABLE notify_deliveries ADD COLUMN qq_reply_id INTEGER;
ALTER TABLE notify_deliveries ADD COLUMN needs_review INTEGER NOT NULL DEFAULT 0 CHECK (needs_review IN (0, 1));
ALTER TABLE notify_deliveries ADD COLUMN provider_code INTEGER;
CREATE INDEX idx_notify_deliveries_qq_reply ON notify_deliveries(qq_reply_id) WHERE qq_reply_id IS NOT NULL;
