# blockers 代号

`check_submission` 的 `blockers` 是还差的代号，`blocker_details` 是每个代号的一句话（和提交审批失败时平台的说明是同一份文字）。

| 代号 | 意思 | 怎么办 |
|---|---|---|
| item_name | 没有作品名 | 问用户，set_fields item_name |
| info | 详情没有可见文字 | 问用户或用简介.md |
| package | 新建作品没有资源包 | 让用户放资源包，upload_files |
| video | 钻石定价的新作品要视频和封面（只传一个也不行） | 让用户放视频和封面 |
| proof | 非原创要授权证明 | 让用户放授权证明 |
| required_images | 必填图位还没有图 | 告诉用户缺哪几个图位、多大 |
| image_slots | 宣传图和图位对不上 | 换尺寸对的图，remove_file 删掉错的 |
| base_unread | 平台还没读到网易上的现状（更新类） | 等一会儿，或 refresh_base |
| pri_type_locked | 更新里改了主类别 | 去掉这个改动 |
| sub_type / mod_second_type / mod_version | 没选或不在选项里 | 问用户，按 form_options 选 |
| labels | 推荐标签不对 | 按 blocker_details 改 |
| tags | 模组标签重名，或超过 tag_limit 个（现在是 3） | 去掉重名的；超了问用户留哪几个 |
| price | 定价没选或不对 | 问用户 |
| discount | 折扣不对 | 按 blocker_details 改，见 discount.md |
| price_locked | 更新里改了定价 | 去掉这个改动 |
| no_change | 更新没有任何改动 | 至少写更新纪要或改点东西 |
| file_missing | 有文件丢了 | remove_file 删掉，重新传 |
| dlc_type | 设成了主包，或者网易上是主包、这次改成了别的（主包那一侧这一版不在这里改） | dlc_type 改回原来的（或写 null 删掉，照网易上的） |
| dlc_master | 副包没指明主包、主包是自己、不在可选的主包里 | 问用户主包是哪件，按 form_options 的 dlc_masters 填（主包要已上架；建成后由有权限的人挂） |
| prerequisite_item_ids | 前置组件超过上限、是自己、不在可选的前置里 | 问用户前置是哪件，按 form_options 的 prerequisites 填 |
| pc_locked | 网易上已经同步，更新里写了 sync_pc false | sync_pc 改回 true（或写 null 删掉，照网易上的） |
| pc_config | 平台还没读到电脑版的表单配置 | 先不开同步，或者等一会儿再查 |
| pc_not_allowed | 网易说这件作品不能同步 | sync_pc 改成 false |
| pc_item_name / pc_sub_type / pc_tags / pc_brief / pc_info | 电脑版这一组没填或不对（更新已同步的只查改过的） | 问用户，按 form_options 的 pc 选；不想改的写 null，照网易上的 |
| pc_required_images | 必填的电脑版图位还没有图 | 告诉用户缺哪几个电脑版图位、多大 |
| pc_image_slots | 电脑版宣传图和电脑版图位对不上 | 换尺寸对的图，remove_file 删掉错的 |

批准之后的发往网易有自己的一套挡与失败（如"这个资源包已经建成过作品"——同一个资源包不能建两件作品），都在网页上由发送的人
处理；`check_submission` 的 `send_summary` 会写原因，照着转述给用户即可，见 SKILL.md 的"提交审批之后"。
