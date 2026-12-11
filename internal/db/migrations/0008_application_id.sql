-- 0008：库头写上这个平台的应用标识（db.ApplicationID，ASCII 的 "ARRS"）。打开已有的库之前都核对它（db.Identify）：
-- 别的程序的库、旧版平台的库（它的最后一版也是 user_version 3）不会被当成这个平台的库迁移。
-- 只改库头的一个字段，不动任何表和数据；从 0007 的库原地升级。init 新建的库经过这一步，直接带着它。
PRAGMA application_id = 1095914067;
