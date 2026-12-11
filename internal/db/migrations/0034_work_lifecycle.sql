-- b92：作品操作再加删除、上架、预约上架、取消预约（kind 本来只约束写法，不用重建表）。work_operations 多四列：
--   confirm_name        删除：发起时人输入的作品名（要和网易上的名字逐字一样，后台发之前按详情再比一次）
--   appoint_time        预约上架：发给网易的时刻（北京时间 "YYYY-MM-DD HH:MM:00"）
--   real_status_before  删除 / 上架这几种：写之前详情里的 item_real_status（1 在架、8 上过架、99 从未上架、100 自测）
--   appoint_before      预约 / 取消预约：写之前列表里的 appoint_online_time 原文
ALTER TABLE work_operations ADD COLUMN confirm_name TEXT CHECK (confirm_name IS NULL OR length(confirm_name) BETWEEN 1 AND 200);
ALTER TABLE work_operations ADD COLUMN appoint_time TEXT
    CHECK (appoint_time IS NULL OR appoint_time GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9] [0-9][0-9]:[0-9][0-9]:00');
ALTER TABLE work_operations ADD COLUMN real_status_before INTEGER;
ALTER TABLE work_operations ADD COLUMN appoint_before TEXT;
