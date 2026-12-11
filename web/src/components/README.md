# 公共件速查

规范：`CONTRIBUTING.md`「界面和给人看的文字」。页面只用这里的件，不另写一套。

## 页面与面板
| 名字 | 用途 | 最小用法 |
|---|---|---|
| `PageContent`（app/page） | 列表页、总览的内容区，四周 `--page-x`，模块间 `--page-gap` | `<PageContent><Panel>…</Panel></PageContent>` |
| `PageHeader`（app/page） | 详情页页头（h1、状态、操作、标签条） | `<PageHeader title="2026-11" after={<StatusTag status="settled" />} actions={…} />` |
| `Panel` / `PanelHeader` / `PanelBody` / `PanelFooter` | 面板；左右留白 `--panel-x` | `<Panel><PanelHeader title="全部成员" description="5 位" actions={…} />…</Panel>` |
| `Toolbar`（app/toolbar） | 表格上方的筛选栏，右侧放计数、「恢复默认」、导出 | `<Toolbar label="筛选流水" end={<Button variant="link" size="sm">恢复默认</Button>}>…</Toolbar>` |
| `StatStrip` / `Stat` | 一排指标格 | `<StatStrip label="概况"><Stat label="净钻石" value="4,463,800" note="较上期 +8.2%" /></StatStrip>` |
| `InlineSteps` / `Stepper`（app/stepper） | 表单里的几步 / 流程卡片 | `<InlineSteps label="设置步骤" steps={[{ id: 'a', title: '身份确认', status: 'current' }]} />` |

## 表格（ui/table）
- `<Table density="compact">`：行 32、触屏 44、表头 32；`stickyHeader` 长表固定表头（容器自己滚，外面别再包横滚）；`stickyFirst` 固定首列。
- `<TableRow detail>`：两行事实的行（48）；`<TableRow selected>`：选中（底色加左侧 2px 标记）。
- 数字列：`<TableHead numeric>` + `<TableCell numeric>`，单位写在表头（「到账（元）」）。行首用 `TableRowHeader`，表里放一个只给读屏的 `TableCaption`。
- 排序（全量取回的表才在客户端排；分页、游标的不排）：
```tsx
const [sort, setSort] = useState<SortState<'name' | 'net'>>({ key: 'net', dir: 'desc' })
const rows = sortRows(list, sort, (r, key) => (key === 'name' ? r.name : r.net), (r) => r.id)
<TableSortHead numeric sorted={sortedAs(sort, 'net')} onSort={() => setSort(nextSort(sort, 'net'))}>净钻石</TableSortHead>
```

名称第一次点升序（`nextSort(sort, key, 'asc')`），数额和时间降序；空值永远在最后，同值按编号。

## 数字、时间、状态
| 名字 | 用途 | 最小用法 |
|---|---|---|
| `Num`（app/num） | 等宽数字，按种类格式化；`null` 是淡色「—」 | `<Num value={fen} kind="fen" negative="bad" />` → `13,282.17` |
| `formatNumber` / `formatYuan` / `formatShare` / `formatSharePercent`（lib/format） | 金额（分→元，不带 ¥）、比例两位小数 | `formatShare(4527)` → `45.27`；`formatSharePercent(4527)` → `45.27%` |
| `formatStamp` / `formatDayStamp` / `formatDaySpan(from, to, today)` / `formatCountdown` / `formatFullDateTime` | 今天只写时刻、今年不写年、跨年写全、倒计时 `09:59`、详情到秒 | `formatStamp(ts, now)` → `13:10` / `12-06 21:04` |
| `StatusTag` + `status.ts` | 全站统一的状态词和颜色，不自己起名 | `<StatusTag status="pendingEntry" />`、`<StatusTag status="failed">失败 · 12:40</StatusTag>` |
| `Badge`（ui/badge） | 非状态的标签（平台、期号、二期） | `<Badge>PE</Badge>` |

## 状态、提示、确认
| 名字 | 用途 | 最小用法 |
|---|---|---|
| `StateLine`（app/empty-state） | 面板、表格里的空 / 加载 / 出错：一行加至多一个操作 | `<StateLine action={<Button size="sm">新建成员</Button>}>没有成员</StateLine>`、`kind="loading"`、`kind="error"` |
| `EmptyState` | 只给整页就是一个状态的地方（404、无权、发布单） | `<EmptyState title="页面不存在" action={…} />` |
| `Hint`（app/hint） | 悬停 / 聚焦 / 点按出现的一条事实（≤32 字） | `<Hint label="口径">按结算日那天生效的比例</Hint>` |
| `ConfirmDialog` | 不可恢复操作：一句后果，焦点先在「取消」 | `<ConfirmDialog open title="删除渠道" consequence="将永久删除「群 A」的配置和送达记录。" confirmLabel="删除渠道" danger … />` |

## 表单
| 名字 | 用途 | 最小用法 |
|---|---|---|
| `FormField` / `FormError` / `FIELD_INPUT_CLASS`（app/form-field） | 标签在上、一行校验错误挂在框上；`optional` 加「（可选）」，`labelAside` 放切换按钮 | `<FormField label="名称" error={err}>{(aria) => <Input {...aria} />}</FormField>` |
| `UnitInput`（ui/input） | 单位固定在框尾（标签里也写单位） | `<UnitInput unit="天" type="number" min={1} max={365} aria-label="打款周期（天）" />` |

## 承载说明文字的属性：怎么用
- `PanelHeader.description`：保留，只放数据事实（期间、个数、截至时间），不放解释。
- `EmptyState.description`、`FormField.hint`：标为 `@deprecated`，只为还没改的页面保留；改过的页面不传，全部迁完后删掉。
- `DialogDescription`：只用于不可恢复操作的那一句后果；普通表单对话框不写。
- `PanelFooter`：只放合计和作用于整块的操作，不放段落。
- `Callout`（pages/periods）：只放挡住操作的事实加一个动作，不写机制。
- `toast` 的 `description`：只放事实（文件名、对象、服务端原话、错误代号），不写下一步怎么做。

## 令牌（styles/tokens.css）
`--table-row-compact / -touch / -detail`、`--control-compact`、`--page-x`（12）、`--page-x-shell`（16）、`--page-gap`（16）、`--panel-x`（12）；用法 `px-(--panel-x)`、`gap-(--page-gap)`、`h-[var(--table-row-compact)]`。
