-- b103（作品页补的几样；r17 P1）。
--
-- listings.appoint_online_time：最近一次读到的作品列表里这件作品的 appoint_online_time 原文（网易上实际的预约上架时刻；网页上预约的
-- 也有）。镜像时照这一次的写，没给、空的记成 NULL（= 没有预约）。升级前就有的行等下一次读作品列表才有。
ALTER TABLE listings ADD COLUMN appoint_online_time TEXT;

-- listings.status_at 不回填（r17 P1）：0037 把已有的行补成了升级那一刻，升级 24 小时之后所有长期审核通过、没上架的旧作品会一齐
-- 列进"审核通过还没上架"。这里全部置空：status_at 只记平台亲眼看到状态变了的那一刻，空着的（第一次看到时就是这个状态、升级之前
-- 就是的）不催。0037 已经提交但没上过真机，两条在同一次升级里先后跑。
UPDATE listings SET status_at = NULL;
