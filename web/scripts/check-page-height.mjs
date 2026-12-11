#!/usr/bin/env node
/*
 * 页面底下不该有「没有东西了还能滚」的空白：逐页、逐个视口量文档比「看得见的内容」和视口都高出多少，再打开又关掉几种浮层
 * （通知铃铛、命令面板 Ctrl K、下拉选择、菜单、对话框、提示；开始前在总览点一次「立即拉取」）量一次；超出的列出把文档撑高的元素。
 *
 * 外壳的写法：文档（body）自己滚，侧栏 sticky、一屏高；组件页宽屏时左边的列表一栏 sticky、一屏高、列表自己滚。
 * 「看得见的内容」= 没被会裁剪的祖先（overflow 不是 visible 的、在它的包含块链上的）挡住、宽高都不小于 2px 的元素的底边。
 * 超出 = document.documentElement.scrollHeight − max(视口高, 看得见的内容的底边)。正常的长页面超出为 0。
 * 撑高的元素 = 没被裁剪、底边超出那条线的元素（常见的是读屏用的 sr-only：position: absolute，包含块落在会滚的容器外面，
 * 那个容器的 overflow 就裁不到它，它照容器没滚时的位置把文档撑高）。
 *
 * 怎么跑（node --test 里没有浏览器，所以没接进 npm test）：
 *   1. 起示例模式的开发服务器：cd web && npx vite --port 5187
 *   2. 另一个终端：cd web && node scripts/check-page-height.mjs
 *      环境变量：BASE（默认 http://127.0.0.1:5187）、VIEWPORTS（默认 2530x1388,1920x1080,1440x900,1366x768）、
 *      PLAYWRIGHT_MODULE（playwright 包的目录；不给时 import('playwright')，项目本身不带这个依赖）、
 *      CHROMIUM（浏览器可执行文件；不给时用 playwright 自己装的）。
 *   有页面超出时退出码是 1，并打印撑高的元素。
 * 组件页另外把左边的列表复制到 62 项（负责人那里的个数）再量一次：示例数据只有十几个组件，列表不够长时看不出来。
 * 复制出来的项留在页面上，所以接着量的组件详情也带着 62 项的列表。
 *
 * 另外量结算期详情的两张宽表（各账号到账、组件明细）横向放不放得下：滚动宽度不大于可见宽度（WIDE_VIEWPORTS，默认 1440x900、
 * 1280x800）。量两种状态：2026-10（静态：有扣除列、算后流水变了多出两列）和 2026-11 最宽的状态（给账号 3 · PE 录到账、
 * 确认照算，定格了扣除：税费、共有成本、组件成本、分到几列都在）。放不下时同样算一处超出。
 */
import { createRequire } from 'node:module'
import path from 'node:path'

const BASE = process.env.BASE ?? 'http://127.0.0.1:5187'
const VIEWPORTS = (process.env.VIEWPORTS ?? '2530x1388,1920x1080,1440x900,1366x768').split(',').map((v) => v.split('x').map(Number))
const WIDE_VIEWPORTS = (process.env.WIDE_VIEWPORTS ?? '1440x900,1280x800').split(',').map((v) => v.split('x').map(Number))
const WIDE_TABLES = ['各账号到账', '组件明细']
const PAGES = [
  ['总览', '/'],
  ['流水', '/flow'],
  ['组件', '/components'],
  ['组件详情', '/components/1'],
  ['组件详情 · 发布（作品操作）', '/components/1?tab=release'],
  ['组件详情 · 发布（等确认排队）', '/components/11?tab=release'],
  ['组件详情 · 发布（挂到主包后副包少了）', '/components/16?tab=release'],
  ['组件详情 · 发布（挂到主包后主包或副包变了）', '/components/17?tab=release'],
  ['组件详情 · 发布（挂到主包被拒后没读到主包）', '/components/18?tab=release'],
  ['组件详情 · 发布（审核通过：上架被网易拒绝）', '/components/19?tab=release'],
  ['组件详情 · 发布（审核通过：预约排到时已过）', '/components/20?tab=release'],
  ['组件详情 · 发布（未提审：删除时作品名对不上）', '/components/21?tab=release'],
  ['组件详情 · 发布（已预约、取消预约结果不明）', '/components/22?tab=release'],
  ['组件详情 · 发布（作品已在网易删除）', '/components/23?tab=release'],
  ['组件详情 · 发布（取消预约后作品已上架）', '/components/5?tab=release'],
  ['组件详情 · 发布（网易记的预约时刻不一样）', '/components/4?tab=release'],
  ['组件详情 · 发布（挂到主包后只有主包的版本号变了）', '/components/25?tab=release'],
  ['结算期', '/periods'],
  ['结算期详情', '/periods/3'],
  ['结算期详情 · 扣除项算不下去、分成已变', '/periods/2'],
  ['结算期详情 · 当前期（预估）', '/periods/4'],
  ['收益详情', '/periods/income'],
  ['收益详情 · 已出单', '/periods/income?period=2026-10&account=1'],
  ['收益详情 · 扣除（组件成本超过分到的）', '/periods/income?period=2026-10&account=3'],
  ['网易结算单', '/periods/statements'],
  ['打款记录', '/payments'],
  ['年终结算', '/settlement'],
  ['成员', '/members'],
  ['上传', '/uploads'],
  ['提交 · 审批视角', '/uploads/30'],
  ['提交 · 编辑', '/uploads/25'],
  ['提交 · 开了同步生成电脑版', '/uploads/34'],
  ['提交 · 更新、已同步生成电脑版', '/uploads/33'],
  ['提交 · 发送中（待确认）', '/uploads/38'],
  ['提交 · 发送失败（网易拒绝）', '/uploads/41'],
  ['提交 · 结果不明（核对过）', '/uploads/45'],
  ['提交 · 已传到网易（作品操作）', '/uploads/40'],
  ['提交 · 已传到网易（主包未挂）', '/uploads/52'],
  ['提交 · 结果不明（认出之前那次其实建成了）', '/uploads/51'],
  ['提交 · 发送失败（账号有未了结的新建）', '/uploads/50'],
  ['提交 · 草稿（模组标签超了）', '/uploads/55'],
  ['提交 · 发送失败（回执过期）', '/uploads/57'],
  ['提交 · 发送失败（资源包已建成过作品）', '/uploads/43'],
  ['提交 · 结果不明（那一条已认领了作品：只能放弃）', '/uploads/58'],
  ['上传 · 未了结的新建（链过来打开面板）', '/uploads?uncertain=1'],
  ['上传 · 未了结的新建（总览链过来，定位到账号）', '/uploads?uncertain_account=2'],
  ['组件详情 · 发布（总览链过来，定位到那次操作）', '/components/26?tab=release#work-op-23'],
  ['组件详情 · 发布（自测结果不明）', '/components/27?tab=release'],
  ['组件详情 · 发布（自测等确认排队）', '/components/28?tab=release'],
  ['组件详情 · 发布（改价结果不明：读到的定价不是发出去的）', '/components/2?tab=release'],
  ['组件详情 · 发布（改价已生效、改价后状态变了）', '/components/3?tab=release'],
  ['组件详情 · 发布（审核驳回，之前两轮）', '/components/7?tab=release'],
  ['组件详情 · 发布（审核中）', '/components/8?tab=release'],
  ['组件详情 · 发布（平台挂过主包、网页上已摘下）', '/components/29?tab=release'],
  ['网易账号', '/system/accounts'],
  ['拉取计划 · 组件状态', '/system/sync?tab=states'],
  ['拉取计划 · 拉取记录', '/system/sync?tab=runs'],
  ['拉取计划 · 计划', '/system/sync?tab=plan'],
  ['账号', '/system/users'],
  ['角色', '/system/roles'],
  ['审计日志', '/system/audit'],
  ['通知设置 · 渠道', '/system/notify?tab=channels'],
  ['通知设置 · 发送计划', '/system/notify?tab=plan'],
  ['通知设置 · 送达记录', '/system/notify?tab=history'],
  ['个人设置', '/account'],
]

async function loadPlaywright() {
  if (process.env.PLAYWRIGHT_MODULE) return createRequire(path.join(process.env.PLAYWRIGHT_MODULE, 'package.json'))('./index.js')
  return import('playwright')
}

/**
 * 在页面里跑：超出多少、撑高的元素。page.evaluate 只把这个函数的源码送进浏览器，用到的东西都写在函数里面。
 */
function probe() {
  const root = document.documentElement
  const body = document.body
  const vh = window.innerHeight
  // body 和根元素不算：文档就是它们在滚
  const clips = (el) => {
    if (el === body || el === root) return false
    const s = getComputedStyle(el)
    return ['hidden', 'auto', 'scroll', 'clip'].includes(s.overflowY) || s.contain.includes('paint')
  }
  // 沿包含块链往上：absolute 跳到最近的定位祖先，fixed 不撑文档；链上有会裁剪的就被挡住了
  const escapes = (el) => {
    let node = el
    while (node && node !== body && node !== root) {
      const pos = getComputedStyle(node).position
      if (pos === 'fixed') return false
      let parent = node.parentElement
      if (pos === 'absolute') {
        while (parent && parent !== body && getComputedStyle(parent).position === 'static') parent = parent.parentElement
      }
      if (parent && clips(parent)) return false
      node = parent
    }
    return true
  }
  const describe = (el) => {
    const parts = []
    for (let n = el; n && n !== body && parts.length < 6; n = n.parentElement) {
      let p = n.tagName.toLowerCase()
      if (n.id) p += `#${n.id}`
      const cls = typeof n.className === 'string' ? n.className.split(/\s+/).filter(Boolean).slice(0, 4).join('.') : ''
      if (cls) p += `.${cls}`
      parts.unshift(p)
    }
    return parts.join(' > ')
  }
  let contentBottom = 0
  for (const el of body.querySelectorAll('*')) {
    const r = el.getBoundingClientRect()
    if (r.width < 2 || r.height < 2) continue
    const st = getComputedStyle(el)
    if (st.visibility === 'hidden' || st.display === 'none' || st.position === 'fixed' || !escapes(el)) continue
    contentBottom = Math.max(contentBottom, r.bottom + window.scrollY)
  }
  const limit = Math.max(vh, Math.ceil(contentBottom))
  const over = Math.max(0, root.scrollHeight - limit)
  const culprits = []
  if (over > 1) {
    for (const el of body.querySelectorAll('*')) {
      const r = el.getBoundingClientRect()
      const bottom = r.bottom + window.scrollY
      if (bottom <= limit + 1 || !escapes(el)) continue
      culprits.push({ bottom: Math.round(bottom), position: getComputedStyle(el).position, path: describe(el), text: (el.textContent ?? '').trim().slice(0, 30) })
    }
    culprits.sort((a, b) => b.bottom - a.bottom)
  }
  return { scrollHeight: root.scrollHeight, innerHeight: vh, over, culprits: culprits.slice(0, 3) }
}

/**
 * 打开又关掉几种挂在 body 上的浮层：通知铃铛、命令面板、下拉选择、菜单、对话框（只打开、按 Esc 关掉，不提交）、提示。
 * 这一页没有的跳过。
 */
async function toggleOverlays(page) {
  const clickThenEscape = async (selector) => {
    const target = page.locator(selector).first()
    if ((await target.count()) === 0) return
    await target.click({ timeout: 1500 })
    await page.waitForTimeout(300)
    await page.keyboard.press('Escape')
    await page.waitForTimeout(150)
  }
  const steps = [
    () => clickThenEscape('header [data-slot="popover-trigger"]'),
    async () => {
      await page.keyboard.press('Control+k')
      await page.waitForTimeout(300)
      await page.keyboard.press('Escape')
    },
    () => clickThenEscape('main [aria-haspopup="listbox"]'),
    () => clickThenEscape('main [aria-haspopup="menu"]'),
    () => clickThenEscape('main [aria-haspopup="dialog"]'),
    async () => {
      const tip = page.locator('[data-slot="tooltip-trigger"]').first()
      if ((await tip.count()) === 0) return
      await tip.hover({ timeout: 1500 })
      await page.waitForTimeout(800)
      await page.mouse.move(0, 0)
    },
  ]
  for (const step of steps) await step().catch(() => {})
  await page.waitForTimeout(400)
}

/** 弹出身份确认时填上（示例：密码随意、动态验证码 6 位都算对）。 */
async function reauth(page) {
  const dialog = page.getByRole('dialog').filter({ hasText: '身份确认' })
  try {
    await dialog.waitFor({ timeout: 2500 })
  } catch {
    return
  }
  await dialog.getByLabel('登录密码').fill('sample-password')
  await dialog.getByLabel('动态验证码').fill('123456')
  await dialog.getByRole('button', { name: '确认' }).click()
  await page.waitForTimeout(1200)
}

const go = (page, url) =>
  page.evaluate((to) => {
    window.history.pushState({}, '', to)
    window.dispatchEvent(new PopStateEvent('popstate'))
  }, url)

const panelOf = (page, name) => page.locator('section[data-slot="panel"]').filter({ has: page.getByRole('heading', { name, exact: true }) })

/** 这几块面板里表格的滚动宽度比可见宽度多出多少（没有表格的不列）。 */
async function tableOverflow(page) {
  const out = []
  for (const name of WIDE_TABLES) {
    const containers = panelOf(page, name).locator('[data-slot="table-container"]')
    for (let i = 0; i < (await containers.count()); i++) {
      const c = containers.nth(i)
      if (!(await c.isVisible())) continue
      const over = await c.evaluate((el) => el.scrollWidth - el.clientWidth)
      out.push({ name, over })
    }
  }
  return out
}

/** 2026-11 最宽的状态：给账号 3 · PE 录到账，再确认照算（这一期的扣除项定格进去）。 */
async function widestPeriod(page) {
  await go(page, '/periods/3')
  await page.waitForTimeout(1200)
  const input = page.getByLabel('账号 3 · PE 到账金额（元）').filter({ visible: true }).first()
  await input.fill('1708.33')
  await input.press('Enter')
  await reauth(page)
  await page.waitForTimeout(800)
  await panelOf(page, '扣除项').getByRole('button', { name: '重新计算' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.waitFor({ timeout: 3000 })
  const ack = dialog.getByRole('checkbox')
  if (await ack.count()) await ack.first().check()
  await dialog.getByRole('button', { name: /确认照算|重新计算并覆盖|计算分成/ }).click()
  await reauth(page)
  await page.waitForTimeout(1500)
}

async function main() {
  const { chromium } = await loadPlaywright()
  const browser = await chromium.launch({ headless: true, executablePath: process.env.CHROMIUM || undefined })
  let failed = 0
  const report = (viewport, name, over, culprits, extra = '') => {
    console.log(`${viewport}\t${name}\t${over}${extra}`)
    if (over > 1) {
      failed++
      for (const c of culprits) console.log(`    ${c.bottom}\t${c.position}\t${c.path}\t${c.text}`)
    }
  }
  try {
    for (const [width, height] of VIEWPORTS) {
      const viewport = `${width}×${height}`
      const context = await browser.newContext({ viewport: { width, height } })
      const page = await context.newPage()
      await page.emulateMedia({ colorScheme: 'dark' })
      await page.goto(`${BASE}/?as=admin`)
      await page.waitForLoadState('networkidle')
      // 总览的「立即拉取」（示例数据里开始一个示例任务、弹一条提示）
      await page.getByRole('button', { name: '立即拉取' }).first().click({ timeout: 3000 }).catch(() => {})
      await page.waitForTimeout(500)
      for (const [name, url] of PAGES) {
        // 在应用里切页面（整页重新加载会把示例数据复原，也和真人用的时候一样）
        await page.evaluate((to) => {
          window.history.pushState({}, '', to)
          window.dispatchEvent(new PopStateEvent('popstate'))
        }, url)
        await page.waitForTimeout(900)
        const before = await page.evaluate(probe)
        report(viewport, name, before.over, before.culprits)
        await toggleOverlays(page)
        const after = await page.evaluate(probe)
        report(viewport, `${name}（开关浮层之后）`, after.over, after.culprits)
        if (url === '/') {
          // 总览的待处理：全部列出、展开最长的一类（发送结果不明）
          const panel = page.getByRole('region', { name: '待处理' }).first()
          await panel.getByRole('button', { name: /^再显示 d+ 项$/ }).click({ timeout: 2000 }).catch(() => {})
          await panel.getByRole('button', { name: /^发送结果不明/ }).first().click({ timeout: 2000 }).catch(() => {})
          await page.waitForTimeout(300)
          const open = await page.evaluate(probe)
          report(viewport, `${name}（待处理全部列出、展开一类）`, open.over, open.culprits)
        }
        if (url === '/components') {
          await page.evaluate(() => {
            const ul = document.querySelector('main ul')
            if (!ul || ul.children.length === 0) return
            const items = [...ul.children]
            for (let i = items.length; i < 62; i++) ul.appendChild(items[i % items.length].cloneNode(true))
            ul.scrollTop = 0
          })
          await page.waitForTimeout(200)
          const many = await page.evaluate(probe)
          report(viewport, `${name}（列表 62 项）`, many.over, many.culprits, `\t文档 ${many.scrollHeight} / 视口 ${many.innerHeight}`)
        }
      }
      await context.close()
    }
    for (const [width, height] of WIDE_VIEWPORTS) {
      const viewport = `${width}×${height}`
      const context = await browser.newContext({ viewport: { width, height } })
      const page = await context.newPage()
      await page.goto(`${BASE}/?as=admin`)
      await page.waitForLoadState('networkidle')
      const measure = async (label) => {
        const rows = await tableOverflow(page)
        if (rows.length === 0) {
          failed++
          console.log(`${viewport}	${label}	没找到表格`)
        }
        for (const r of rows) report(viewport, `${label} · ${r.name}（横向）`, r.over, [])
      }
      await go(page, '/periods/2')
      await page.waitForTimeout(1200)
      await measure('结算期详情 2026-10')
      await widestPeriod(page)
      // 没走到最宽的状态（组件明细里没有组件成本列）就不算量过
      if ((await panelOf(page, '组件明细').getByRole('columnheader', { name: '组件成本（元）' }).count()) === 0) {
        failed++
        console.log(`${viewport}	结算期详情 2026-11	没走到定格了扣除的状态`)
      }
      await measure('结算期详情 2026-11 定格了扣除')
      await context.close()
    }
  } finally {
    await browser.close()
  }
  if (failed > 0) {
    console.log(`\n${failed} 处超出`)
    process.exit(1)
  }
  console.log('\n没有超出')
}

main().catch((error) => {
  console.error(error)
  process.exit(2)
})
