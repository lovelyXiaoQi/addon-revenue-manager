-- b102（作品操作补齐：自测 / 取消自测、改价）。
--
-- work_operations.pass_check：自测——发起时选的 self_test_pass_check（1 免机审自测，0 机审自测）；别的种类 NULL。
-- work_operations.price_new：改价——要改成的定价 {"price_type":"diamond","price":钻石数,"price_rank":档位}（发起时定下，发出去的就是它）。
-- work_operations.price_before：改价——紧挨着写之前读的详情里的定价（同样的三个键）。
-- work_operations.price_after：改价——写完（或核对时）读的详情里的定价（同样的三个键；和发出去的对不上时 price_mismatch 看它）。
ALTER TABLE work_operations ADD COLUMN pass_check INTEGER CHECK (pass_check IS NULL OR pass_check IN (0, 1));
ALTER TABLE work_operations ADD COLUMN price_new TEXT CHECK (price_new IS NULL OR json_valid(price_new));
ALTER TABLE work_operations ADD COLUMN price_before TEXT CHECK (price_before IS NULL OR json_valid(price_before));
ALTER TABLE work_operations ADD COLUMN price_after TEXT CHECK (price_after IS NULL OR json_valid(price_after));
