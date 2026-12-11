# 素材目录的约定（中文名、英文名都认）

```
arris.json                               清单（可选；记账号、平台、作品编号、资料、提交编号；不存令牌）
简介.md | 简介.txt | intro.md | intro.txt   详情（Markdown 或纯文本）
更新纪要.txt | changelog.txt             更新纪要（一行，不能有空白字符）
宣传图/ | images/                        文件名用图位名或编号
详情图/ | detail/                        简介里引用的图
视频/ | video/                           一个 mp4，加一张文件名带"封面"或 cover 的图（992×558）
授权证明.* | proof.*                      非原创时（png / jpg）
宣传图-电脑版/ | images-pc/              同步生成电脑版时的电脑版宣传图：文件名用电脑版图位名或编号，对不上再按尺寸
简介-电脑版.txt | brief-pc.txt           电脑版简介
介绍-电脑版.md | info-pc.md              电脑版介绍（没有时问用户能不能用手机版的简介.md）
*.zip | *.mcaddon | *.mcpack              资源包，只认根目录里的一个；有几个时让用户选（package 参数）
```

- 只认扩展名 zip、mcaddon、mcpack、png、jpg、jpeg、mp4、md、txt、json；以 `.` 开头的文件和目录跳过；只看两层目录。
- 认不出放哪的列为"未归类"，不猜。
- 视频：MP4、H.264、横的 16:9、≤ 90 秒、≤ 50 MB。资源包：能当 zip 打开、≤ 200 MB。
