-- 0011：QQ 目标群主动发言授权的最近一次确定结果（internal/qqchan 的 grant.go）。从 0010 的库原地升级，只给 qq_target 加列。
--
-- 授权以查"机器人群内状态"的 allow_proactive_msg 为准。查询失败时保留上一次确定的结果；结果存库，进程重启后先用它，查到新的
-- 再更新——重启不会让"目标群未授权机器人主动发言"这条问题消失又出现（那样通知会先发"已恢复"、再发一次"出问题"）。
--
--   grant_state        allowed 已授权 / denied 未授权；NULL = 这个目标群还没查到过确定的结果
--   grant_checked_at   查到这个结果的时刻
--   grant_denied_since 未授权从什么时候开始（连续查到未授权时不变）；不是 denied 时为 NULL
--
-- 换目标群（确认了别的群）时清空：结果是群的，不是机器人的。
ALTER TABLE qq_target ADD COLUMN grant_state TEXT CHECK (grant_state IN ('allowed', 'denied'));
ALTER TABLE qq_target ADD COLUMN grant_checked_at INTEGER;
ALTER TABLE qq_target ADD COLUMN grant_denied_since INTEGER;
