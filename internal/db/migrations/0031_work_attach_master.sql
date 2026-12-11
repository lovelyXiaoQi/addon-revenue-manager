-- 作品操作多一种"挂到主包"（attach_master，b85，internal/works 的 attach.go）：建成后由平台发一次整份往返的更新，把作品设成
-- 某个主包的副包，带主包此刻的完整名单再加上自己。
--
--   master_item_id  要挂到的主包的作品编号；master_name 写之前读到的主包的名字
--   list_before     写之前读到的主包名下的副包名单（slave_list 的原文，JSON 数组）：永远留着——写完少了哪一件，人照它在网易的
--                   网页上逐个挂回
--   missing         写之后（或核对时）发现 list_before 里不见了的那几项（JSON 数组）
ALTER TABLE work_operations ADD COLUMN master_item_id TEXT
    CHECK (master_item_id IS NULL OR (length(master_item_id) = 19 AND master_item_id NOT GLOB '*[^0-9]*'));
ALTER TABLE work_operations ADD COLUMN master_name TEXT;
ALTER TABLE work_operations ADD COLUMN list_before TEXT CHECK (list_before IS NULL OR json_valid(list_before));
ALTER TABLE work_operations ADD COLUMN missing TEXT CHECK (missing IS NULL OR json_valid(missing));
