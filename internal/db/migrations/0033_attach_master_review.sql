-- b89（r12 评审的修复：挂到主包）。work_operations 多几列：
--   list_digest        挂到主包：发起时带回的预览里主包名单的摘要（各项 item_id 按先后用逗号连起来的 SHA-256）；后台真发之前
--                      读到的名单算出来不一样就不发（list_changed）
--   lost_acknowledged  挂到主包：发起时人明确放行"以前挂过的副包现在不在名单里"（master_lost_slaves）
--   related_before     挂到主包：写之前记下的主包（作品列表里的 status、apply_review_time，详情的 item_version）和名单每一项
--                      （在不在作品列表里、status、apply_review_time）；写完、核对时拿它比
--   related_changed    写完 / 核对时主包或原有副包变了的（[{item_id, item_name, key, before, after}]）
--   residue_dropped    写完 / 核对时名单里不见了的、写之前就不在作品列表里的（残留）
--   resolved_from      定结论之前的 error_code（定结论时 error_code 清空、reason 换成"人工定结论：…"）
--   confirmed_by、confirmed_at  确认排队的人、时刻（删账号时置空）
ALTER TABLE work_operations ADD COLUMN list_digest TEXT CHECK (list_digest IS NULL OR (length(list_digest) = 64 AND list_digest NOT GLOB '*[^0-9a-f]*'));
ALTER TABLE work_operations ADD COLUMN lost_acknowledged INTEGER NOT NULL DEFAULT 0 CHECK (lost_acknowledged IN (0, 1));
ALTER TABLE work_operations ADD COLUMN related_before TEXT CHECK (related_before IS NULL OR json_valid(related_before));
ALTER TABLE work_operations ADD COLUMN related_changed TEXT CHECK (related_changed IS NULL OR json_valid(related_changed));
ALTER TABLE work_operations ADD COLUMN residue_dropped TEXT CHECK (residue_dropped IS NULL OR json_valid(residue_dropped));
ALTER TABLE work_operations ADD COLUMN resolved_from TEXT;
ALTER TABLE work_operations ADD COLUMN confirmed_by INTEGER REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE work_operations ADD COLUMN confirmed_at INTEGER;
