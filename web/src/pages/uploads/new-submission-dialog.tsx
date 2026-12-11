import { useId, useState } from 'react'
import { Link, useNavigate } from 'react-router'

import { errorMessage, isApiError } from '@/api/http'
import { useCreateSubmission, useSubmissionOptions } from '@/api/queries/submissions'
import { StateLine } from '@/components/app/empty-state'
import { FormError } from '@/components/app/form-field'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import {
  DialogBody,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { formChanged, useDialogForm } from '@/components/app/use-unsaved-guard'
import { Input } from '@/components/ui/input'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import type { Platform } from '@/types/common'
import type { SubmissionKind, SubmissionListingOption, SubmissionOptions } from '@/types/submissions'

import { listingStatusLabel } from './upload-model'

/*
 * 「新建提交」：种类（新建作品 / 更新已有作品）、网易账号、平台；更新时再选上架项（能按组件名、作品 ID 搜）。
 * 选项来自 GET /api/submissions/options。一个上架项已经有没结束的提交（has_open_submission）时标出来、不能选；他看得到那份
 * （open_submission_id 有值）时直接给「打开那份」，看不到的不给。服务端回 409 submission_open 时（别人刚建了一份；错误体里
 * 不带那份的编号）重新取选项，从 open_submission_id 拿到那份。409 quota_exceeded（自己没结束的提交满了）照服务端的说明显示。
 * 建好后进那份提交。
 */

/** 建草稿被拒：服务端的说明，和选的是哪个上架项（submission_open 时从重新取到的选项里找那份）。 */
type Conflict = { message: string; listingId: number | null }

function ListingPicker({
  listings,
  value,
  onChange,
}: {
  listings: readonly SubmissionListingOption[]
  value: number | null
  onChange: (id: number) => void
}) {
  const searchId = useId()
  const labelId = useId()
  const [query, setQuery] = useState('')
  const q = query.trim().toLowerCase()
  const shown = q ? listings.filter((l) => l.component_name.toLowerCase().includes(q) || l.item_id.includes(q)) : listings
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      <div className="flex items-center justify-between gap-3">
        <span id={labelId} className="text-sm font-medium text-ink">
          上架项
        </span>
        <span className="text-xs text-ink3 tabular-nums">{listings.length}</span>
      </div>
      <Input
        id={searchId}
        value={query}
        type="search"
        aria-label="按组件名或作品 ID 搜"
        placeholder="组件名或作品 ID"
        autoComplete="off"
        onChange={(event) => setQuery(event.target.value)}
        className="h-[30px] text-sm"
      />
      {shown.length === 0 ? (
        <p className="py-3 text-center text-sm text-ink3">{listings.length === 0 ? '这个账号、平台下没有你能更新的上架项' : '没有匹配的上架项'}</p>
      ) : (
        <RadioGroup
          aria-labelledby={labelId}
          value={value === null ? '' : String(value)}
          onValueChange={(next) => typeof next === 'string' && next && onChange(Number(next))}
          className="relative max-h-64 gap-0 overflow-y-auto rounded-md border border-line"
        >
          {shown.map((l) => {
            const busy = l.has_open_submission
            const inputId = `${labelId}-${l.id}`
            return (
              <div key={l.id} className="flex min-h-10 items-center gap-2.5 border-b border-line px-3 py-1.5 last:border-b-0">
                <RadioGroupItem id={inputId} value={String(l.id)} disabled={busy} />
                <label htmlFor={inputId} className={`flex min-w-0 flex-1 flex-col ${busy ? 'text-ink3' : 'cursor-pointer text-ink'}`}>
                  <span className="truncate text-sm">{l.component_name || l.item_id}</span>
                  <span className="truncate font-mono text-2xs text-ink3">{l.item_id}</span>
                </label>
                <span className="shrink-0 text-xs text-ink3">{listingStatusLabel(l.status)}</span>
                {busy &&
                  (l.open_submission_id !== null ? (
                    <span className="flex shrink-0 items-center gap-1.5">
                      <StatusTag tone="warn">{`#${l.open_submission_id} 未结束`}</StatusTag>
                      <Link to={`/uploads/${l.open_submission_id}`} className="text-link text-xs">
                        打开
                      </Link>
                    </span>
                  ) : (
                    // 那份提交他看不到：只标出来，不给编号和「打开」
                    <StatusTag tone="warn" className="shrink-0">
                      已有未结束的提交
                    </StatusTag>
                  ))}
              </div>
            )
          })}
        </RadioGroup>
      )}
    </div>
  )
}

function NewSubmissionForm({ options, onClose, onStale }: { options: SubmissionOptions; onClose: () => void; onStale: () => void }) {
  const navigate = useNavigate()
  const accountLabelId = useId()
  const [kind, setKind] = useState<SubmissionKind>('new')
  const [accountId, setAccountId] = useState<number | null>(options.accounts[0]?.id ?? null)
  const [platform, setPlatform] = useState<Platform>('pe')
  const [listingId, setListingId] = useState<number | null>(null)
  const [conflict, setConflict] = useState<Conflict | null>(null)
  const [initial] = useState(() => ({ kind: 'new', accountId: options.accounts[0]?.id ?? null, platform: 'pe', listingId: null }))
  const create = useCreateSubmission({
    onError: (error) => {
      const open = isApiError(error) && error.code === 'submission_open'
      setConflict({ message: errorMessage(error, '建草稿失败'), listingId: open ? listingId : null })
      // 选项过时了（上架项刚被别人占了、账号刚停用、上架项看不到了）：重新取
      if (isApiError(error) && (open || error.code === 'account_inactive' || error.code === 'bad_listing' || error.status === 404)) onStale()
    },
  })
  const { requestClose } = useDialogForm({ dirty: formChanged(initial, { kind, accountId, platform, listingId }), busy: create.isPending })
  const listings = options.listings.filter((l) => l.account_id === accountId && l.platform === platform)
  const listing = listings.find((l) => l.id === listingId) ?? null
  const ready = accountId !== null && (kind === 'new' || (listing !== null && !listing.has_open_submission))
  const openId = conflict?.listingId == null ? null : (options.listings.find((l) => l.id === conflict.listingId)?.open_submission_id ?? null)

  const submit = () => {
    if (!ready || accountId === null) return
    setConflict(null)
    create.mutate(
      { kind, account_id: accountId, platform, ...(kind === 'update' && listingId !== null ? { listing_id: listingId } : {}) },
      {
        onSuccess: (created) => {
          onClose()
          void navigate(`/uploads/${created.id}`)
        },
      },
    )
  }

  return (
    <>
      <DialogBody className="flex flex-col gap-4">
        <div className="flex flex-col gap-1.5">
          <span className="text-sm font-medium text-ink">种类</span>
          <ToggleGroup<SubmissionKind> aria-label="种类" size="sm" value={kind} onValueChange={(next) => setKind(next)}>
            <ToggleGroupItem value="new">新建作品</ToggleGroupItem>
            <ToggleGroupItem value="update">更新已有作品</ToggleGroupItem>
          </ToggleGroup>
        </div>
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-[minmax(0,1fr)_auto]">
          <div className="flex min-w-0 flex-col gap-1.5">
            <span id={accountLabelId} className="text-sm font-medium text-ink">
              网易账号
            </span>
            <Select<string>
              value={accountId === null ? '' : String(accountId)}
              onValueChange={(next) => {
                if (next === null) return
                setAccountId(Number(next))
                setListingId(null)
              }}
            >
              <SelectTrigger aria-labelledby={accountLabelId}>
                <SelectValue>{(v: string) => options.accounts.find((a) => String(a.id) === v)?.label ?? '选择账号'}</SelectValue>
              </SelectTrigger>
              <SelectContent>
                {options.accounts.map((a) => (
                  <SelectItem key={a.id} value={String(a.id)}>
                    {a.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className="flex flex-col gap-1.5">
            <span className="text-sm font-medium text-ink">平台</span>
            <ToggleGroup<Platform>
              aria-label="平台"
              size="sm"
              value={platform}
              onValueChange={(next) => {
                setPlatform(next)
                setListingId(null)
              }}
            >
              <ToggleGroupItem value="pe">PE 手机版</ToggleGroupItem>
              <ToggleGroupItem value="pc">PC 电脑版</ToggleGroupItem>
            </ToggleGroup>
          </div>
        </div>
        {kind === 'update' && <ListingPicker listings={listings} value={listingId} onChange={setListingId} />}
        {conflict && (
          <div className="flex flex-wrap items-center gap-2">
            <FormError className="[&>p]:mb-0" message={conflict.message} />
            {openId !== null && (
              <Link to={`/uploads/${openId}`} className="text-link text-sm" onClick={onClose}>
                打开那份
              </Link>
            )}
          </div>
        )}
      </DialogBody>
      <DialogFooter>
        <Button onClick={requestClose} disabled={create.isPending}>
          取消
        </Button>
        <Button variant="primary" loading={create.isPending} disabled={!ready} onClick={submit}>
          建草稿
        </Button>
      </DialogFooter>
    </>
  )
}

/** 「新建提交」对话框。 */
export function NewSubmissionDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const options = useSubmissionOptions(open)
  let body
  if (options.data) body = <NewSubmissionForm options={options.data} onClose={onClose} onStale={() => void options.refetch()} />
  else if (options.isError) {
    body = (
      <DialogBody>
        <StateLine
          kind="error"
          action={
            <Button size="sm" onClick={() => void options.refetch()} loading={options.isFetching}>
              重试
            </Button>
          }
        >
          读取选项失败{isApiError(options.error) ? `（${options.error.code}）` : ''}
        </StateLine>
      </DialogBody>
    )
  } else {
    body = (
      <DialogBody>
        <StateLine kind="loading">正在读取账号和上架项…</StateLine>
      </DialogBody>
    )
  }
  return (
    <GuardedDialog open={open} onClose={onClose}>
      <DialogContent className="max-w-xl">
        <DialogHeader>
          <DialogTitle>新建提交</DialogTitle>
        </DialogHeader>
        {body}
      </DialogContent>
    </GuardedDialog>
  )
}
