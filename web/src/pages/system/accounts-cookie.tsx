import { useId, useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { errorMessage, isApiError } from '@/api/http'
import { useImportNeteaseCookie } from '@/api/queries/system'
import { Button } from '@/components/ui/button'
import {
  DialogBody,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { useDialogForm } from '@/components/app/use-unsaved-guard'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import type { NeteaseAccount } from '@/types/system'

import { ProblemBox } from './accounts-parts'

type Problem = { field: boolean; message: string }

/** 服务端的错误：解析不了（bad_cookie）写在框下面；无效、连不上网易等写在按钮上面。 */
function problemOf(error: unknown): Problem {
  return { field: isApiError(error) && error.code === 'bad_cookie', message: errorMessage(error, '导入失败') }
}

function CookieForm({ account, onDone }: { account: NeteaseAccount; onDone: () => void }) {
  const [problem, setProblem] = useState<Problem | null>(null)
  /** 服务端回答过 netease_identity_unverified：出现「确认是同一个网易账号」，勾上才能再提交。 */
  const [askSame, setAskSame] = useState(false)
  const [sameAccount, setSameAccount] = useState(false)
  const area = useRef<HTMLTextAreaElement>(null)
  const ids = { field: useId(), error: useId(), same: useId() }
  const save = useImportNeteaseCookie({
    onError: (error) => {
      const p = problemOf(error)
      setProblem(p)
      if (isApiError(error) && error.code === 'netease_identity_unverified') setAskSame(true)
      if (p.field) area.current?.focus()
    },
  })
  const pending = save.isPending
  // Cookie 的框是不受控的：打过字就算改过
  const [typed, setTyped] = useState(false)
  const { requestClose } = useDialogForm({ dirty: typed || sameAccount, busy: pending })

  const submit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (pending) return
    const cookie = String(new FormData(event.currentTarget).get('cookie') ?? '')
    if (cookie.trim() === '') {
      setProblem({ field: true, message: '请粘贴 Cookie' })
      area.current?.focus()
      return
    }
    setProblem(null)
    save.mutate(
      { id: account.id, cookie, sameAccount: askSame && sameAccount },
      {
        onSuccess: (saved) => {
          save.reset()
          toast.success(`「${account.label}」的 Cookie 已保存`, { description: saved.nickname ? `昵称：${saved.nickname}` : undefined })
          onDone()
        },
      },
    )
  }

  return (
    <form noValidate onSubmit={submit} onInput={() => setTyped(true)} aria-busy={pending || undefined} className="contents">
      <DialogHeader>
        <DialogTitle>导入 Cookie「{account.label}」</DialogTitle>
      </DialogHeader>
      <DialogBody>
        <div className="flex flex-col gap-3">
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={ids.field}>Cookie</Label>
            <Textarea
              ref={area}
              id={ids.field}
              name="cookie"
              rows={5}
              autoComplete="off"
              autoCorrect="off"
              autoCapitalize="none"
              spellCheck={false}
              readOnly={pending}
              placeholder="NTES_SESS=…; P_INFO=…"
              aria-invalid={problem?.field ? true : undefined}
              aria-describedby={problem?.field ? ids.error : undefined}
              onChange={() => problem?.field && setProblem(null)}
              className="max-h-48 font-mono text-sm break-all"
            />
            {problem?.field && (
              <p id={ids.error} role="alert" className="text-xs text-bad">
                {problem.message}
              </p>
            )}
          </div>
        </div>
        <ProblemBox message={problem && !problem.field ? problem.message : null} />
        {askSame && (
          <div className="mt-3 flex items-center gap-2">
            <input
              id={ids.same}
              type="checkbox"
              checked={sameAccount}
              onChange={(event) => setSameAccount(event.target.checked)}
              disabled={pending}
              className="size-4 shrink-0 accent-acc"
            />
            <label htmlFor={ids.same} className="text-sm text-ink select-none">
              确认是同一个网易账号
            </label>
          </div>
        )}
      </DialogBody>
      <DialogFooter>
        <Button onClick={requestClose}>取消</Button>
        <Button type="submit" variant="primary" loading={pending} disabled={askSame && !sameAccount}>
          {pending ? '正在确认…' : '验证并保存'}
        </Button>
      </DialogFooter>
    </form>
  )
}

/**
 * 导入 Cookie。服务端回答 409 netease_identity_unverified 时粘贴的内容不动，原话写在按钮上面，下面出现「确认是同一个网易账号」，
 * 勾上才能再提交，请求带 same_account: true。
 * 粘贴的内容只在输入框和那一次请求里：不放进 React 状态；成功后、关掉对话框时随表单一起卸掉，
 * 请求用的 mutation 也跟着清掉（gcTime 为 0）。点对话框外面不关，免得粘了一半的内容一碰就没了。
 */
export function CookieDialog({ account, onClose }: { account: NeteaseAccount | null; onClose: () => void }) {
  const [shown, setShown] = useState<NeteaseAccount | null>(account)
  if (account && account !== shown) setShown(account)
  return (
    <GuardedDialog open={account !== null} onClose={onClose} disablePointerDismissal>
      <DialogContent className="max-w-lg">
        {shown && <CookieForm key={shown.id} account={shown} onDone={onClose} />}
      </DialogContent>
    </GuardedDialog>
  )
}
