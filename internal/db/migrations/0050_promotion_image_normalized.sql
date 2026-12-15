-- 宣传图标出平台重新编码过的（解码前按文件头估内存、只解码一次、不带原文件的元数据）：迁移之后保存的工作图和成图是 1，
-- 之前原样存下的上传文件是 0，给浏览器看、传给网易之前都要先重新编码。
ALTER TABLE promotion_images ADD COLUMN normalized INTEGER NOT NULL DEFAULT 0 CHECK (normalized IN (0,1));

-- 定期清理（旧图保留 30 天）按引用找图：哪些素材版本的成图、源图还指着它。
CREATE INDEX promotion_materials_image ON promotion_materials(image_sha256) WHERE image_sha256 IS NOT NULL;
CREATE INDEX promotion_materials_source ON promotion_materials(source_sha256) WHERE source_sha256 IS NOT NULL;
