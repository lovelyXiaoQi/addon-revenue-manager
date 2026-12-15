import { useQuery, useQueryClient, useSuspenseQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { RefreshCwIcon } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { useSearchParams } from 'react-router'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { fetchSchedule } from '@/api/endpoints/promotion-schedule'
import { fetchMaterials, fetchPromotionAccounts, fetchPromotions } from '@/api/endpoints/promotions'
import { usePermissions } from '@/app/permissions'
import { BlockError } from '@/components/app/block-boundary'
import { StateLine } from '@/components/app/empty-state'
import { IconAlert } from '@/components/app/icons'
import { PageContent } from '@/components/app/page'
import { Stamp } from '@/components/app/stamp'
import { UrlTabs, UrlTabsList, type UrlTabItem } from '@/components/app/url-tabs'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { TabsContent } from '@/components/ui/tabs'
import { dayOf } from '@/lib/bjtime'
import type { Material, PromotionAccount, PromotionOperation, ReviewTarget, WeeklySchedule } from '@/types/promotions'

import { ApplicationDialog } from './application-dialog'
import { accountHold, holdView, resultText } from './application-model'
import { ApplicationProgress } from './application-progress'
import { componentRows } from './component-model'
import { ComponentsTab } from './components-tab'
import { HoldBanner } from './hold-banner'
import { MaterialEditor } from './material-editor'
import { previewOutdated } from './material-model'
import { tabCounts, type PromotionTab } from './page-model'
import { PauseAllMenu } from './pause-all'
import { PreviewPanel } from './preview-panel'
import { itemsWithWeeks } from './promotions-model'
import { RecordsTab } from './records-tab'
import { useApplicationProgress } from './use-application-progress'
import { WeekRow } from './week-cards'
import { weekCards } from './week-model'
import { WeeklyPanel } from './weekly-panel'

const SAVED_TOAST = 'promotion-saved'

export function PromotionsPage() {
  const { data: accounts } = useSuspenseQuery({
    queryKey: ['promotions', 'accounts'],
    queryFn: ({ signal }) => fetchPromotionAccounts(signal),
  })
  const [params, setParams] = useSearchParams()
  const selectedId = params.get('account')
  const first = accounts[0]
  if (!first) return <PageContent><StateLine>暂无可查看的网易账号或可维护的手机版组件</StateLine></PageContent>
  const account = selectedId === null ? first : accounts.find((a) => String(a.id) === selectedId)
  function choose(id: string) {
    setParams((prev) => { const next = new URLSearchParams(prev); next.set('account', id); return next }, { replace: true })
  }
  if (!account) {
    return (
      <PageContent>
        <StateLine kind="error" action={<Button size="sm" onClick={() => choose(String(first.id))}>查看{first.label}</Button>}>
          所选网易账号不存在或已停用
        </StateLine>
      </PageContent>
    )
  }
  return <AccountPage key={account.id} account={account} accounts={accounts} choose={choose} />
}

// 标签上的数字：排期与申请、申请记录和侧栏角标同口径（要处理的，警告色）；组件与素材是受限或待补的件数。
function TabLabel({ text, count, tone }: { text: string; count: number | null; tone: 'warn' | 'neutral' }) {
  return (
    <>
      {text}
      {!!count && <span className={cn('rounded-full px-1.5 text-xs font-medium tabular-nums', tone === 'warn' ? 'bg-warnbg text-warn' : 'bg-track text-ink2')}>
        <span className="sr-only">{tone === 'warn' ? '要处理 ' : '受限或待补 '}</span>{count}
      </span>}
    </>
  )
}

// 刷新时旧内容留着：变淡、标 aria-busy（超过 300 毫秒才变淡，快的不闪），进度在按钮上（CONTRIBUTING「读取数据的三种时候」）。
function Busy({ busy, children }: { busy: boolean; children: ReactNode }) {
  return (
    <div aria-busy={busy || undefined} className={cn('flex flex-col gap-(--page-gap) transition-opacity duration-(--dur-fast)', busy && 'opacity-60 delay-300')}>
      {children}
    </div>
  )
}

// 素材改过、预演要重算时不把整块换掉：周卡片上面一行警告，「重新预演」在行内；旧的预演照常看，立即申请先锁住。
function StaleRow({ refresh, pending }: { refresh: () => void; pending: boolean }) {
  return (
    <output className="flex flex-wrap items-center gap-x-3 gap-y-1.5 rounded-md border border-warn/50 bg-warnbg/50 px-(--panel-x) py-2 text-sm">
      <IconAlert aria-hidden className="size-4 shrink-0 text-warn" />
      <span className="text-warn">素材已更新</span>
      <Button size="sm" className="ml-auto" loading={pending} onClick={refresh}>重新预演</Button>
    </output>
  )
}

function AccountPage({ account, accounts, choose }: {
  account: PromotionAccount
  accounts: PromotionAccount[]
  choose: (id: string) => void
}) {
  const permissions = usePermissions()
  const view = permissions.has('promotions.view')
  const edit = permissions.scope('promotions.materials') !== 'none'
  const applyAllowed = view && permissions.has('promotions.apply')
  const [params, setParams] = useSearchParams()
  // 和 UrlTabs 同一个取法：认识的值才用，其余（旧链接的 tab=materials、没有权限的标签）回到默认的组件与素材。
  const requested = params.get('tab')
  const tab: PromotionTab = view && (requested === 'preview' || requested === 'records') ? requested : 'items'
  const [component, setComponent] = useState<number | null>(null)
  const [target, setTarget] = useState<number | null>(null)
  const client = useQueryClient()
  const snapshotKey = ['promotions', 'snapshot', account.id]
  const libraryKey = ['promotions', 'materials', account.id]
  const [review, setReview] = useState<ReviewTarget | null>(null)
  const scheduleKey = ['promotions', 'schedule', account.id]
  const schedule = useQuery({
    queryKey: scheduleKey, queryFn: ({ signal }) => fetchSchedule(account.id, signal),
    enabled: view, retry: false, meta: { quiet: true }, staleTime: 30_000,
    refetchInterval: (q) => tab === 'preview' && q.state.data?.enabled ? 30_000 : false,
  })
  // 标签上要数待处理的申请，所以三个标签页都读申请进度（只读本地库）。
  // 页面开着时某一笔有了结果：弹一条轻提示，「查看」定位到那一笔（在组件与素材上时先切到排期与申请）。
  const [focusOp, setFocusOp] = useState<{ id: string } | null>(null)
  const progress = useApplicationProgress(account.id, applyAllowed, !!schedule.data?.enabled, (op) => {
    const show = op.state === 'done' ? toast.success : op.state === 'confirm' ? toast.warning : toast.error
    show(resultText(op), { id: 'promotion-result-' + op.id, action: { label: '查看', onClick: () => showOperation(op.id) } })
  })
  function submitted(op: PromotionOperation) {
    setReview(null)
    progress.submitted(op)
  }
  // 素材库可以单独使用。仅有负责人权限时不读取网易，也不要求有推广位查看权限。
  const library = useQuery({
    queryKey: libraryKey, queryFn: ({ signal }) => fetchMaterials(account.id, signal),
    enabled: edit, retry: false, meta: { quiet: true },
  })
  const forceFresh = useRef(false)
  // 组件与素材也要网易的资格，三个标签页都读。读网易有频率限制，不随窗口聚焦重读，5 分钟内切标签用缓存。
  const query = useQuery({
    queryKey: snapshotKey, queryFn: ({ signal }) => {
      const fresh = forceFresh.current
      forceFresh.current = false
      return fetchPromotions(account.id, signal, !fresh)
    },
    enabled: view, staleTime: 5 * 60_000, retry: false,
    refetchOnWindowFocus: false, refetchOnReconnect: false, meta: { quiet: true },
  })
  // 刷新失败时旧内容照样留着，上面多一行出错。
  const data = view ? query.data : undefined
  const local = edit ? library.data : undefined
  const canPause = view && permissions.has('promotions.schedule')
  const canEnable = canPause && permissions.hasAll('promotions.apply', 'promotions.materials.all')
  function scheduleChanged(updated?: WeeklySchedule) {
    if (updated) {
      client.setQueryData(scheduleKey, updated)
      setTarget(updated.slots.find((s) => s.state === 'scheduled' && s.end_at > liveNowSeconds())?.start_time ?? null)
      toast.success('已启用每周自动申请')
    } else {
      void client.invalidateQueries({ queryKey: ['promotions', 'schedule'] })
      toast.success('已暂停自动申请')
    }
    if (updated && data && updated.rule.version !== data.preview.rule.version) void query.refetch()
  }
  const stale = !!(data && local && previewOutdated(data.preview, local))
  function goTab(value: PromotionTab) {
    setParams((prev) => {
      const next = new URLSearchParams(prev)
      if (value === 'items') next.delete('tab')
      else next.set('tab', value)
      return next
    }, { replace: true })
  }
  // 切到排期与申请时，素材改过或缓存超过 5 分钟就重算一次（旧内容留着、变淡）。只在切换的那一下做。
  const shownTab = useRef(tab)
  useEffect(() => {
    if (shownTab.current === tab) return
    shownTab.current = tab
    if (tab === 'preview' && (stale || query.isStale) && !query.isFetching) void query.refetch({ cancelRefetch: false })
  }, [tab, stale, query])
  // 轻提示里的「查看」：按点下去这一刻的标签判断（提示可能是切标签之前弹的），在组件与素材上就先切到排期与申请。
  // 每次都给新对象：同一笔先后弹两次（等待二次确认、已受理），再点「查看」也会重新滚过去。
  function showOperation(id: string) {
    if (shownTab.current === 'items') goTab('preview')
    setFocusOp({ id })
  }
  function refresh() {
    if (view) void schedule.refetch({ cancelRefetch: false })
    if (applyAllowed) progress.refreshProgress()
    if (edit) void library.refetch({ cancelRefetch: false })
    if (view && !query.isFetching) {
      forceFresh.current = true
      void query.refetch({ cancelRefetch: false })
    }
  }
  function rulesSaved() {
    toast.success('预演规则已保存', { id: SAVED_TOAST })
    setTarget(null)
    refresh()
  }
  function saved(m: Material) {
    toast.success('已保存推广素材 · v' + m.version, { id: SAVED_TOAST })
    setComponent(null)
    // 整批准备素材时不逐件重拉网易。下次进入预演取新记录，正看着预演时立即重算。
    void client.invalidateQueries({ queryKey: libraryKey })
    void client.invalidateQueries({ queryKey: snapshotKey, refetchType: tab === 'preview' ? 'active' : 'none' })
    client.removeQueries({ queryKey: ['promotions', 'material', account.id, m.component_id], type: 'inactive' })
  }
  const refreshing = (view && query.isFetching) || (edit && library.isFetching)
  const now = liveNowSeconds()
  const dates = data?.weeks.map((w) => dayOf(w.start_time)) ?? []
  // 提前处理完最后一件后，刷新仍可查看当周结果。下次自动执行时间由排期面板另行显示。
  const currentSlot = schedule.data?.enabled
    ? schedule.data.slots.find((slot) => (slot.state === 'scheduled' || slot.operation_id) && slot.end_at > now) : undefined
  const activeTarget = target ?? currentSlot?.start_time ?? data?.preview.this_start ?? null
  const targetWeek = tab === 'preview' && activeTarget ? dayOf(activeTarget) : undefined
  if (targetWeek) dates.unshift(targetWeek)
  // 有一笔申请占着开发者账号时服务端不发新的申请。「立即申请」不再悄悄消失：按钮照样露出、不可点，锁上写原因。
  const hold = accountHold(progress.operations)
  const held = hold ? holdView(hold) : null
  const lock = held?.lock ?? (schedule.data?.slots.some((s) => s.state === 'checking') ? '有时段正在自动提交'
    : stale ? '素材已更新，需重新预演' : !progress.canStart ? (progress.error ? '申请进度读取失败' : '正在读取申请进度') : null)
  const counts = tabCounts({
    items: data?.items, library: local, operations: progress.loaded ? progress.operations : undefined,
    slots: schedule.data?.slots, applications: data?.applications, now,
  })
  const tabs: UrlTabItem[] = [
    { value: 'items', label: <TabLabel text="组件与素材" count={counts.items} tone="neutral" /> },
    ...(view ? [
      { value: 'preview', label: <TabLabel text="排期与申请" count={counts.preview} tone="warn" /> },
      { value: 'records', label: <TabLabel text="申请记录" count={counts.records} tone="warn" /> },
    ] : []),
  ]
  const cards = data ? weekCards(data, schedule.data) : { open: [], other: [] }
  const busy = !!data && query.isFetching
  const snapshotError = view && query.isError && <BlockError what="网易申请记录和资格" error={query.error} onRetry={refresh} retrying={query.isFetching} />
  const loading = <StateLine kind="loading">正在读取网易申请记录和资格…</StateLine>
  const itemsReady = (!view || !!data || query.isError) && (!edit || !!local || library.isError)
  return (
    <UrlTabs items={tabs}>
      <div className="flex items-center border-b border-line bg-surf px-(--page-x) shell:px-(--page-x-shell)">
        <UrlTabsList aria-label="推广位" />
      </div>
      <PageContent>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <Select value={String(account.id)} onValueChange={(value) => { if (value) choose(value) }}>
            <SelectTrigger className="w-40 max-w-full" aria-label="网易账号">
              <SelectValue>{account.label}</SelectValue>
            </SelectTrigger>
            <SelectContent>{accounts.map((a) => <SelectItem value={String(a.id)} key={a.id}>{a.label}</SelectItem>)}</SelectContent>
          </Select>
          {data && <span className="order-last w-full text-sm text-ink3 sm:order-none sm:ml-auto sm:w-auto">读于 <Stamp at={data.fetched_at} now={now} /></span>}
          <div className="flex items-center gap-1.5">
            <Button loading={refreshing} onClick={refresh}>
              {!refreshing && <RefreshCwIcon />} {refreshing ? '查询中' : tab === 'preview' ? '重新预演' : '刷新'}
            </Button>
            {canPause && <PauseAllMenu account={account.id} accounts={accounts} onPaused={() => scheduleChanged()} />}
          </div>
        </div>
        <TabsContent value="items" className="flex flex-col gap-(--page-gap)">
          {edit && library.isError && <BlockError what="素材" error={library.error} onRetry={() => void library.refetch()} retrying={library.isFetching} />}
          {snapshotError}
          {!itemsReady ? <StateLine kind="loading">正在读取组件和素材…</StateLine> : (data || local) && <Busy busy={busy || (!!local && library.isFetching)}>
            <ComponentsTab id={account.id} rows={componentRows(data && itemsWithWeeks(data), local)} eligibility={!!data} materials={!!local}
              edit={edit ? setComponent : undefined} />
          </Busy>}
        </TabsContent>
        {view && <TabsContent value="preview" className="flex flex-col gap-(--page-gap)">
          {hold && <HoldBanner key={hold.op.id} hold={hold} submitted={progress.submitted} />}
          {applyAllowed && <ApplicationProgress {...progress} openReview={setReview} focus={focusOp} onFocused={() => setFocusOp(null)} />}
          {snapshotError}
          <Busy busy={busy}>
            {stale && <StaleRow refresh={refresh} pending={query.isFetching} />}
            {data ? <WeekRow label="展示周" open={cards.open} other={cards.other} selected={activeTarget} choose={setTarget} submit /> : !query.isError && loading}
            {schedule.isError
              ? <BlockError what="自动申请计划" error={schedule.error} onRetry={() => void schedule.refetch()} retrying={schedule.isFetching} />
              : schedule.data ? <WeeklyPanel schedule={schedule.data} materials={local ?? []} label={account.label}
                target={activeTarget} lock={lock} hold={held}
                onReview={applyAllowed ? (slot) => { setTarget(slot.start_time); setReview(slot) } : undefined}
                preview={data?.preview} canEnable={canEnable && !!local} canPause={canPause} changed={scheduleChanged} prepare={() => goTab('items')} />
                : <StateLine kind="loading">正在读取自动申请计划…</StateLine>}
            {data && <PreviewPanel id={account.id} plan={data.preview.plans.find((p) => p.start_time === activeTarget)} rule={data.preview.rule}
              editable={local ?? []} edit={setComponent} apply={applyAllowed ? setReview : undefined} lock={lock}
              manage={permissions.has('promotions.materials.all') && schedule.isSuccess && !schedule.data.enabled} onRuleSaved={rulesSaved} />}
          </Busy>
        </TabsContent>}
        {view && <TabsContent value="records" className="flex flex-col gap-(--page-gap)">
          {applyAllowed && <ApplicationProgress {...progress} openReview={setReview} focus={focusOp} onFocused={() => setFocusOp(null)} />}
          {snapshotError}
          {data ? <Busy busy={busy}><RecordsTab snapshot={data} cards={cards.open} /></Busy> : !query.isError && loading}
        </TabsContent>}
      </PageContent>
      {edit && component !== null && <MaterialEditor account={account.id} component={component} preferredWeeks={dates} targetWeek={targetWeek}
        rule={schedule.data?.rule ?? data?.preview.rule} scheduled={schedule.data?.enabled}
        authorized={schedule.data?.materials.some((m) => m.component_id === component)}
        onClose={() => setComponent(null)} onSaved={saved} />}
      {applyAllowed && review && <ApplicationDialog account={account.id} target={review} close={() => setReview(null)} submitted={submitted}
        refreshProgress={progress.refreshProgress} refreshSchedule={refresh} />}
    </UrlTabs>
  )
}
