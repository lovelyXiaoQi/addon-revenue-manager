import { useMutation, useQuery } from '@tanstack/react-query'
import { ImageIcon, UploadIcon } from 'lucide-react'
import { useEffect, useMemo, useRef, useState, type RefObject } from 'react'

import { liveNowSeconds } from '@/api/clock'
import { bannerUrl, fetchMaterial, saveMaterial } from '@/api/endpoints/promotions'
import { errorMessage, isApiError } from '@/api/http'
import { StateLine } from '@/components/app/empty-state'
import { FormError, FormField } from '@/components/app/form-field'
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { formChanged, useDialogForm } from '@/components/app/use-unsaved-guard'
import { DialogStepHeight } from '@/components/motion/dialog-step'
import { Button } from '@/components/ui/button'
import { DialogBody, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Textarea } from '@/components/ui/textarea'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { addDays } from '@/lib/bjtime'
import { formatFullDateTime } from '@/lib/format'
import { copyReadiness, weekCopy } from '@/lib/promotion-copy'
import { useMediaQuery } from '@/pages/components/use-media-query'
import type { Crop, Material, MaterialDraft, PromotionRule } from '@/types/promotions'

import { BannerCrop } from './banner-crop'
import { initialCrop, magnification, sameCrop, smallSource } from './crop-model'
import { defaultWeek, fallbackRule } from './display-weeks'
import { draftOf, draftProblem, fileProblem, materialSave, missingLine } from './material-model'
import { ParticipationSettings } from './participation-settings'
import { WeeklyCopyEditor } from './weekly-copy-editor'

type EditorProps = {
  account: number
  component: number
  preferredWeeks: string[]
  targetWeek?: string
  rule?: PromotionRule
  scheduled?: boolean
  authorized?: boolean
  onClose: () => void
  onSaved: (material: Material) => void
}

export function MaterialEditor(props: EditorProps) {
  const read = useQuery({
    queryKey: ['promotions', 'material', props.account, props.component],
    queryFn: ({ signal }) => fetchMaterial(props.account, props.component, 0, signal),
    retry: false, gcTime: 0, refetchOnWindowFocus: false, refetchOnReconnect: false,
  })
  return (
    <GuardedDialog open onClose={props.onClose}>
      <DialogContent className="max-w-4xl" initialFocus={false}>
        {/* 读取中 → 编辑器：对话框高度平滑过渡（编辑器里切换素材版本的那一步见 EditorForm） */}
        <DialogStepHeight step={read.data ? 'form' : read.isError ? 'error' : 'loading'}>
          {read.data ? <EditorForm {...props} current={read.data} /> : (
            <>
              <DialogHeader><DialogTitle>推广素材</DialogTitle></DialogHeader>
              <DialogBody>
                {read.isError
                  ? <StateLine kind="error" action={<Button size="sm" onClick={() => void read.refetch()}>重试</Button>}>{errorMessage(read.error)}</StateLine>
                  : <StateLine kind="loading">正在读取素材…</StateLine>}
              </DialogBody>
            </>
          )}
        </DialogStepHeight>
      </DialogContent>
    </GuardedDialog>
  )
}

function CopyField({ label, value, onChange, optional = false, emptyText }: {
  label: string; value: string; onChange: (value: string) => void; optional?: boolean; emptyText?: string
}) {
  return (
    <FormField label={label} optional={optional} labelAside={<span className="flex items-center gap-2 text-xs text-ink3 tabular-nums">
      {emptyText && !value && <Button size="xs" variant="link" onClick={() => onChange(emptyText)}>{emptyText}</Button>}
      {[...value].length} / 2000</span>}>
      {(aria) => <Textarea {...aria} className="max-h-40 resize-y max-sm:text-lg" value={value} onChange={(e) => onChange(e.target.value)} />}
    </FormField>
  )
}

async function localPreview(file: File) {
  const problem = fileProblem(file)
  if (problem) throw new Error(problem)
  const header = new Uint8Array(await file.slice(0, 8).arrayBuffer())
  const png = [137, 80, 78, 71, 13, 10, 26, 10].every((v, i) => header[i] === v)
  const jpeg = header[0] === 255 && header[1] === 216 && header[2] === 255
  if (!(png || jpeg) || png !== /\.png$/i.test(file.name)) throw new Error('文件格式与扩展名不一致')
  const bitmap = await createImageBitmap(file)
  const { width, height } = bitmap
  try {
    if (width < 2 || height < 1 || width > 8192 || height > 8192 || width * height > 16_777_216) throw new Error('原图尺寸超出范围，请缩小到 1600 万像素以内，单边最多 8192 像素')
    // 带 EXIF 方向的手机照片先按浏览器可见方向铺平，保证服务端裁剪坐标一致。
    if (jpeg && (await file.slice(0, 65536).text()).includes('Exif\0\0')) {
      const canvas = document.createElement('canvas')
      canvas.width = width
      canvas.height = height
      const ctx = canvas.getContext('2d')
      if (!ctx) throw new Error('不能读取照片方向')
      ctx.drawImage(bitmap, 0, 0)
      const blob = await new Promise<Blob | null>((resolve) => canvas.toBlob(resolve, 'image/jpeg', 0.94))
      if (!blob || blob.size > 10 * 1024 * 1024) throw new Error('调整照片方向后图片超过 10 MB，请先压缩')
      file = new File([blob], 'promotion.jpg', { type: 'image/jpeg' })
    }
  } finally {
    bitmap.close()
  }
  // 页面 CSP 只放行同源和 data: 图片。已核实格式后重设类型，避免依赖浏览器猜测的 MIME。
  const url = await new Promise<string>((resolve, reject) => {
    const reader = new FileReader()
    reader.addEventListener('load', () => resolve(String(reader.result)))
    reader.addEventListener('error', () => reject(new Error('宣传图文件读取失败')))
    reader.readAsDataURL(file.slice(0, file.size, png ? 'image/png' : 'image/jpeg'))
  })
  return { file, url, width, height }
}

function WeekCopyPreview({ draft, week }: { draft: MaterialDraft; week: string }) {
  const copy = weekCopy(draft, week)
  const fields = [['模组特色', draft.feature], ['联动或活动', copy.activity], ['更新说明', copy.update]]
  if (draft.extra.trim()) fields.push(['补充说明', draft.extra])
  return (
    <details className="motion-details mb-4 rounded-md border border-line bg-side px-3 py-2 text-sm">
      <summary className="cursor-pointer tabular-nums select-none">
        展示周 {week} 至 {addDays(week, 6)} · {copy.source}
        {copy.missing.length > 0 && <span className="ml-2 text-warn">{copy.missing.join(' · ')}</span>}
      </summary>
      <dl className="mt-2 grid gap-x-4 gap-y-1.5 border-t border-line pt-2 sm:grid-cols-[auto_1fr]">
        {fields.map(([label, value]) => <div className="contents" key={label}>
          <dt className="text-ink3">{label}</dt>
          <dd className="min-w-0 break-all whitespace-pre-wrap">{value?.trim() || '待补'}</dd>
        </div>)}
      </dl>
    </details>
  )
}

function EditorForm({ account, component, preferredWeeks, targetWeek, rule = fallbackRule, scheduled = false, authorized = false, current, onSaved }: EditorProps & { current: Material }) {
  const [source, setSource] = useState(current)
  const [draft, setDraft] = useState(() => draftOf(current))
  const [image, setImage] = useState<Awaited<ReturnType<typeof localPreview>>>()
  const [removed, setRemoved] = useState(false)
  const [crop, setCrop] = useState<Crop>()
  const [imageIssue, setImageIssue] = useState<string | null>(null)
  const [checking, setChecking] = useState(false)
  const [broken, setBroken] = useState(false)
  const input = useRef<HTMLInputElement>(null)
  const shown = source.source_image ?? source.image
  const banner = image?.url ?? (!removed && shown ? bannerUrl(account, component, source.version, shown.sha256, !!source.source_image) : '')
  const size = image ?? source.source_image ?? source.image
  const originalFrame = size && (image ? initialCrop(size) : source.crop ?? initialCrop(size))
  const frame = crop ?? originalFrame
  const cropChanged = !!(crop && originalFrame && !sameCrop(crop, originalFrame))
  // 「已确认图中无英文」只在换图时清掉，只调取景时不清；但确认之后取景又变过，保存前要在保存按钮旁再确认一次。
  // confirmedFrame 是打勾时的取景（没有是打开时就已确认的那个取景），reconfirmed 是对哪一个取景做过补充确认。
  const [confirmedFrame, setConfirmedFrame] = useState<Crop>()
  const [reconfirmed, setReconfirmed] = useState<Crop>()
  const reframed = !!(draft.image_confirmed && frame && originalFrame && !sameCrop(frame, confirmedFrame ?? originalFrame))
  const reconfirmOk = !reframed || !!(frame && reconfirmed && sameCrop(frame, reconfirmed))
  // 保存时存下的是工作图（b170 起：取景最宽 1880，见 crop-model 的 workScale），已存的素材显示工作图的尺寸，别让人当成上传的原图。
  const sizeLabel = image ? '原图' : source.source_image ? '工作图' : '成图'
  const imageSize = image?.file.size ?? source.source_image?.size ?? source.image?.size ?? 0
  const history = useMutation({
    mutationFn: (version: number) => fetchMaterial(account, component, version),
    onSuccess: (m) => {
      setCrop(undefined)
      setConfirmedFrame(undefined)
      setReconfirmed(undefined)
      setSource(m)
      setDraft(draftOf(m))
      setBroken(false)
      setImageIssue(null)
    },
  })
  // 503 busy（服务器忙着处理别的宣传图）：按 retry_after 倒数，数完才能再点保存。
  const [wait, setWait] = useState(0)
  useEffect(() => {
    if (wait <= 0) return
    const timer = window.setTimeout(() => setWait((n) => Math.max(0, n - 1)), 1000)
    return () => window.clearTimeout(timer)
  }, [wait])
  const save = useMutation({
    mutationFn: () => saveMaterial(account, component, {
      ...materialSave(current, source, draft, !!image, removed), crop: image || cropChanged ? frame : undefined,
    }, image),
    onSuccess: onSaved,
    onError: (e) => {
      if (isApiError(e) && e.code === 'busy') setWait(Math.max(1, e.retryAfter ?? 2))
    },
  })
  const changed = !!image || cropChanged || removed || formChanged(draftOf(source), draft)
  const dirty = changed || current.version !== source.version
  const busy = checking || history.isPending || save.isPending
  const { requestClose } = useDialogForm({ dirty, busy })
  function edit(change: Partial<MaterialDraft>) {
    setDraft((d) => ({ ...d, ...change }))
    save.reset()
  }
  async function choose(file?: File) {
    if (!file) return
    setChecking(true)
    setImageIssue(null)
    try {
      const next = await localPreview(file)
      setImage(next)
      setCrop(undefined)
      setConfirmedFrame(undefined)
      setReconfirmed(undefined)
      setRemoved(false)
      setBroken(false)
      edit({ image_confirmed: false })
    } catch (e) {
      setImageIssue(e instanceof Error && !(e instanceof DOMException) ? e.message : '宣传图读不出来')
    } finally {
      setChecking(false)
    }
  }
  const issue = draftProblem(draft)
  const firstWeek = defaultWeek(liveNowSeconds(), preferredWeeks, rule)
  // 手机上编辑器是一长列：顶上吸着一行分段导航（参与、宣传图、文案、单周），点了跳到那一段。
  const narrow = useMediaQuery('(width < 48rem)')
  const body = useRef<HTMLDivElement>(null)
  const join = useRef<HTMLFieldSetElement>(null)
  const art = useRef<HTMLDivElement>(null)
  const text = useRef<HTMLDivElement>(null)
  const weekly = useRef<HTMLFieldSetElement>(null)
  const sections = useMemo(() => [
    { key: 'join', label: '参与', ref: join }, { key: 'art', label: '宣传图', ref: art },
    { key: 'text', label: '文案', ref: text }, { key: 'weekly', label: '单周', ref: weekly },
  ] as const, [])
  const pending = copyReadiness(draft, !!banner).missing
  // 底栏只写缺什么；已授权自动申请的组件改了要重新授权，这句保留（警告色）。不参与的不提缺项。
  const completion = [draft.mode === 'off' ? '' : missingLine(pending), scheduled && authorized ? '修改后需重新授权' : ''].filter(Boolean).join(' · ')
  return (
    // 切换素材版本（整张表换成那一版的内容）时对话框高度平滑过渡；外层的那一层管读取中 → 编辑器，两层各自只在自己的步骤变时动。
    <DialogStepHeight step={source.version}>
      <DialogHeader>
        <DialogTitle className="break-all">推广素材 · {source.name}</DialogTitle>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-ink3 tabular-nums">
          <span>{source.item_id}</span>
          {current.version > 1 ? (
            <Select<string> value={String(source.version)} disabled={changed || busy} onValueChange={(v) => { if (v) history.mutate(Number(v)) }}>
              <SelectTrigger aria-label="素材版本" className="h-7 w-auto gap-1 text-sm tabular-nums">
                <SelectValue>{(v: string) => 'v' + v + (Number(v) === current.version ? ' · 最新' : '')}</SelectValue>
              </SelectTrigger>
              <SelectContent>
                {Array.from({ length: current.version }, (_, i) => (
                  <SelectItem key={i} value={String(current.version - i)} className="tabular-nums">v{current.version - i}{i === 0 ? ' · 最新' : ''}</SelectItem>
                ))}
              </SelectContent>
            </Select>
          ) : <span>{current.version ? 'v1' : '新素材'}</span>}
          {source.updated_at > 0 && <span>{formatFullDateTime(source.updated_at)}</span>}
        </div>
      </DialogHeader>
      <DialogBody ref={body}>
        {narrow && <SectionNav body={body} sections={sections} />}
        <fieldset ref={join} disabled={busy} className="mb-4 min-w-0 scroll-mt-14">
          <ParticipationSettings key={source.version} draft={draft} edit={edit} first={firstWeek} rule={rule} />
        </fieldset>
        {targetWeek && <WeekCopyPreview week={targetWeek} draft={draft} />}
        <fieldset disabled={busy} className="grid min-w-0 gap-5 md:grid-cols-2">
          <div ref={art} className="flex min-w-0 scroll-mt-14 flex-col gap-3">
            <div className="flex flex-wrap items-center justify-between gap-1">
              <span className="text-base font-medium">宣传图</span>
              <span className="text-xs text-ink3">94:45 取景 · PNG / JPEG · ≤ 10 MB</span>
            </div>
            {banner && !broken && size && frame
              ? <BannerCrop src={banner} size={size} crop={frame} disabled={busy} onError={() => setBroken(true)}
                onChange={(next) => { setCrop(next); save.reset() }} />
              : <button type="button" className="flex aspect-[94/45] w-full flex-col items-center justify-center gap-2 rounded-lg border border-dashed border-line2 bg-side text-sm text-ink2 hover:bg-hover"
                onClick={() => input.current?.click()}>
                <ImageIcon className="size-7" />
                {broken ? '图片加载失败，重新选择' : '选择宣传图'}
              </button>}
            <input ref={input} aria-label="宣传图文件" type="file" hidden accept=".png,.jpg,.jpeg" onChange={(e) => {
              const f = e.target.files?.[0]
              e.target.value = ''
              void choose(f)
            }} />
            <div className="flex flex-wrap items-center gap-2">
              <Button size="sm" loading={checking} onClick={() => input.current?.click()}><UploadIcon />{banner ? '更换图片' : '选择文件'}</Button>
              {banner && <Button size="sm" variant="ghost" onClick={() => {
                setImage(undefined)
                setCrop(undefined)
                setConfirmedFrame(undefined)
                setReconfirmed(undefined)
                setRemoved(!!source.image)
                setImageIssue(null)
                setBroken(false)
                edit({ image_confirmed: false })
              }}>移除</Button>}
              {banner && size && <span className="ml-auto text-xs text-ink3 tabular-nums">{sizeLabel} {size.width} × {size.height}</span>}
            </div>
            {imageIssue && <StateLine kind="error" className="px-0" action={<Button size="xs" onClick={() => setImageIssue(null)}>取消选择</Button>}>{imageIssue}</StateLine>}
            {/* 整张图的取景都不够 940 宽：一选上就说，成图一定是拉大的。 */}
            {banner && size && smallSource(size) && <p className="text-xs text-warn tabular-nums">
              {sizeLabel}小于 940 × 450，成图会放大 {magnification(size, initialCrop(size)).toFixed(1)} 倍
            </p>}
            {banner && <div className="flex flex-wrap items-center justify-between gap-1 text-sm">
              <label className="flex items-center gap-1.5">
                <input type="checkbox" checked={draft.image_confirmed} disabled={broken} onChange={(e) => {
                  edit({ image_confirmed: e.target.checked })
                  if (e.target.checked) setConfirmedFrame(frame)
                }} />
                已确认图中无英文且有使用权
              </label>
              <span className="text-xs text-ink3 tabular-nums">{Math.ceil(imageSize / 1024)} KB</span>
            </div>}
          </div>
          <div ref={text} className="flex min-w-0 scroll-mt-14 flex-col gap-3">
            <span className="font-medium">默认文案</span>
            <CopyField label="模组特色" value={draft.feature} onChange={(feature) => edit({ feature })} />
            <CopyField label="联动或活动" emptyText="本周暂无活动" value={draft.activity} onChange={(activity) => edit({ activity })} />
            <CopyField label="更新说明" emptyText="本周暂无更新" value={draft.update} onChange={(update) => edit({ update })} />
            <CopyField label="补充说明" optional value={draft.extra} onChange={(extra) => edit({ extra })} />
          </div>
        </fieldset>
        <fieldset ref={weekly} disabled={busy} className="min-w-0 scroll-mt-14">
          <WeeklyCopyEditor key={source.version} draft={draft} first={firstWeek} preferred={preferredWeeks} edit={edit} />
        </fieldset>
      </DialogBody>
      <DialogFooter>
        {!issue && !save.isError && !history.isError && completion && <span className="mr-auto text-xs text-warn max-sm:w-full">
          {completion}
        </span>}
        <FormError className="mr-auto" message={issue ?? (save.isError ? errorMessage(save.error) + (wait > 0 ? ` · ${wait} 秒后可重试` : '')
          : history.isError ? errorMessage(history.error) : null)} />
        {reframed && <label className="flex items-center gap-1.5 text-sm text-warn max-sm:w-full">
          <input type="checkbox" checked={reconfirmOk} disabled={busy} onChange={(e) => setReconfirmed(e.target.checked ? frame : undefined)} />
          已确认新取景里无英文
        </label>}
        <Button disabled={busy} onClick={requestClose}>取消</Button>
        <Button variant="primary" disabled={busy || wait > 0 || !dirty || !!issue || !!imageIssue || broken || !reconfirmOk} loading={save.isPending} onClick={() => save.mutate()}>
          {source.version !== current.version ? '保存为 v' + (current.version + 1) : pending.length ? '保存草稿' : '保存素材'}
        </Button>
      </DialogFooter>
    </DialogStepHeight>
  )
}

type Section = { key: string; label: string; ref: RefObject<HTMLElement | null> }

// 吸在编辑器顶上的分段导航：滚动时亮着当前看到的那一段（滚到底时是最后一段，后面几段短、滚不到顶），点一段就滚过去
// （各段留出导航的高度，scroll-mt-14）。点了之后短时间内以点的那段为准，免得滚到底时被改成上一段。
function SectionNav({ body, sections }: { body: RefObject<HTMLDivElement | null>; sections: readonly Section[] }) {
  const [active, setActive] = useState(sections[0]?.key ?? '')
  const pinned = useRef(0)
  useEffect(() => {
    const el = body.current
    if (!el) return
    const update = () => {
      if (Date.now() < pinned.current) return
      const line = el.getBoundingClientRect().top + 64
      let current = sections[0]?.key ?? ''
      for (const s of sections) if ((s.ref.current?.getBoundingClientRect().top ?? Infinity) <= line) current = s.key
      if (el.scrollTop + el.clientHeight >= el.scrollHeight - 2) current = sections.at(-1)?.key ?? current
      setActive(current)
    }
    el.addEventListener('scroll', update, { passive: true })
    return () => el.removeEventListener('scroll', update)
  }, [body, sections])
  return (
    // 对话框主体上下各有 1rem 内边距，吸顶的位置从内边距里面算：往上提 1rem 才贴着顶边。
    <nav aria-label="跳到" className="sticky -top-4 z-10 -mx-5 -mt-4 mb-3 border-b border-line bg-surf px-5 py-2">
      <ToggleGroup size="sm" aria-label="跳到" value={active} onValueChange={(key) => {
        pinned.current = Date.now() + 400
        setActive(key)
        sections.find((s) => s.key === key)?.ref.current?.scrollIntoView({ block: 'start' })
      }}>
        {sections.map((s) => <ToggleGroupItem key={s.key} value={s.key}>{s.label}</ToggleGroupItem>)}
      </ToggleGroup>
    </nav>
  )
}
