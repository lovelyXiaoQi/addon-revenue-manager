import type { ActivityDiscount, BaseDLC, BaseWork, SubmissionDiscount, SubmissionForm, SubmissionFormOptions, SubmissionPCOptions } from '@/types/submissions'

import { startOfDay } from '../lib/bjtime.ts'

/*
 * 示例数据：资料表单的选项和网易现状里的东西，照真机的形状（2026-12-09 的脱敏报告 neprobe-works-20261209-114006 第二、三、
 * 四、六节；网易给所有开发者的公开配置）。都写成函数，不在模块顶层调用（生产构建里连同示例数据一起删掉）。
 * 示例里网易的图、视频不用网易的地址（示例模式不向外发请求），用本机画的示意图。
 */

/** 手机版 add-ons 的选项（三样配置都读到了）。真机：次类别 8 项里 2 项仅 VIP（不给），模组类别 9 项，两组推荐标签，上限 3。 */
export function sampleFormOptions(fetchedAt: number): Omit<SubmissionFormOptions, 'supported' | 'discount'> {
  // 定价档位：原数组的下标就是 price_rank（不是按价格排的），给前端时按价格排
  const ranks: [price: number, canDiscount: boolean, minDiscount: number, minDiamond: number][] = [
    [300, false, 100, 300],
    [600, true, 60, 360],
    [1000, true, 60, 600],
    [2000, true, 60, 1200],
    [5000, true, 60, 3000],
    [10000, true, 60, 6000],
    [20000, true, 60, 12000],
    [1300, true, 60, 780],
    [1600, true, 60, 960],
    [3000, true, 60, 1800],
    [4000, true, 60, 2400],
  ]
  return {
    status: 'ready',
    fetched_at: fetchedAt,
    sub_types: [
      { id: 6, title: '玩法拓展' },
      { id: 7, title: '原创道具' },
      { id: 8, title: '生物改造' },
      { id: 9, title: '其他功能' },
      { id: 22, title: '一键生成' },
      { id: 24, title: 'YSM/CSM' },
    ],
    mod_second_types: [
      { id: 201, title: '武器装备' },
      { id: 208, title: '大型玩法' },
      { id: 202, title: '物品道具' },
      { id: 203, title: '更多生物' },
      { id: 205, title: '辅助工具' },
      { id: 206, title: '建筑与家具' },
      { id: 207, title: '视觉美化' },
      { id: 204, title: '方块与群系' },
      { id: 209, title: '服主管理工具' },
    ],
    mod_versions: [
      ...Array.from({ length: 19 }, (_, i) => `1.${i + 7}`),
      ...Array.from({ length: 13 }, (_, i) => `2.${i}`),
      ...Array.from({ length: 11 }, (_, i) => `3.${i}`),
    ],
    label_groups: [
      {
        group: 1,
        title: '玩法',
        items: [
          { id: 102, title: '解谜' },
          { id: 101, title: '生存' },
          { id: 103, title: '战斗' },
          { id: 104, title: '射击' },
          { id: 105, title: '拟真' },
          { id: 106, title: '建造' },
          { id: 107, title: '红石' },
          { id: 108, title: '扮演' },
        ],
      },
      {
        group: 2,
        title: '主题',
        items: [
          { id: 201, title: '古代' },
          { id: 202, title: '现代' },
          { id: 203, title: '科幻' },
          { id: 204, title: '奇幻' },
          { id: 205, title: '仙侠' },
          { id: 206, title: '惊悚' },
          { id: 207, title: '搞怪' },
          { id: 208, title: '流行' },
          { id: 209, title: '原生' },
        ],
      },
    ],
    label_limit: 3,
    tag_limit: 3,
    tags: [
      '雾中人', '烦人的村民', '连锁', '动作优化', '惊变100天', '惊变', '动作', '空岛', '幸运方块', '空岛生存', '光影', '幸运', '拔刀剑', '小地图',
      '皮肤', '灵魂出窍', '随机', '武器', '魂者', '生存', '贝爷', '随机空岛生存', '魂者生存', '恐怖', '移动', '生物', '无尽贪婪', '冰火', '背包',
      '方块', '创意', '修仙', '移动光源', '灵魂', '拆解台', '矿物', '贝爷生存', '建筑', '重生', '冰火传说', '红石', '矿石', '地图', '机甲', '装备',
      '泰坦', '超级矿石', '物品', '机械', '齿轮', '工业', '家具',
    ],
    price_types: [
      { id: 'diamond', title: '钻石' },
      { id: 'free', title: '免费' },
    ],
    price_ranks: ranks
      .map(([price, can, minDiscount, minDiamond], rank) => ({ rank, price, can_use_discount: can, min_discount: minDiscount, min_diamond: minDiamond }))
      .toSorted((a, b) => a.price - b.price),
  }
}

/**
 * 同步生成电脑版这一块（电脑版一侧的配置读到了）：次类别取 sub_type.pc["3"]、标签取 tag.comp（86 个）、图位取 channel.comp
 * （12 个，照真机：7、9、10、11、12、14、29 推定必填，1001–1005 可选）。can_enable、locked_on 由调用方按提交算。
 */
export function samplePcOptions(): Omit<SubmissionPCOptions, 'can_enable' | 'locked_on' | 'disabled_reason'> {
  const tags = [
    '科技', '魔法', '冒险', '生存', '建筑', '装饰', '家具', '交通', '农业', '美食', '红石', '自动化', '工业', '能源', '矿物', '武器', '装备',
    '防具', '工具', '坐骑', '宠物', '生物', '怪物', '首领', '副本', '任务', '剧情', '解谜', '跑酷', '竞技', 'PVP', '小游戏', '多人', '合作',
    '经济', '商店', '货币', '角色扮演', '职业', '技能', '法术', '召唤', '炼金', '附魔', '酿造', '烹饪', '钓鱼', '种植', '养殖', '采集', '探索',
    '地牢', '遗迹', '维度', '天空', '海洋', '沙漠', '雪地', '森林', '洞穴', '地形', '生物群系', '天气', '昼夜', '光影', '材质', '界面', '小地图',
    '背包', '储存', '物流', '传送', '载具', '飞行', '枪械', '军事', '现代', '古风', '仙侠', '奇幻', '科幻', '末日', '恐怖', '可爱', '像素', '国风',
  ]
  const slot = pcSlot
  return {
    status: 'ready',
    pri_type: 3,
    sub_types: [
      { id: 301, title: '玩法' },
      { id: 302, title: '工具' },
      { id: 303, title: '装饰' },
      { id: 304, title: '生物' },
      { id: 305, title: '武器装备' },
      { id: 306, title: '其他' },
    ],
    tags: tags.map((title, i) => ({ id: 401 + i, title })),
    tag_limit: 3,
    tag_limit_inferred: true,
    brief_limit: 200,
    name_limit: 60,
    slots: [
      slot(7, '好友动态', 160, 90),
      slot(9, '首页-轮播图', 1082, 300),
      slot(10, '首页-排行榜', 96, 54),
      slot(11, '好友推荐/分类/搜索封面', 140, 160),
      slot(12, '首页-近期推荐', 140, 160),
      slot(14, '详情页-轮播图', 400, 225),
      slot(29, '咨询首页-推荐组件', 240, 135),
      ...[1, 2, 3, 4, 5].map((n) => slot(1000 + n, `轮播图${n}`, 400, 225)),
    ],
  }
}

/** 电脑版的一个图位：轮播图 1001–1005 可选，别的推定必填（同 InferPCRequired）。 */
function pcSlot(id: number, title: string, width: number, height: number) {
  return { id, title, width, height, required: id < 1001 || id > 1005, required_inferred: true }
}

/** 电脑版一侧还没读到时的那一块。 */
export function samplePcPending(): Omit<SubmissionPCOptions, 'can_enable' | 'locked_on' | 'disabled_reason'> {
  return { status: 'pending', pri_type: 3, sub_types: [], tags: [], tag_limit: 3, tag_limit_inferred: true, brief_limit: 200, name_limit: 60, slots: [] }
}

/** 一段折扣（北京日期的起止，discount 是原价的百分数）。 */
export function sampleDiscount(from: string, to: string, discount: number): SubmissionDiscount {
  return { begin_at: startOfDay(from), end_at: startOfDay(to) + 86_399, discount, vip_discount: discount }
}

/** 一件作品在网易上的现状（示例）：资料和对照用的几样。images 的地址由调用方换成本机的示意图。 */
export type SampleBaseShape = {
  form: SubmissionForm
  /** 平台活动的折扣（只读，不在资料里）。 */
  activity_discounts?: ActivityDiscount[]
  slots: number[]
  video: { size: number } | null
  packages: { name: string; size: number; md5: string }[]
  item_version: string
  item_status: string
  apply_review_time: string
  /** 网易上现有的电脑版图（version 为 0 的是旧图位）；没同步的没有。 */
  pc_images?: { slot: number; version: number }[]
  /** 同步出来的电脑版那件的作品 ID。 */
  pc_item_id?: string
  /** 网易说能不能同步（详情里有时才有）。 */
  can_sync_pc?: boolean
  /** 主包 / 副包（详情的 dlc_info）；前置组件（prerequisite_items）。资料里的 dlc_type、dlc_master、prerequisite_item_ids 跟着写。 */
  dlc?: BaseDLC | null
  prerequisites?: BaseWork[]
}

// 现状里提到的作品（主包、副包、前置组件）。齿轮工坊、像素画框、田园厨房、迷你农场、核心前置库是组件表里的；节日相框包、旧版红石
// 前置不在（网易上有，平台的作品列表里没有或已下架：名字只能从现状里取）
const W = {
  gear: { item_id: '4620358102664791375', item_name: '齿轮工坊' },
  pixel: { item_id: '4620993018475629104', item_name: '像素画框' },
  festival: { item_id: '4620993018475630217', item_name: '节日相框包' },
  kitchen: { item_id: '4620192837465019284', item_name: '田园厨房' },
  farm: { item_id: '4620640293817465532', item_name: '迷你农场' },
  core: { item_id: '4620117392846501938', item_name: '核心前置库' },
  redstone: { item_id: '4620117392846500413', item_name: '旧版红石前置' },
} as const satisfies Record<string, BaseWork>

const noDLC = (): BaseDLC => ({ type: 'off', switch: false, master: null, slaves: [], online_dlc_id: '' })

/** 已同步的电脑版图：现行配置里的几个必填图位、一张轮播图，另有一个旧图位（version 为 0）。 */
const SYNCED_PC_IMAGES = [7, 9, 10, 11, 12, 14, 29, 1001].map((slot) => ({ slot, version: 1 }))

/** 齿轮工坊（在架，钻石 300、档位 0）的现状。 */
export function gearBase(): SampleBaseShape {
  return {
    form: {
      item_name: '齿轮工坊',
      info: '<p><strong>齿轮工坊</strong>是一套青铜重工组件：齿轮、传动轴和传送带。</p><p>多人模式下齿轮箱<u>偶尔不同步</u>。</p>',
      pri_type: 2,
      sub_type: 6,
      mod_second_type: 202,
      mod_version: '2.7',
      label_type_list: [106, 209],
      tags: [
        { name: '机械', source: 1 },
        { name: '齿轮', source: 1 },
        { name: '工业', source: 1 },
      ],
      price_type: 'diamond',
      price: 300,
      price_rank: 0,
      is_original: true,
      sync_pc: true,
      pc_item_name: '齿轮工坊',
      pc_sub_type: 301,
      pc_tags: [413, 412, 401],
      pc_brief: '齿轮、传动轴和传送带，搭一条自动化产线。',
      pc_info: '<p>齿轮工坊电脑版：齿轮、传动轴和传送带。</p><p>多人模式下齿轮箱<u>偶尔不同步</u>。</p>',
      dlc_type: 'slave',
      dlc_master: W.pixel.item_id,
      prerequisite_item_ids: [W.core.item_id],
    },
    dlc: { type: 'slave', switch: true, master: { ...W.pixel }, slaves: [{ ...W.gear }, { ...W.festival }], online_dlc_id: W.pixel.item_id },
    prerequisites: [{ ...W.core }],
    slots: [3, 5, 6, 1001, 1002, 1003],
    pc_images: [...SYNCED_PC_IMAGES, { slot: 8, version: 0 }],
    pc_item_id: '4620501928374659871',
    can_sync_pc: true,
    video: { size: 29_270_410 },
    packages: [{ name: 'gear-workshop-1.3.2.zip', size: 384_517, md5: '9f0c2a7e91b44d0a8f612c1d4b7e9a10' }],
    item_version: '1.3',
    item_status: 'online',
    apply_review_time: '2026-11-20T15:02:11.204000+08:00',
  }
}

/** 旅行背包（审核未通过）的现状。 */
export function travelBase(): SampleBaseShape {
  return {
    form: {
      item_name: '旅行背包',
      info: '<p>背包扩容到 45 格，新增登山绳。</p>',
      pri_type: 2,
      sub_type: 7,
      mod_second_type: 202,
      mod_version: '3.9',
      label_type_list: [101, 209],
      tags: [],
      price_type: 'diamond',
      price: 300,
      price_rank: 0,
      is_original: true,
      sync_pc: false,
      dlc_type: 'master',
      prerequisite_item_ids: [],
    },
    dlc: { type: 'master', switch: true, master: null, slaves: [{ ...W.kitchen }, { ...W.farm }], online_dlc_id: '' },
    prerequisites: [],
    slots: [3, 5, 6, 1001, 1002],
    can_sync_pc: false,
    video: null,
    packages: [{ name: 'travel-pack-2.0.zip', size: 3_981_002, md5: '0b9e4d2173aa4c5eb1f29d8e7c6a5b40' }],
    item_version: '2.0',
    item_status: 'reject',
    apply_review_time: '2026-12-01T10:12:40.554000+08:00',
  }
}

/** 核心前置库（免费）的现状。 */
export function coreBase(): SampleBaseShape {
  return {
    form: {
      item_name: '核心前置库',
      info: '<p>其他组件依赖的前置库，<strong>免费</strong>。</p><p>放在行为包列表的最上面。</p>',
      pri_type: 2,
      sub_type: 9,
      mod_second_type: 205,
      mod_version: '3.2',
      label_type_list: [106, 209],
      tags: [{ name: '前置', source: 0 }],
      price_type: 'free',
      price: 0,
      price_rank: -4,
      is_original: true,
      dlc_type: 'off',
      prerequisite_item_ids: [],
    },
    dlc: noDLC(),
    prerequisites: [],
    slots: [3, 5, 6],
    video: null,
    packages: [{ name: 'core-lib-3.2.0.zip', size: 120_448, md5: 'c0de0000111122223333444455556666' }],
    item_version: '3.2',
    item_status: 'online',
    apply_review_time: '2026-10-02T09:30:00.000000+08:00',
  }
}

/** 像素画框（在架，钻石 600、档位 1；两段折扣：七折 11-20～11-30（已经结束）、六折 12-20～12-31；平台活动八折 12-24～12-26）的现状。 */
export function pixelBase(): SampleBaseShape {
  return {
    form: {
      item_name: '像素画框',
      info: '<p>可以挂任意贴图的像素画框，三种边框。</p>',
      pri_type: 2,
      sub_type: 6,
      mod_second_type: 202,
      mod_version: '3.5',
      label_type_list: [106, 208],
      tags: [{ name: '家具', source: 1 }],
      price_type: 'diamond',
      price: 600,
      price_rank: 1,
      discount: [sampleDiscount('2026-11-20', '2026-11-30', 70), sampleDiscount('2026-12-20', '2026-12-31', 60)],
      is_original: true,
      dlc_type: 'master',
      prerequisite_item_ids: [],
    },
    dlc: { type: 'master', switch: true, master: null, slaves: [{ ...W.gear }, { ...W.festival }], online_dlc_id: '' },
    prerequisites: [],
    activity_discounts: [{ ...sampleDiscount('2026-12-24', '2026-12-26', 80), is_activity_discount: 1 }],
    slots: [3, 5, 6],
    video: { size: 8_204_771 },
    packages: [{ name: 'pixel-frame-1.1.zip', size: 640_212, md5: '5e1f00a9c3b84d27aa10c4e1b2f3d4a5' }],
    item_version: '1.1',
    item_status: 'online',
    apply_review_time: '2026-11-28T11:20:00.000000+08:00',
  }
}

/**
 * 星空观测台（在架，免费；已同步生成电脑版）的现状：电脑版有 4 个标签（超过平台定的 3 个——预填进来、不改不挡），网易上
 * 现有的电脑版图里有一个旧图位 13（version 为 0）。
 */
export function starBase(): SampleBaseShape {
  return {
    form: {
      item_name: '星空观测台',
      info: '<p>可以转动的天文望远镜和星图。</p><p>夜里对准星座会显示名字。</p>',
      pri_type: 2,
      sub_type: 9,
      mod_second_type: 206,
      mod_version: '3.6',
      label_type_list: [106, 204],
      tags: [{ name: '建筑', source: 1 }],
      price_type: 'free',
      price: 0,
      price_rank: -4,
      is_original: true,
      sync_pc: true,
      pc_item_name: '星空观测台',
      pc_sub_type: 303,
      pc_tags: [406, 455, 465, 481],
      pc_brief: '天文望远镜和星图。\n夜里对准星座会显示名字。',
      pc_info: '<p>星空观测台电脑版：望远镜、星图和观测台方块。</p>',
      dlc_type: 'off',
      prerequisite_item_ids: [W.redstone.item_id],
    },
    dlc: noDLC(),
    prerequisites: [{ ...W.redstone }],
    slots: [3, 5, 6],
    pc_images: [...SYNCED_PC_IMAGES, { slot: 13, version: 0 }],
    pc_item_id: '4620501928374651204',
    can_sync_pc: true,
    video: null,
    packages: [{ name: 'star-gazer-1.2.zip', size: 512_330, md5: '7a1b2c3d4e5f60718293a4b5c6d7e8f9' }],
    item_version: '1.2',
    item_status: 'online',
    apply_review_time: '2026-11-25T16:08:00.000000+08:00',
  }
}

/** 星辉矿业（在架，钻石 600、档位 1）的现状。 */
export function mineBase(): SampleBaseShape {
  return {
    form: {
      item_name: '星辉矿业',
      info: '<p>十二种新矿石和配套的冶炼炉。</p>',
      pri_type: 2,
      sub_type: 6,
      mod_second_type: 204,
      mod_version: '3.5',
      label_type_list: [101, 203],
      tags: [
        { name: '矿石', source: 1 },
        { name: '超级矿石', source: 1 },
      ],
      price_type: 'diamond',
      price: 600,
      price_rank: 1,
      is_original: true,
    },
    slots: [3, 5, 6, 1001],
    video: { size: 12_400_112 },
    packages: [{ name: 'star-mining-2.2.zip', size: 2_018_440, md5: 'ab12cd34ef5600112233445566778899' }],
    item_version: '2.2',
    item_status: 'online',
    apply_review_time: '2026-11-02T20:41:09.000000+08:00',
  }
}

/** 田园厨房（在架，钻石 300）的现状：审批时的快照。latest 是之后网易那边又变了的（模组标签、modAPI 版本）。 */
export function kitchenBase(): SampleBaseShape {
  return {
    form: {
      item_name: '田园厨房',
      info: '<p>十二道田园菜谱和一套厨具。</p>',
      pri_type: 2,
      sub_type: 6,
      mod_second_type: 202,
      mod_version: '3.5',
      label_type_list: [101, 209],
      tags: [
        { name: '美食', source: 1 },
        { name: '生存', source: 1 },
      ],
      price_type: 'diamond',
      price: 300,
      price_rank: 0,
      is_original: true,
      dlc_type: 'off',
      prerequisite_item_ids: [],
    },
    dlc: noDLC(),
    prerequisites: [],
    slots: [3, 5, 6, 1001],
    video: null,
    packages: [{ name: 'farm-kitchen-1.2.zip', size: 1_204_331, md5: '3c4d5e6f708192a3b4c5d6e7f8091a2b' }],
    item_version: '1.2',
    item_status: 'online',
    apply_review_time: '2026-11-18T14:20:00.000000+08:00',
  }
}

/** 田园厨房审批之后网易那边的最新详情（资料的写法）：有人在网页上加了一个模组标签、改了 modAPI 版本。 */
export function kitchenLatest(): SubmissionForm {
  return { ...kitchenBase().form, mod_version: '3.6', tags: [...(kitchenBase().form.tags ?? []), { name: '种田', source: 1 }] }
}

/** 迷你农场（在架，钻石 300）的现状。 */
export function farmBase(): SampleBaseShape {
  return {
    ...kitchenBase(),
    form: { ...kitchenBase().form, item_name: '迷你农场', info: '<p>小型自动农场和动物圈。</p>', tags: [{ name: '农场', source: 1 }] },
    packages: [{ name: 'mini-farm-1.2.zip', size: 2_330_120, md5: '9a8b7c6d5e4f30211203f4e5d6c7b8a9' }],
    item_version: '1.2',
  }
}

/** 方块家具（在架，钻石 350）的现状。 */
export function furnitureBase(): SampleBaseShape {
  return {
    ...mineBase(),
    form: { ...mineBase().form, item_name: '方块家具', info: '<p>二十件方块风格家具。</p>', tags: [{ name: '家具', source: 1 }], price: 350 },
    packages: [{ name: 'block-furniture-2.0.zip', size: 3_120_004, md5: 'e1d2c3b4a5968778695a4b3c2d1e0f9a' }],
    item_version: '2.0',
  }
}
