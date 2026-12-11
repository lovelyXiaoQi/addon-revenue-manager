-- b97（总览的待处理：发往网易、作品操作停下来等人的几类）。
--
-- listings.status_at：最近一次看到网易状态变成现在这个的时刻（Unix 秒；镜像时状态和上一次不同才换，新建的上架项是第一次看到的
-- 时刻）。"审核通过（accept）多久还没上架"按它算。升级前就有的行不知道状态是什么时候变的，记成升级时最近一次看到它的时刻
-- （last_seen_at）：从那时起算，不会一升级就催。
ALTER TABLE listings ADD COLUMN status_at INTEGER;
UPDATE listings SET status_at = last_seen_at;
