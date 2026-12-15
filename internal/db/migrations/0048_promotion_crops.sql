-- 解除旧图片表的固定宽高约束。事务内先保存引用再换表，已有版本及其使用权确认保持不变。
CREATE TEMP TABLE promotion_refs(
    component_id INTEGER NOT NULL, version INTEGER NOT NULL, image_sha256 TEXT NOT NULL,
    image_confirmed INTEGER NOT NULL, PRIMARY KEY(component_id,version)
) WITHOUT ROWID;
INSERT INTO promotion_refs SELECT component_id,version,image_sha256,image_confirmed
    FROM promotion_materials WHERE image_sha256 IS NOT NULL;
CREATE TABLE promotion_images_new (
    sha256 TEXT PRIMARY KEY CHECK (length(sha256)=64 AND sha256 NOT GLOB '*[^0-9a-f]*'),
    format TEXT NOT NULL CHECK (format IN ('png','jpeg')),
    width INTEGER NOT NULL CHECK (width BETWEEN 1 AND 8192),
    height INTEGER NOT NULL CHECK (height BETWEEN 1 AND 8192 AND width*height<=16777216),
    size INTEGER NOT NULL CHECK (size BETWEEN 1 AND 10485760),
    data BLOB NOT NULL CHECK (length(data)=size),
    created_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;
INSERT INTO promotion_images_new SELECT * FROM promotion_images;
UPDATE promotion_materials SET image_sha256=NULL,image_confirmed=0 WHERE image_sha256 IS NOT NULL;
DROP TABLE promotion_images;
ALTER TABLE promotion_images_new RENAME TO promotion_images;
UPDATE promotion_materials AS m SET image_sha256=r.image_sha256,image_confirmed=r.image_confirmed
    FROM promotion_refs AS r WHERE m.component_id=r.component_id AND m.version=r.version;
DROP TABLE promotion_refs;

-- 原图与取景坐标只给有素材权限的人重新裁剪。申请端始终读取 image_sha256 对应的成图。
ALTER TABLE promotion_materials ADD COLUMN source_sha256 TEXT REFERENCES promotion_images(sha256);
ALTER TABLE promotion_materials ADD COLUMN crop TEXT
    CHECK ((crop IS NULL AND source_sha256 IS NULL) OR
           (crop IS NOT NULL AND source_sha256 IS NOT NULL AND image_sha256 IS NOT NULL AND json_valid(crop) AND json_type(crop)='object'));
