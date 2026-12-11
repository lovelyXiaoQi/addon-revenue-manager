import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import {
  DEFAULT_BRAND_NAME,
  brandIconPath,
  brandName,
  brandNameProblem,
  iconFileProblem,
  feishuKeywordNotice,
  iconSizeProblem,
  isDefaultIcon,
  nameErrorField,
  tabTitle,
} from './brand.ts'

describe('团队名称', () => {
  test('没设过、读不到时是「组件管理平台」', () => {
    assert.equal(DEFAULT_BRAND_NAME, '组件管理平台')
    assert.equal(brandName({ name: '' }), '组件管理平台')
    assert.equal(brandName({ name: '  ' }), '组件管理平台')
    assert.equal(brandName(undefined), '组件管理平台')
    assert.equal(brandName({ name: '某某工作室' }), '某某工作室')
  })

  test('浏览器标签：页面 · 名称', () => {
    assert.equal(tabTitle('流水', { name: '某某工作室' }), '流水 · 某某工作室')
    assert.equal(tabTitle('流水', { name: '' }), '流水 · 组件管理平台')
    assert.equal(tabTitle(undefined, { name: '某某工作室' }), '某某工作室')
    assert.equal(tabTitle('', undefined), '组件管理平台')
  })

  test('检查：去掉首尾空白后 1–20 个字，不能有控制字符、格式字符、换行', () => {
    assert.equal(brandNameProblem(''), '请填写团队名称')
    assert.equal(brandNameProblem('   '), '请填写团队名称')
    assert.equal(brandNameProblem('甲'), null)
    assert.equal(brandNameProblem('  甲  '), null)
    assert.equal(brandNameProblem('工'.repeat(20)), null)
    assert.equal(brandNameProblem('工'.repeat(21)), '团队名称最多 20 个字')
    // 按字符数，不按 UTF-16 码元：20 个表情也算 20 个字
    assert.equal(brandNameProblem('🌸'.repeat(20)), null)
    for (const bad of ['甲\n乙', '甲\r乙', '甲\t乙', '甲\u0000乙', '甲\u202e乙', '甲\u200b乙', '甲\u2028乙', '甲\ufeff乙']) {
      assert.equal(brandNameProblem(bad), '团队名称不能含控制字符或换行', JSON.stringify(bad))
    }
  })
})

describe('改团队名称前的提醒', () => {
  test('有启用中的飞书渠道才提醒关键词；停用的、QQ 渠道、看不到渠道都不提醒', () => {
    assert.equal(feishuKeywordNotice([{ type: 'feishu', is_active: true }], '  北斗工作室 '), '飞书群机器人的自定义关键词要改成「北斗工作室」。')
    assert.equal(feishuKeywordNotice([{ type: 'feishu', is_active: false }, { type: 'qq', is_active: true }], '北斗'), null)
    assert.equal(feishuKeywordNotice([], '北斗'), null)
    assert.equal(feishuKeywordNotice(undefined, '北斗'), null)
  })
})

describe('图标', () => {
  test('默认图标：版本是 default，或者 default 开头带一段哈希；上传的不是', () => {
    assert.ok(isDefaultIcon('default'))
    assert.ok(isDefaultIcon('default-1a2b3c4d'))
    assert.ok(!isDefaultIcon('3f2a9c01b7de'))
    assert.ok(!isDefaultIcon(''))
  })

  test('地址带版本', () => {
    assert.equal(brandIconPath('3f2a9c01b7de'), '/api/brand/icon?v=3f2a9c01b7de')
    assert.equal(brandIconPath('default'), '/api/brand/icon?v=default')
  })

  test('文件：PNG 或 JPEG，不超过 1 MB', () => {
    assert.equal(iconFileProblem({ type: 'image/png', size: 1024 }), null)
    assert.equal(iconFileProblem({ type: 'image/jpeg', size: 1024 * 1024 }), null)
    assert.equal(iconFileProblem({ type: 'image/jpeg', size: 1024 * 1024 + 1 }), '图标不能超过 1 MB')
    for (const type of ['image/gif', 'image/svg+xml', 'image/webp', '']) assert.equal(iconFileProblem({ type, size: 10 }), '图标只能是 PNG 或 JPEG', type)
  })

  test('尺寸：宽、高各 32–2048 像素', () => {
    assert.equal(iconSizeProblem(32, 32), null)
    assert.equal(iconSizeProblem(2048, 512), null)
    assert.equal(iconSizeProblem(31, 64), '图标的宽、高要在 32–2048 像素之间')
    assert.equal(iconSizeProblem(64, 2049), '图标的宽、高要在 32–2048 像素之间')
  })

  test('改名称出错：校验错误在名称框，别的在按钮上面（图标请求的错误一律在图标框，不经过这里）', () => {
    assert.equal(nameErrorField(400), 'name')
    assert.equal(nameErrorField(403), null)
    assert.equal(nameErrorField(429), null)
    assert.equal(nameErrorField(0), null)
  })
})
