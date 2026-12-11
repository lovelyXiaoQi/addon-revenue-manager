-- 0024：上架项记下网易作品列表里同步生成电脑版的两个标记（评审 r9 L3）。从上一版的库原地升级：listings 加两列，已有的行为空，
-- 下一次读作品列表时填上。
--   sync_pc_flag  作品列表的 sync_pc_flag：这件已经同步生成了电脑版（手机版那件和同步出来的电脑版那件都是 1）
--   can_sync_pc   作品列表的 can_synchronize_pc：网易让不让这件同步生成电脑版（详情里没有这个值，只有列表行里有）
-- 网易某一次没给时不清掉之前记下的；为空是从没读到过。读提交的网易现状（submission_bases）时连这两列一起看，不为此另发请求。
ALTER TABLE listings ADD COLUMN sync_pc_flag INTEGER CHECK (sync_pc_flag IN (0, 1));
ALTER TABLE listings ADD COLUMN can_sync_pc INTEGER CHECK (can_sync_pc IN (0, 1));
