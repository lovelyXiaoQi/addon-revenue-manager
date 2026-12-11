import { useEffect, useRef, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { useDisableTotp, usePrincipal, useRefreshPrincipal, useRegenerateRecoveryCodes, useTokens } from '@/api/queries/auth'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { Panel, PanelBody, PanelHeader } from '@/components/app/panel'
import { StatusTag } from '@/components/app/status-tag'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'

import { ReauthForm } from './reauth-form'
import { activeCount } from './token-model'
import { RecoveryCodes } from './recovery-codes'
import { TotpEnrollment } from './totp-enrollment'

type Mode = 'idle' | 'enroll' | 'regenerate' | 'disable'

/** 先确认后果的两件事：重新生成恢复码、停用。 */
type Pending = 'regenerate' | 'disable' | null

/** 不提示全局错误：错误都写在表单里（mutateAsync 失败时由表单接住）。 */
const quiet = { onError: () => undefined }

const CONFIRM = {
  regenerate: { title: '重新生成恢复码', consequence: '新码生成后，原有恢复码将全部失效。', confirm: '重新生成', danger: false },
  disable: { title: '停用双因素身份认证', consequence: '身份验证器应用和全部恢复码将失效，登录只需密码。', confirm: '停用', danger: true },
} as const

/** 重新生成恢复码：身份确认 → 新的一组（只显示这一次）。 */
function RegenerateFlow({ username, onCancel, onDone }: { username: string; onCancel: () => void; onDone: () => void }) {
  const regenerate = useRegenerateRecoveryCodes(quiet)
  const [codes, setCodes] = useState<{ list: string[]; at: number } | null>(null)
  if (codes) {
    return <RecoveryCodes codes={codes.list} username={username} generatedAt={codes.at} reason="regenerated" confirmLabel="完成" onConfirm={onDone} />
  }
  return (
    <ReauthForm
      submitLabel="重新生成"
      pendingLabel="正在生成…"
      onCancel={onCancel}
      run={async (input) => {
        const result = await regenerate.mutateAsync(input)
        regenerate.reset()
        setCodes({ list: result.recovery_codes, at: Math.floor(Date.now() / 1000) })
      }}
    />
  )
}

/** 停用（只有不要求双因素身份认证的账号才有这个入口）。 */
function DisableFlow({ onCancel, onDone }: { onCancel: () => void; onDone: () => void }) {
  const disable = useDisableTotp(quiet)
  return (
    <ReauthForm
      submitLabel="停用"
      pendingLabel="正在停用…"
      variant="danger"
      onCancel={onCancel}
      run={async (input) => {
        await disable.mutateAsync(input)
        disable.reset()
        onDone()
      }}
    />
  )
}

/** 一行：名称、状态、行内操作。 */
function Row({ label, status, children }: { label: string; status?: React.ReactNode; children: React.ReactNode }) {
  return (
    <li className="flex min-h-11 flex-wrap items-center gap-x-3 gap-y-1.5 border-b border-line px-4 py-1.5 last:border-b-0">
      <span className="min-w-28 text-sm text-ink">{label}</span>
      <span className="flex items-center gap-1.5 whitespace-nowrap">{status}</span>
      <span className="ml-auto flex flex-wrap items-center justify-end gap-1.5">{children}</span>
    </li>
  )
}

/**
 * 设置 · 工具「双因素身份认证」：状态徽标；启用 / 更换身份验证器（三步）、重新生成恢复码、停用，操作在行内。
 * 要求启用的账号（持有特权节点）标「必需」，没有停用的入口。做某一件事时面板的正文换成那件事，做完或取消回到原样，
 * 焦点回到刚才点的按钮上。
 */
export function TwoFactorPanel() {
  const { user } = usePrincipal()
  const refresh = useRefreshPrincipal()
  const [mode, setMode] = useState<Mode>('idle')
  const [confirming, setConfirming] = useState<Pending>(null)
  /** 打开时是不是已经启用着（更换身份验证器）：确认之后账号马上变成「已启用」，这件事要按打开时的样子说。 */
  const [rebind, setRebind] = useState(false)
  const lastAction = useRef<Exclude<Mode, 'idle'> | null>(null)
  const actions = useRef<HTMLUListElement>(null)

  const open = (next: Exclude<Mode, 'idle'>) => {
    lastAction.current = next
    if (next === 'enroll') setRebind(user.totp_enabled)
    setMode(next)
  }
  const close = () => setMode('idle')

  // 回到原样时，把焦点放回刚才点的那个按钮（找不到就放在第一个按钮上）
  useEffect(() => {
    if (mode !== 'idle' || !lastAction.current) return
    const root = actions.current
    const target = root?.querySelector<HTMLButtonElement>(`[data-action="${lastAction.current}"]`) ?? root?.querySelector('button')
    target?.focus()
  }, [mode])

  const enabled = user.totp_enabled

  let body: React.ReactNode
  if (mode === 'enroll') {
    body = (
      <PanelBody>
        <TotpEnrollment
          username={user.username}
          rebind={rebind}
          doneLabel="完成"
          onCancel={close}
          onDone={() => {
            // 恢复码已经保存：再读一次账号（确认时已经换上了新的当前用户，这里只是对齐服务端）
            refresh().finally(close)
            toast.success(rebind ? '已更换身份验证器' : '双因素身份认证已启用', { description: '其他会话已退出' })
          }}
        />
      </PanelBody>
    )
  } else if (mode === 'regenerate') {
    body = (
      <PanelBody>
        <RegenerateFlow
          username={user.username}
          onCancel={close}
          onDone={() => {
            close()
            toast.success('恢复码已重新生成')
          }}
        />
      </PanelBody>
    )
  } else if (mode === 'disable') {
    body = (
      <PanelBody>
        <DisableFlow
          onCancel={close}
          onDone={() => {
            lastAction.current = 'enroll'
            close()
            toast.success('双因素身份认证已停用')
          }}
        />
      </PanelBody>
    )
  } else {
    body = (
      <ul ref={actions}>
        <Row
          label="身份验证器应用"
          status={
            <>
              {enabled ? <StatusTag status="enabled" /> : user.totp_required ? <StatusTag status="setupRequired" /> : <StatusTag tone="neutral">未启用</StatusTag>}
              {user.totp_required && <Badge>必需</Badge>}
            </>
          }
        >
          {enabled ? (
            <>
              <Button size="sm" data-action="enroll" onClick={() => open('enroll')}>
                更换身份验证器
              </Button>
              {!user.totp_required && (
                <Button size="sm" variant="ghost" data-action="disable" className="text-bad" onClick={() => setConfirming('disable')}>
                  停用
                </Button>
              )}
            </>
          ) : (
            <Button size="sm" variant="primary" data-action="enroll" onClick={() => open('enroll')}>
              启用
            </Button>
          )}
        </Row>
        {enabled && (
          <Row label="恢复码">
            <Button size="sm" data-action="regenerate" onClick={() => setConfirming('regenerate')}>
              重新生成
            </Button>
          </Row>
        )}
      </ul>
    )
  }

  // 停用会一并吊销本人全部的访问令牌：有有效的就写进后果
  const tokens = useTokens()
  const liveTokens = tokens.data ? activeCount(tokens.data) : 0
  const base = confirming ? CONFIRM[confirming] : null
  const confirm =
    base && confirming === 'disable' && liveTokens > 0 ? { ...base, consequence: `${base.consequence.replace(/。$/, '')}；同时吊销 ${liveTokens} 个访问令牌。` } : base

  return (
    <Panel id="two-factor">
      <PanelHeader title={mode === 'idle' ? '双因素身份认证' : `双因素身份认证 · ${modeTitle(mode, rebind)}`} />
      {body}
      <ConfirmDialog
        open={confirm !== null}
        title={confirm?.title ?? ''}
        consequence={confirm?.consequence ?? ''}
        confirmLabel={confirm?.confirm ?? ''}
        danger={confirm?.danger}
        onCancel={() => setConfirming(null)}
        onConfirm={() => {
          if (confirming) open(confirming)
          setConfirming(null)
        }}
      />
    </Panel>
  )
}

function modeTitle(mode: Exclude<Mode, 'idle'>, rebind: boolean): string {
  if (mode === 'enroll') return rebind ? '更换身份验证器' : '启用'
  return mode === 'regenerate' ? '重新生成恢复码' : '停用'
}
