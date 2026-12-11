-- 0044（b150）：团队名称和图标（internal/brand）。从 0043 的库原地升级，只加一张空表，不动已有的数据：没有这一行就是"没设过"——
-- 名称显示成「组件管理平台」，图标用程序里画的默认图标。
--
-- 权限：新节点 settings.brand（internal/perm）。管理员角色是 *，自动就有；别的角色（含管理员自己建的）不动，由管理员在后台按需加。
--
-- brand（至多一行，id 固定是 1）
--   name          团队名称：去掉首尾空白后 1–20 个字符（按 Unicode 字符计），不含控制字符、格式字符、换行（brand.CheckName）；
--                 只传过图标、没设过名称时是 ''
--   icon_png      上传的图标重新编码成的 PNG（去掉了元数据和拼接在图片后面的内容，不超过 4 MiB）；NULL = 用默认图标
--   icon_version  icon_png 的 SHA-256 前 12 位十六进制，图标地址的版本号
--   icon_width、icon_height  图标的宽、高（32–2048 像素）
--   这四项同时有、同时没有
--   updated_at、updated_by   最近一次修改的时刻、操作人（账号删了置空）
CREATE TABLE brand (
    id           INTEGER PRIMARY KEY CHECK (id = 1),
    name         TEXT NOT NULL DEFAULT '' CHECK (length(name) <= 20 AND name = trim(name) AND instr(name, char(10)) = 0),
    icon_png     BLOB CHECK (icon_png IS NULL OR length(icon_png) BETWEEN 1 AND 4194304),
    icon_version TEXT CHECK (icon_version IS NULL OR (length(icon_version) = 12 AND icon_version NOT GLOB '*[^0-9a-f]*')),
    icon_width   INTEGER CHECK (icon_width IS NULL OR icon_width BETWEEN 32 AND 2048),
    icon_height  INTEGER CHECK (icon_height IS NULL OR icon_height BETWEEN 32 AND 2048),
    updated_at   INTEGER NOT NULL,
    updated_by   INTEGER REFERENCES users(id) ON DELETE SET NULL,
    CHECK ((icon_png IS NULL) = (icon_version IS NULL)),
    CHECK ((icon_png IS NULL) = (icon_width IS NULL)),
    CHECK ((icon_png IS NULL) = (icon_height IS NULL))
) STRICT;
