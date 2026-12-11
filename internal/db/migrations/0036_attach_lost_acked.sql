-- b99（r16 V1）。
--
-- work_operations.lost_acked：挂到主包带 lost_acknowledged 发起时人放行的"以前挂过、此刻不在主包名单里"的那几件（写之前那一刻的
-- lost，作品编号的 JSON 数组）。同一个网易账号、同一个主包之后的挂到主包，这几件照旧列出（标"放行过"）、不再为它们挡；又少了
-- 新的才再挡。定结论时带的 missing_acknowledged 不算放行。
ALTER TABLE work_operations ADD COLUMN lost_acked TEXT CHECK (lost_acked IS NULL OR json_valid(lost_acked));
