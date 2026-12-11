-- 0014：作品列表里的提审时间（apply_review_time），用来认"同一个状态又审了一轮"（internal/notify 的作品审核）。
-- 从 0013 的库原地升级，只加列，已有的行不变、新列是 NULL。
--
-- 真机（2026-12-09）：一件本来就是审核未通过（reject）的作品原样再提审，9 秒后被机审再次驳回；两次刷新作品列表之间状态走了
-- 一圈回到 reject，前后看到的状态一样，平台没有通知。列表里的 apply_review_time 变成了这次提审的时刻：它是一轮审核的身份。
--
-- 存网易给的原文（如 "2026-12-08T18:12:47.203000+00:00"），不是 Unix 秒，所以不叫 *_at；名字同网易的字段，和存原文的
-- online_time 一样以 _time 结尾。只拿来比相等（精度到微秒，不解析）。NULL = 没有（网易没给过、给的不是字符串、超过 64 个字符）。
--
--   listings.apply_review_time         最近一次在网易作品列表里看到的提审时间。网易这一次没给时保留之前的（不冲成 NULL）。
--   notify_listings.apply_review_time  通知上一轮对照时记下的提审时间。NULL = 还没记过（这次升级之前就有的行、第一次看到时
--                                      网易就没给）：第一次看到有值时只记下、不发（底数）。
ALTER TABLE listings ADD COLUMN apply_review_time TEXT
    CHECK (apply_review_time IS NULL OR length(apply_review_time) BETWEEN 1 AND 64);
ALTER TABLE notify_listings ADD COLUMN apply_review_time TEXT
    CHECK (apply_review_time IS NULL OR length(apply_review_time) BETWEEN 1 AND 64);
