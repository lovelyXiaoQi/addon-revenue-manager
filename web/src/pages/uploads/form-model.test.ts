import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { SubmissionForm, SubmissionFormOptions, SubmissionNeteaseBase } from '@/types/submissions'

import {
  baseImageSet,
  comparable,
  discountDays,
  checkDiscounts,
  discountBad,
  discountRank,
  discountSpan,
  discountText,
  discountedPrice,
  discountsOf,
  effectiveForm,
  fieldOfCode,
  formDiffs,
  isNeteaseMediaUrl,
  labelState,
  newDiscount,
  neteaseTime,
  optionsMode,
  priceProblem,
  priceText,
  rankLabel,
  rebaseEdits,
  refreshWait,
  tagProblem,
  tagSuggestions,
  truncatedText,
  valueText,
  zheText,
} from './form-model.ts'

/** 真机形状的选项（节选）：次类别、模组类别各几项，两组推荐标签、上限 3，三个档位（rank 是原数组的下标）。 */
const options: SubmissionFormOptions = {
  status: 'ready',
  fetched_at: 1,
  supported: true,
  sub_types: [
    { id: 6, title: '玩法拓展' },
    { id: 7, title: '原创道具' },
  ],
  mod_second_types: [
    { id: 201, title: '武器装备' },
    { id: 202, title: '物品道具' },
  ],
  mod_versions: ['2.7', '3.9'],
  label_groups: [
    {
      group: 1,
      title: '玩法',
      items: [
        { id: 101, title: '生存' },
        { id: 106, title: '建造' },
      ],
    },
    {
      group: 2,
      title: '主题',
      items: [
        { id: 203, title: '科幻' },
        { id: 209, title: '原生' },
      ],
    },
  ],
  label_limit: 3,
  tag_limit: 3,
  tags: ['机械', '齿轮', '工业', '生存'],
  price_types: [
    { id: 'diamond', title: '钻石' },
    { id: 'free', title: '免费' },
  ],
  price_ranks: [
    { rank: 0, price: 300, min_diamond: 300, can_use_discount: false, min_discount: 100 },
    { rank: 1, price: 600, min_diamond: 360, can_use_discount: true, min_discount: 60 },
    { rank: 7, price: 1300, min_diamond: 780, can_use_discount: true, min_discount: 60 },
  ],
  discount: { max: 99, max_segments: 10, utc_offset: 28_800, today_begin_at: 0 },
}

const IMG = 'https://x19.fp.ps.netease.com/file/abc123?fop=imageView/2'

const baseOf = (form: SubmissionForm | null): SubmissionNeteaseBase => ({
  status: 'ready',
  fetched_at: 100,
  refresh_after: 130,
  form,
  images: [],
  video: null,
  packages: [],
  item_version: '1.2',
  item_status: 'online',
  apply_review_time: '2026-12-06T17:10:00.123456+08:00',
})

describe('资料表单：键和值', () => {
  test('400 bad_<键名> 落到对应的框；不认识的不落', () => {
    assert.equal(fieldOfCode('bad_sub_type'), 'sub_type')
    assert.equal(fieldOfCode('bad_label_type_list'), 'label_type_list')
    assert.equal(fieldOfCode('bad_item_name'), 'item_name')
    assert.equal(fieldOfCode('bad_form'), null)
    assert.equal(fieldOfCode('revision_conflict'), null)
  })

  test('比较「改没改」：模组标签只比名字（source 由服务端定），作品名去掉首尾空白，没有的键是空串', () => {
    assert.equal(comparable('tags', [{ name: '机械', source: 1 }]), comparable('tags', [{ name: '机械' }]))
    assert.notEqual(comparable('tags', [{ name: '机械' }, { name: '齿轮' }]), comparable('tags', [{ name: '齿轮' }, { name: '机械' }]))
    assert.equal(comparable('item_name', ' 齿轮 '), '齿轮')
    assert.equal(comparable('sub_type', undefined), '')
    assert.equal(comparable('label_type_list', [106, 209]), '[106,209]')
    // 正文：只认这份提交现状里有的网易图片地址
    assert.equal(comparable('info', `<p>一<img src="${IMG}"></p>`, new Set([IMG])), `<p>一<img src="${IMG}"></p>`)
    assert.equal(comparable('info', `<p>一<img src="${IMG}"></p>`), '<p>一</p>')
  })

  test('写成字：编号换成名字、定价、是否原创', () => {
    const form: SubmissionForm = { sub_type: 6, mod_second_type: 999, label_type_list: [106, 209], tags: [{ name: '机械' }, { name: '齿轮' }], price_type: 'diamond', price: 300, price_rank: 0, is_original: false }
    assert.equal(valueText('sub_type', form, options), '玩法拓展')
    assert.equal(valueText('mod_second_type', form, options), '#999')
    assert.equal(valueText('label_type_list', form, options), '建造、原生')
    assert.equal(valueText('tags', form, options), '机械、齿轮')
    assert.equal(valueText('price', form, options), '钻石 300 · 档位 0')
    assert.equal(valueText('is_original', form, options), '否')
    assert.equal(priceText({ price_type: 'free', price: 0 }), '免费')
    assert.equal(priceText({}), '')
    const [first, second] = options.price_ranks
    assert.ok(first && second)
    assert.equal(rankLabel(second), '600 钻石（折后不低于 360）')
    assert.equal(rankLabel(first), '300 钻石')
  })

  test('配置没读到、不支持的类别：那几项画成状态或一句话', () => {
    assert.equal(optionsMode({ options }), 'ready')
    assert.equal(optionsMode({ options: { ...options, supported: false } }), 'unsupported')
    assert.equal(optionsMode({ options: { ...options, status: 'failed' } }), 'failed')
    assert.equal(optionsMode({ options: { ...options, status: 'pending', supported: false } }), 'unsupported')
  })
})

describe('资料表单：推荐标签、模组标签、定价的规则（同服务端 rules.go）', () => {
  test('推荐标签：各组至少 1 个、合计不超过上限；选满了置灰；不认识的、重复的写出来', () => {
    assert.deepEqual(labelState(options, [106]).problems, ['主题至少选 1 个'])
    assert.deepEqual(labelState(options, [106, 209]).problems, [])
    assert.equal(labelState(options, [106, 209, 101]).full, true)
    assert.equal(labelState(options, [106, 209]).full, false)
    assert.deepEqual(labelState(options, [106, 209, 101, 203]).problems, ['合计最多 3 个'])
    assert.deepEqual(labelState(options, [106, 106, 555]).problems, ['555 不在可选的里面', '有重复', '主题至少选 1 个'])
    // 只有玩法、主题两组必选：别的组没选不算
    const extra = { ...options, label_groups: [...options.label_groups, { group: 3, title: '其他', items: [{ id: 301, title: 'x' }] }] }
    assert.deepEqual(labelState(extra, [106, 209]).problems, [])
  })

  test('模组标签：1–20 个字、没有空白、不重名、最多 tag_limit 个（没给时 20）', () => {
    assert.equal(tagProblem('机械', []), null)
    assert.equal(tagProblem('', []), '标签不能是空的')
    assert.equal(tagProblem('两 个', []), '标签里不能有空白')
    assert.equal(tagProblem('一二三四五六七八九十一二三四五六七八九十一', []), '标签最多 20 个字')
    assert.equal(tagProblem('机械', [{ name: '机械' }]), '已经有这个标签')
    assert.equal(tagProblem('新的', Array.from({ length: 20 }, (_, i) => ({ name: `t${i}` }))), '模组标签最多 20 个')
    assert.equal(tagProblem('新的', [{ name: 'a' }, { name: 'b' }], 3), null)
    assert.equal(tagProblem('新的', [{ name: 'a' }, { name: 'b' }, { name: 'c' }], 3), '模组标签最多 3 个')
    assert.deepEqual(tagSuggestions(options.tags, '械', []), ['机械'])
    assert.deepEqual(tagSuggestions(options.tags, '', [{ name: '机械' }], 2), ['齿轮', '工业'])
  })

  test('定价（新建）：没选、免费不是 0、钻石没选档位、价格和档位对不上', () => {
    assert.equal(priceProblem({}, options), '没选定价方式')
    assert.equal(priceProblem({ price_type: 'free', price: 0 }, options), '')
    assert.equal(priceProblem({ price_type: 'free', price: 300 }, options), '免费的价格要是 0')
    assert.equal(priceProblem({ price_type: 'free', price: 0, price_rank: -4 }, options), '免费的不选档位（去掉 price_rank）')
    assert.equal(priceProblem({ price_type: 'diamond' }, options), '钻石定价要选一个档位')
    assert.equal(priceProblem({ price_type: 'diamond', price_rank: 7, price: 1300 }, options), '')
    assert.equal(priceProblem({ price_type: 'diamond', price_rank: 7, price: 300 }, options), '价格要和档位一致：档位 7 是 1300 钻石')
    assert.equal(priceProblem({ price_type: 'gift' }, options), '定价方式只能是免费或钻石')
  })

})

describe('更新类的提交：现状与对照', () => {
  test('读到现状后合并：真改了的留着，改了又改回去的丢掉（让预填的值显示出来），一处不丢时原样返回', () => {
    const before: SubmissionForm = { item_name: '齿轮工坊' }
    const after: SubmissionForm = { item_name: '齿轮工坊', sub_type: 6, mod_version: '2.7', info: '<p>现状</p>' }
    const edits = { item_name: '齿轮工坊', sub_type: 7, info: '<p>我写的</p>' }
    assert.deepEqual(rebaseEdits(edits, before, after), { sub_type: 7, info: '<p>我写的</p>' })
    // 已经和新的值一样（存过了）也丢
    assert.deepEqual(rebaseEdits({ sub_type: 6 }, before, after), {})
    const untouched = { sub_type: 7 }
    assert.equal(rebaseEdits(untouched, before, after), untouched)
  })

  test('框里显示的资料：更新类的提交里没有的键用现状的值（正文不会空着让人一句话换掉整篇），有的键用资料的', () => {
    const base = baseOf({ item_name: '旧名', info: '<p>网易上的整篇</p>', sub_type: 9 })
    assert.deepEqual(effectiveForm({ kind: 'update', form: { item_name: '新名' }, base }), { item_name: '新名', info: '<p>网易上的整篇</p>', sub_type: 9 })
    assert.deepEqual(effectiveForm({ kind: 'update', form: { item_name: '新名' }, base: baseOf(null) }), { item_name: '新名' })
    assert.deepEqual(effectiveForm({ kind: 'new', form: { pri_type: 2 }, base }), { pri_type: 2 })
  })

  test('对照：资料里没有的键是照网易上的；和现状不同的写出现状和这次；正文给展开', () => {
    const base = baseOf({ item_name: '齿轮工坊', info: '<p>旧</p>', sub_type: 6, label_type_list: [106, 209], tags: [{ name: '机械', source: 1 }], price_type: 'diamond', price: 300, price_rank: 0, is_original: true })
    const form: SubmissionForm = { item_name: '齿轮工坊', info: '<p>新</p>', sub_type: 7, label_type_list: [106, 203], tags: [{ name: '机械' }] }
    const diffs = formDiffs(form, base, options)
    assert.deepEqual(
      diffs.map((d) => [d.key, d.before, d.after, d.long]),
      [
        ['info', '<p>旧</p>', '<p>新</p>', true],
        ['sub_type', '玩法拓展', '原创道具', false],
        ['label_type_list', '建造、原生', '建造、科幻', false],
      ],
    )
    assert.deepEqual(formDiffs(form, baseOf(null), options), [])
    assert.deepEqual(formDiffs(form, undefined, options), [])
    // 定价三个键合成一项
    assert.deepEqual(
      formDiffs({ price_type: 'free', price: 0 }, base, options).map((d) => [d.key, d.before, d.after]),
      [['price', '钻石 300 · 档位 0', '免费']],
    )
  })

  test('现状正文里认的网易图片地址：只认白名单主机上的 https 地址', () => {
    assert.equal(isNeteaseMediaUrl(IMG), true)
    assert.equal(isNeteaseMediaUrl('http://x19.fp.ps.netease.com/a.png'), false)
    assert.equal(isNeteaseMediaUrl('https://x19.fp.ps.netease.com:8443/a.png'), false)
    assert.equal(isNeteaseMediaUrl('https://evil.example/x19.fp.ps.netease.com/a.png'), false)
    assert.equal(isNeteaseMediaUrl('https://user@x19.fp.ps.netease.com/a.png'), false)
    const set = baseImageSet(baseOf({ info: `<p><img src="${IMG.replace('&', '&amp;')}"><img src="https://evil.example/a.png"></p>` }))
    assert.deepEqual([...set], [IMG])
    assert.deepEqual([...baseImageSet(undefined)], [])
  })

  test('网易给的时刻原文、重读还要等几秒', () => {
    assert.equal(neteaseTime('2026-12-06T17:10:00.123456+08:00'), Date.UTC(2026, 11, 6, 9, 10, 0) / 1000)
    assert.equal(neteaseTime(''), null)
    assert.equal(neteaseTime('不是时间'), null)
    assert.equal(refreshWait({ refresh_after: 130 }, 100), 30)
    assert.equal(refreshWait({ refresh_after: 130 }, 200), 0)
    assert.equal(truncatedText(['info', 'tags']), '现状的详情、模组标签过长，已截断')
  })
})

const priced = (discount: unknown, rank = 1, price = 600): SubmissionForm => ({ price_type: 'diamond', price, price_rank: rank, discount }) as SubmissionForm
// 北京时间 2026-12-07 0 点（服务端给的今天）；2026-12-20 0 点 ～ 2026-12-31 23:59:59
const TODAY_BEGIN = 1_796_572_800
const span = { begin_at: 1_797_696_000, end_at: 1_798_732_799, discount: 60 }
const withLimits = { ...options, discount: { max: 99, max_segments: 10, utc_offset: 28_800, today_begin_at: TODAY_BEGIN } }

describe('限时折扣', () => {
  test('写法：几折、起止（北京日期）、折后价向下取整；多段写第一段加「等 N 段」', () => {
    assert.equal(zheText(60), '六折')
    assert.equal(zheText(85), '八五折')
    assert.equal(zheText(99), '九九折')
    assert.equal(zheText(70), '七折')
    assert.equal(discountedPrice(1300, 66), 858)
    assert.equal(discountedPrice(599, 61), 365)
    assert.deepEqual(discountDays(span), { from: '2026-12-20', to: '2026-12-31' })
    assert.deepEqual(discountSpan('2026-12-20', '2026-12-31', 60), span)
    assert.deepEqual(newDiscount('2026-12-07'), discountSpan('2026-12-07', '2026-12-14', 90))
    assert.equal(discountText(span, 600), '六折 12-20～12-31（360）')
    assert.equal(priceText(priced([span])), '钻石 600 · 档位 1 · 六折 12-20～12-31（360）')
    const later = discountSpan('2027-01-05', '2027-01-10', 80)
    assert.equal(priceText(priced([later, span])), '钻石 600 · 档位 1 · 六折 12-20～12-31（360）等 2 段')
    assert.equal(valueText('discount', priced([span]), options), '六折 12-20～12-31（360）')
    // 免费不写折扣
    assert.equal(priceText({ price_type: 'free', price: 0, discount: [span] }), '免费')
  })

  test('能不能打折：钻石、档位 can_use_discount（300 那一档不能）', () => {
    assert.equal(discountRank(priced([], 1), options)?.price, 600)
    assert.equal(discountRank(priced([], 0, 300), options), null)
    assert.equal(discountRank({ price_type: 'free' }, options), null)
  })

  test('问题（同服务端的短话）：贴在出错的那一段上；不能打折的是整块的', () => {
    const c = (list: unknown[], rank = 1, price = 600) => checkDiscounts(discountsOf(list), priced(list, rank, price), withLimits, [], false)
    assert.deepEqual(c([span]), { block: null, segments: [[]] })
    assert.deepEqual(c([]), { block: null, segments: [] })
    assert.equal(c([span], 0, 300).block, '这一档不能打折')
    assert.equal(checkDiscounts(discountsOf([span]), { price_type: 'free' }, withLimits, [], false).block, '免费不能打折')
    assert.deepEqual(c([{ ...span, discount: 55 }]).segments, [['最低 60']])
    assert.deepEqual(c([{ ...span, discount: 100 }]).segments, [['最高 99']])
    assert.deepEqual(c([{ ...span, discount: null }]).segments, [['没填折扣']])
    assert.deepEqual(c([discountSpan('2026-12-01', '2026-12-06', 60)]).segments, [['已经结束']])
    assert.deepEqual(c([discountSpan('2026-12-05', '2026-12-10', 60)]).segments, [['开始早于今天']])
    assert.deepEqual(c([discountSpan('2026-12-31', '2026-12-20', 60)]).segments, [['开始晚于结束']])
    // 两段重叠：两段都标；首尾相接不算
    assert.deepEqual(c([span, discountSpan('2026-12-25', '2027-01-05', 80)]).segments, [['时间重叠'], ['时间重叠']])
    assert.deepEqual(c([span, discountSpan('2027-01-01', '2027-01-05', 80)]).segments, [[], []])
    // 档位的最低价更高时：折后最低
    const strict = { ...withLimits, price_ranks: [{ rank: 1, price: 600, min_diamond: 400, can_use_discount: true, min_discount: 60 }] }
    assert.deepEqual(checkDiscounts(discountsOf([span]), priced([span]), strict, [], false).segments, [['折后最低 400 钻石']])
    assert.equal(discountBad(c([{ ...span, discount: 55 }])), true)
    assert.equal(discountBad(c([span])), false)
  })

  test('更新类：和现状一样的段不查；开始日和现状某段相同的可以在过去；现状两段之间不查重叠', () => {
    const old = discountSpan('2026-11-20', '2026-12-10', 70)
    const was = [old]
    const c = (list: unknown[]) => checkDiscounts(discountsOf(list), priced(list), withLimits, was, true)
    assert.deepEqual(c([old]).segments, [[]])
    // 改了那段的折扣：开始日在过去也行
    assert.deepEqual(c([{ ...old, discount: 75 }]).segments, [[]])
    // 新加一段开始早于今天：要标
    assert.deepEqual(c([old, discountSpan('2026-12-01', '2026-12-30', 80)]).segments, [['时间重叠'], ['开始早于今天', '时间重叠']])
  })

  test('比较：没有和空数组一样；顺序不同算一样；更新里去掉网易上的折扣算改', () => {
    const later = discountSpan('2027-01-05', '2027-01-10', 80)
    assert.equal(comparable('discount', []), comparable('discount', undefined))
    assert.equal(comparable('discount', [later, span]), comparable('discount', [{ ...span, vip_discount: 60 }, later]))
    assert.notEqual(comparable('discount', [span]), comparable('discount', []))
    assert.equal(fieldOfCode('bad_discount'), 'discount')
    const was = baseOf({ price_type: 'diamond', price: 600, price_rank: 1, discount: [span] })
    const diffs = formDiffs({ discount: [] }, was, options)
    assert.deepEqual(
      diffs.map((d) => [d.label, d.before, d.after]),
      [['定价', '钻石 600 · 档位 1 · 六折 12-20～12-31（360）', '钻石 600 · 档位 1']],
    )
  })
})
