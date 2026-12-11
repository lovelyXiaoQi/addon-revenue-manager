-- b94（r13、r14 评审的修复）。
--
-- work_operations.base_error_code：挂到主包核对时把 error_code 改成 slaves_missing / related_changed 之前的代号；之后的核对看到
-- 少了的都回来了、变化也没了，error_code 复原成它（没有时 not_reflected：网易接受了、还没确认生效）。
ALTER TABLE work_operations ADD COLUMN base_error_code TEXT;

-- submission_sends.same_package_ok：这一次发送时人明确放行"这个资源包已经由同账号另一份提交建成了作品"（package_already_created，
-- r13 N1：请求带 confirmed_same_package）。重新发送时照这一次的请求改写。
ALTER TABLE submission_sends ADD COLUMN same_package_ok INTEGER NOT NULL DEFAULT 0 CHECK (same_package_ok IN (0, 1));

-- listings.absent_at：最近一次算进"连续缺席"的那次完整列表的时刻（r15 F1：两次之间至少隔 10 分钟才算第二次，免得两次紧挨着的
-- 读把网易一次瞬时的漏项凑成"连续两次缺席"）。看见时清空（同 absent_count）。
ALTER TABLE listings ADD COLUMN absent_at INTEGER;

-- work_operations.appoint_after：预约 / 取消预约写完（或核对时）列表里读到的 appoint_online_time 原文（r15 F3：时刻对不上时给人看）。
ALTER TABLE work_operations ADD COLUMN appoint_after TEXT;
