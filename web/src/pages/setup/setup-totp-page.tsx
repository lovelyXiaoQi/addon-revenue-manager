import { useState } from 'react'
import { Navigate, useLocation, useNavigate } from 'react-router'

import { usePrincipal, useRefreshPrincipal } from '@/api/queries/auth'
import { TotpEnrollment } from '@/pages/account/totp-enrollment'

import { SetupLayout } from './setup-layout'
import { pendingSetup, returnPath, setupPath, type SetupState } from './setup-model'
import { useBrandSetup } from './use-brand-setup'

function SetupTotp() {
  const { user } = usePrincipal()
  const refresh = useRefreshPrincipal()
  const location = useLocation()
  const navigate = useNavigate()
  const from = returnPath(location.state)
  const state: SetupState = { from }
  const brand = useBrandSetup()
  // 只在进来时判断一次：确认之后账号就是「已启用」了，但恢复码还没让人保存，不能这时就把人带走
  const [arrival] = useState(() => pendingSetup(user, brand))

  if (arrival !== 'totp') return <Navigate to={arrival ? setupPath(arrival) : from} replace state={state} />

  return (
    <TotpEnrollment
      username={user.username}
      doneLabel="继续"
      headingLevel={2}
      onDone={() => {
        // 后面还有团队信息要填的先去填
        refresh().then(
          (me) => {
            const next = pendingSetup(me.user, brand)
            navigate(next ? setupPath(next) : from, { replace: true, state })
          },
          () => navigate(from, { replace: true }),
        )
      }}
    />
  )
}

/** 设置双因素身份认证：持有特权节点的账号必须先启用，启用之前只能做这一件事。 */
export function SetupTotpPage() {
  return (
    <SetupLayout wide>
      <SetupTotp />
    </SetupLayout>
  )
}
