-- b107（r18 D1：经平台挂过主包的作品删不掉）。
--
-- work_operations.detached_at：挂到主包（做成了的）之后，平台读到它已经在网易的网页上从主包摘掉了的时刻（删除前读到这件的详情已经不是
-- 副包、主包的名单里也没有它）。不为空时这次挂到主包不再算"平台挂过"：作品的 dlc 不再显示主包已挂，already_attached 不再挡，
-- 副包缺失的待处理不再列，以后挂到这个主包时也不把它当成以前挂过的副包。
ALTER TABLE work_operations ADD COLUMN detached_at INTEGER;
