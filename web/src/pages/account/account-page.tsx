import { useEffect, useRef, useState } from 'react'
import { toast } from 'sonner'

import { usePrincipal } from '@/api/queries/auth'
import { PageContent } from '@/components/app/page'
import { Panel, PanelBody, PanelHeader } from '@/components/app/panel'
import { Button } from '@/components/ui/button'

import { ClientPanel } from './client-panel'
import { PasswordChangeForm } from './password-form'
import { QqBindingsPanel } from './qq-bindings-panel'
import { SessionsPanel } from './sessions-panel'
import { TokensPanel } from './tokens-panel'
import { TwoFactorPanel } from './two-factor-panel'

/** 账号：用户名、显示名、绑定的成员、角色。由管理员设置，这里只读。 */
function AccountFacts() {
  const { user } = usePrincipal()
  const items: [string, string][] = [
    ['用户名', user.username],
    ['显示名', user.display_name],
    ['成员', user.member_name ?? '—'],
    ['角色', user.roles.length > 0 ? user.roles.join('、') : '—'],
  ]
  return (
    <Panel>
      <PanelHeader title="账号" />
      <dl className="grid grid-cols-[max-content_minmax(0,1fr)] gap-x-6 gap-y-1.5 px-4 py-3 text-sm sm:grid-cols-[repeat(3,max-content_minmax(0,1fr))]">
        {items.map(([label, value]) => (
          <div key={label} className="contents">
            <dt className="text-ink3">{label}</dt>
            <dd className={value === '—' ? 'text-ink3' : 'min-w-0 truncate text-ink'}>{value}</dd>
          </div>
        ))}
      </dl>
    </Panel>
  )
}

/** 密码：「修改密码」在标题行，点开是表单（当前密码、新密码、确认新密码，启用了双因素身份认证时还有动态验证码），保存或取消收起。 */
function PasswordPanel() {
  const { user, password_policy: policy } = usePrincipal()
  const [editing, setEditing] = useState(false)
  const openRef = useRef<HTMLButtonElement>(null)
  const wasEditing = useRef(false)
  // 收起表单后焦点回到「修改密码」
  useEffect(() => {
    if (!editing && wasEditing.current) openRef.current?.focus()
    wasEditing.current = editing
  }, [editing])
  return (
    <Panel>
      <PanelHeader
        title="密码"
        className={editing ? undefined : 'border-b-0'}
        actions={
          !editing && (
            <Button ref={openRef} size="sm" onClick={() => setEditing(true)}>
              修改密码
            </Button>
          )
        }
      />
      {editing && (
        <PanelBody>
          <PasswordChangeForm
            username={user.username}
            policy={policy}
            withCode={user.totp_enabled}
            currentLabel="当前密码"
            submitLabel="保存"
            autoFocus
            onCancel={() => setEditing(false)}
            onChanged={() => {
              setEditing(false)
              toast.success('密码已修改', { description: '其他会话已退出' })
            }}
          />
        </PanelBody>
      )}
    </Panel>
  )
}

/** 设置 · 工具：账号、密码、双因素身份认证、QQ 绑定、登录会话、访问令牌、命令行工具。 */
export function AccountPage() {
  return (
    <PageContent className="max-w-[52rem]">
      <AccountFacts />
      <PasswordPanel />
      <TwoFactorPanel />
      <QqBindingsPanel />
      <SessionsPanel />
      <TokensPanel />
      <ClientPanel />
    </PageContent>
  )
}
