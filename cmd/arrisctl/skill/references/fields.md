# 资料的键（set_fields 的 fields）

| 键 | 说明 | 写法 / 限制 |
|---|---|---|
| item_name | 作品名 | 1–60 个字，不能有控制字符 |
| info | 详情 | 写 `@简介.md`（加 `dir`）从素材目录读 Markdown 转成 HTML；平台只留 p、span、img、br、strong、em、u |
| update_summary | 更新纪要（更新类必填） | ≤ 200 字，**不能有任何空白字符** |
| sub_type | 次类别 | 编号，取 form_options 的 categories |
| mod_second_type | 模组类别 | 编号 |
| mod_version | modAPI 版本 | 文字，如 `2.7` |
| label_type_list | 推荐标签 | 编号数组，如 `[106,209]`；玩法、主题各至少 1 个，合计不超过 label_limit |
| tags | 模组标签 | `[{"name":"生存"}]`；可选；最多 tag_limit 个（form_options 的 `part: "tags"` 里有，网易的配置现在是 3：多了网易不报错、只留其中几个，所以提交审批、发送前都挡）。**问用户时就只取 tag_limit 个**；超了 set_fields 的 `warnings` 会提示；不能重名 |
| price | 定价 | `free`，或 `diamond:<档位>`（档位见 form_options 的 prices；价格由档位定） |
| discount | 限时折扣 | 见 discount.md；只有钻石、能打折的档位可以设 |
| is_original | 是否原创 | `true` / `false`；非原创要传授权证明（没传时 blocker `proof`；平台发给网易的是它的地址） |
| dlc_type | 主包 / 副包 | `off`（不设，没有这个键也是）/ `slave`（副包）；`master` 只从网易现状预填、不能在这里设；只对手机版 add-ons。设成副包**平台只记下来**：作品建成时不带主包，建成后由有权限的人在网页上挂到主包 |
| dlc_master | 主包 | 副包指向的主包的作品编号，取 form_options 的 `dlc_masters`（同账号在架的）；不能是自己；**主包必须已上架**（网易对没上架的主包回"关联主包未上架"） |
| prerequisite_item_ids | 前置组件 | 作品编号，几个用逗号分开（或 JSON 数组）；最多 1 个；取 form_options 的 `prerequisites` |
| sync_pc | 同步生成电脑版 | `true` / `false`；只对手机版 add-ons（别的提交里按不认识的键）；更新里网易上已同步的：不写 = 开着，写 `false` 是 pc_locked |
| pc_item_name | 电脑版名称 | 1–60 个字（网易的上限没核实） |
| pc_sub_type | 电脑版次类别 | 编号，取 form_options 的 pc（功能组件下的次类别） |
| pc_tags | 电脑版标签 | 编号数组，如 `[88,110]`；1–3 个（上限没核实） |
| pc_brief | 电脑版简介 | 写 `@简介-电脑版.txt`（加 `dir`）按纯文本读；1–200 字（上限没核实），只许换行（`\r\n` 会换成 `\n`） |
| pc_info | 电脑版介绍 | 写 `@介绍-电脑版.md`（加 `dir`）；HTML 同详情的过滤规则 |

- 值写 `null` 是删掉这个键。更新类的提交里没有的键是"照网易上的"。
- 更新里不能改主类别、定价（改价另有途径，不在这里）。
- sync_pc 不是 true 时，pc_* 留着也不查、不挡提交审批。更新已同步的作品，pc_* 和网易上一样的不查。
- 名称、简介、更新纪要不能有双向文字格式符（U+202A–202E、U+2066–2069）。
