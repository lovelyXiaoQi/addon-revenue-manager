-- 0026：前置组件与主包 / 副包（b77）。从上一版的库原地升级：两张表各加一列，已有的行为空。
--   listings.pri_type  网易作品列表里这件作品的主类别（2 add-ons、9 前置模组……；真机手机版列表行都带）：提交的选项里"能选的
--                      前置组件"（pri_type 9、在架）和"能选的主包"（pri_type 2、在架）从这里挑，不为此另请求网易。网易某一次
--                      没给时不清掉之前记下的；为空是从没读到过（下一次读作品列表时填上）。
--   submission_sends.dlc_master_detail  发送设成副包的提交时读到的主包的现状（{item_id, item_name, slave_list}，JSON）：拼
--                      dlc_info 的 master、slave_list 用，预览里照它写。
ALTER TABLE listings ADD COLUMN pri_type INTEGER CHECK (pri_type IS NULL OR pri_type BETWEEN 0 AND 999999);
ALTER TABLE submission_sends ADD COLUMN dlc_master_detail TEXT CHECK (dlc_master_detail IS NULL OR json_valid(dlc_master_detail));
