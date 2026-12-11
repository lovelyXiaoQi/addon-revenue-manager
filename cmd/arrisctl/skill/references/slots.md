# 图位表

`form_options`（`part: "slots"`）回每个宣传图图位：`id` 编号、`title` 名字、`width`×`height` 尺寸、`required` 是否必填。

- 新建作品提交审批时，`required` 的图位都要有图。
- 图片的宽高必须**正好等于**图位的尺寸；PNG 或 JPEG，≤ 10 MB。
- 素材目录 `宣传图/`（或 `images/`）里的文件名写图位名或编号（如 `组件ICON.png`、`5.png`）；对不上时按尺寸唯一对上一个图位。
- `slots_status` 不是 `ready` 时平台还没读到图位配置，暂时不按图位查。
- 视频封面固定 992×558。
