import { useState } from 'react'
import { Navigate, useLocation, useNavigate } from 'react-router'

import { usePrincipal } from '@/api/queries/auth'
import { InlineSteps } from '@/components/app/stepper'
import { PasswordChangeForm } from '@/pages/account/password-form'

import { SetupLayout } from './setup-layout'
import { SETUP_TITLES, pendingSetup, returnPath, setupPath, setupSteps, type SetupState } from './setup-model'
import { useBrandSetup } from './use-brand-setup'

function SetupPassword() {
  const { user, password_policy: policy } = usePrincipal()
  const location = useLocation()
  const navigate = useNavigate()
  const from = returnPath(location.state)
  const state: SetupState = { from }
  const brand = useBrandSetup()
  // 只在进来时判断一次：改好之后由下面的 onChanged 决定去哪
  const [arrival] = useState(() => setupSteps(user, brand))

  if (arrival[0] !== 'password') return <Navigate to={arrival[0] ? setupPath(arrival[0]) : from} replace state={state} />

  // 后面还有要做的（设置双因素身份认证、团队信息）：用步骤条标出来
  const more = arrival.length > 1
  return (
    <div className="flex flex-col gap-4">
      {more && (
        <InlineSteps
          label="必须完成的设置"
          steps={arrival.map((step, i) => ({ id: step, title: SETUP_TITLES[step], status: i === 0 ? 'current' : 'upcoming' }))}
        />
      )}
      <PasswordChangeForm
        username={user.username}
        policy={policy}
        withCode={user.totp_enabled}
        currentLabel="临时密码"
        submitLabel={more ? '下一步' : '保存'}
        autoFocus
        onChanged={(me) => {
          const next = pendingSetup(me.user, brand)
          navigate(next ? setupPath(next) : from, { replace: true, state })
        }}
      />
    </div>
  )
}

/** 设置新密码：第一次登录、或管理员重置密码之后，必须先改掉临时密码。 */
export function SetupPasswordPage() {
  return (
    <SetupLayout>
      <SetupPassword />
    </SetupLayout>
  )
}
