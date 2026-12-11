-- 0005：网易账号、拉取状态记下最近一次错误的代号（与接口出错时的 code 相同，如 netease_unavailable、netease_error、
-- netease_orders_incomplete），界面按代号分支，不按文字。从 0004 的库原地升级，数据不丢。
--   netease_accounts.last_error_code  与 last_error 一起写、一起清
--   sync_state.last_error_code         与 last_error 一起写、一起清
-- 错误没有代号的（程序错误、流水争议的提示等）为 NULL。已有的行一律 NULL：升级之前只记了文字，不从文字倒推代号。
ALTER TABLE netease_accounts ADD COLUMN last_error_code TEXT;
ALTER TABLE sync_state ADD COLUMN last_error_code TEXT;
