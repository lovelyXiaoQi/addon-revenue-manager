-- b78（r10 评审的修复，发往网易）。
--
-- submission_sends（H1：新建"结果不明"之后不放行重复新建）：
--   items_before    第一次写作品之前作品列表里全部作品的编号（JSON 字符串数组）。只在"之前没有任何一次写结果不明"时记，
--                   之后不覆盖：核对、再发之前都拿它找"写之后新出现的作品"
--   first_write_at  记下 items_before 的那一次写作品的请求发出的时刻
--   last_write_at   最近一次写作品的请求发出的时刻
--   uncertain_at    最近一次结果不明（超时、断线、5xx、被打断、回了 ok 却没有编号、要排队确认）的那一次写发出的时刻；
--                   不为空时基线锁定，再发要等够时间、核对够次数
--   clean_checks    uncertain_at 之后等够了时间、没有发现任何新作品的核对时刻（JSON 数组）；发现了新作品或者又写了一次就清空
-- 升级前已经是结果不明 / 等确认排队的：uncertain_at 取最近一次更新的时刻（没有基线，只能核对后算成功）。
--
-- submission_bases（M3：重读现状之后不拿预填的旧值盖掉网页上新改的值）：
--   prefilled       资料里每个预填过的键"当时预填所依据的现状"（资料的写法，JSON 对象）。资料里的值和它一样就是用户没改过：
--                   重读现状时跟着新现状走；不一样的是用户改过的，保留，发往网易时只合进这些。预填之前、升级之前预填的为空
--                   （按最近一次读到的现状算，同以前）。
ALTER TABLE submission_sends ADD COLUMN items_before TEXT CHECK (items_before IS NULL OR json_valid(items_before));
ALTER TABLE submission_sends ADD COLUMN first_write_at INTEGER;
ALTER TABLE submission_sends ADD COLUMN last_write_at INTEGER;
ALTER TABLE submission_sends ADD COLUMN uncertain_at INTEGER;
ALTER TABLE submission_sends ADD COLUMN clean_checks TEXT CHECK (clean_checks IS NULL OR json_valid(clean_checks));
ALTER TABLE submission_bases ADD COLUMN prefilled TEXT CHECK (prefilled IS NULL OR json_valid(prefilled));

UPDATE submission_sends SET uncertain_at = updated_at, last_write_at = updated_at
    WHERE writes > 0 AND submission_id IN (SELECT id FROM submissions WHERE state IN ('unknown', 'confirm_queue'));
