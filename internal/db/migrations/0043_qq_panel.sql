-- 0043（b142）：QQ 机器人的指令面板（群里 ＠机器人 时弹出的一排可点的指令；internal/qqchan 的 panel.go）。从 0042 的库原地升级，
-- 只加一张表，不动已有的数据。
--
-- 官方文档只写了服务端调接口这一种设置方式，所以由平台自己设：目标群确认之后、长连接上线时（库里记的不是现在这一版、不是现在的
-- 目标群）、设置页手动"重新同步"时。内容是代码里写死的一张表，带一个版本号（qqchan 的 panelVersion），改了就加 1。我们建的面板
-- 备注是固定的标记，同步时按它认出自己的面板；备注不是它的面板不碰；任何面板都不删。
--
-- qq_panel（每个 AppID 至多一行；没有这一行 = 没同步过）
--   panel_id        腾讯给的面板编号；NULL = 没有记录（没建过、腾讯说不存在了、建的结果不明）：下一次先翻列表、按备注接管，找不到才建
--   group_id        面板关联着的群（最近一次确认关联上的；建之前先记下要关联的群：结果不明、下一次按备注接管时按它对齐）
--   old_group_id    换了目标群：已经 add 了新群、del 旧群临时失败了，按 retry_at 接着 del（尽力而为：不影响同步算成；永久失败的
--                   不再 del，清掉）
--   synced_version  最近一次同步成功时的版本
--   result          最近一次同步的结果：ok / failed；NULL = 没同步过
--   error_kind      failed 的类别（本地的固定代号）：rejected 腾讯回了错误码（code）、http 腾讯回了 HTTP 错误而没有错误码（http_status）、
--                   timeout 超时、network 连接失败或断开、bad_reply 2xx 却缺了该有的东西
--   code / http_status   腾讯的错误码、HTTP 状态码。不存腾讯的 message 原文
--   failures        连续没做完的次数（临时失败、del 旧群临时失败按它退避：1 分钟、5 分钟、30 分钟，之后每小时）；做完清零
--   attempt_version / attempt_group   最近一次同步要同步成的版本和群：永久失败之后，这两样都没变就不再自动试（凭据一类的失败
--                   除外：长连接上线时再试）
--   attempt_at / ok_at   最近一次同步（有结果的）、最近一次成功的时刻
--   retry_at        下一次按时间自动重试的时刻（临时失败；或者成功了、旧群还没 del 掉）；NULL = 不按时间重试
CREATE TABLE qq_panel (
    app_id          TEXT PRIMARY KEY CHECK (app_id <> ''),
    panel_id        TEXT CHECK (panel_id <> ''),
    group_id        TEXT CHECK (group_id <> ''),
    old_group_id    TEXT CHECK (old_group_id <> ''),
    synced_version  INTEGER CHECK (synced_version >= 1),
    result          TEXT CHECK (result IN ('ok', 'failed')),
    error_kind      TEXT CHECK (error_kind IN ('rejected', 'http', 'timeout', 'network', 'bad_reply')),
    code            INTEGER,
    http_status     INTEGER CHECK (http_status BETWEEN 100 AND 599),
    failures        INTEGER NOT NULL DEFAULT 0 CHECK (failures >= 0),
    attempt_version INTEGER,
    attempt_group   TEXT,
    attempt_at      INTEGER,
    ok_at           INTEGER,
    retry_at        INTEGER,
    updated_at      INTEGER NOT NULL,
    -- 失败才有类别、码；排了按时间的重试的，要么失败了，要么还有旧群要 del；有旧群要 del 就一定有面板。
    CHECK (CASE WHEN COALESCE(result, '') = 'failed' THEN error_kind IS NOT NULL
                ELSE error_kind IS NULL AND code IS NULL AND http_status IS NULL END),
    CHECK (retry_at IS NULL OR COALESCE(result, '') = 'failed' OR old_group_id IS NOT NULL),
    CHECK (old_group_id IS NULL OR panel_id IS NOT NULL)
) STRICT;
