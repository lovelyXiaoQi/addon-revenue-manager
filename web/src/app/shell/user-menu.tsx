import { cn } from 'cn'
import { toast } from 'sonner'

import { errorMessage, goToLogin } from '@/api/http'
import { useLogout, usePrincipal } from '@/api/queries/auth'
import { devIdentity, devIdentityOptions, isDevIdentity, switchDevIdentity, usesBackendAuth } from '@/api/sample'
import { IconLogOut, IconMonitor, IconMoon, IconSun } from '@/components/app/icons'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { THEME_OPTIONS, isThemePreference, useTheme, type ThemePreference } from '@/lib/theme'

const THEME_ICONS: Record<ThemePreference, typeof IconSun> = { light: IconSun, dark: IconMoon, system: IconMonitor }

/** 头像：品牌色圆底上一个字（稿 A 的「管」）。 */
function Avatar({ name }: { name: string }) {
  return (
    <span
      aria-hidden
      className="grid size-7 shrink-0 place-items-center rounded-full bg-brand text-xs font-semibold text-brandink"
    >
      {Array.from(name)[0] ?? '?'}
    </span>
  )
}

/** 开发服务器上才有：示例身份和真实后端之间切换（生产构建里这一段连同示例身份一起被删掉）。 */
function DevIdentityGroup() {
  return (
    <>
      <DropdownMenuSeparator />
      <DropdownMenuGroup>
        <DropdownMenuLabel>开发用：账号来源（切换后重新加载）</DropdownMenuLabel>
        <DropdownMenuRadioGroup
          value={devIdentity()}
          onValueChange={(value) => {
            if (isDevIdentity(value) && value !== devIdentity()) switchDevIdentity(value)
          }}
        >
          {devIdentityOptions().map((option) => (
            <DropdownMenuRadioItem key={option.value} value={option.value}>
              {option.label}
            </DropdownMenuRadioItem>
          ))}
        </DropdownMenuRadioGroup>
      </DropdownMenuGroup>
    </>
  )
}

/** 侧栏底部的用户块：点开是菜单（名字和用户名、主题、退出登录；设置 · 工具在侧栏的「设置」组里）。 */
export function UserMenu({ className }: { className?: string }) {
  const { user } = usePrincipal()
  const { preference, setPreference } = useTheme()
  const signOut = useLogout({ onError: (error) => toast.error(errorMessage(error, '没能退出登录，请稍后再试')) })

  const totp = `双因素认证 · ${user.totp_enabled ? '已启用' : user.totp_required ? '待设置' : '未启用'}`

  const leave = () => {
    signOut.mutate(undefined, {
      onSuccess: () => {
        // 示例身份下没有真的会话，回到首页就算「退出」了
        if (usesBackendAuth()) goToLogin('home')
        else window.location.assign('/')
      },
    })
  }

  return (
    <div className={cn('border-t border-line pt-2', className)}>
      <DropdownMenu>
        <DropdownMenuTrigger className="flex w-full items-center gap-2.5 rounded-md px-1.5 py-1.5 text-left transition-colors duration-(--dur-fast) hover:bg-hover data-popup-open:bg-hover">
          <Avatar name={user.display_name} />
          <span className="flex min-w-0 flex-col">
            <span className="truncate text-base/tight font-medium text-ink">{user.display_name}</span>
            <span className="truncate text-xs/tight text-ink3">{totp}</span>
          </span>
        </DropdownMenuTrigger>
        <DropdownMenuContent side="top" align="start" sideOffset={6} className="w-60">
          <DropdownMenuGroup>
            <DropdownMenuLabel className="flex flex-col gap-0.5">
              <span className="truncate font-medium text-ink">{user.display_name}</span>
              <span className="truncate">{user.username}</span>
            </DropdownMenuLabel>
          </DropdownMenuGroup>
          <DropdownMenuSeparator />
          <DropdownMenuGroup>
            <DropdownMenuLabel>主题</DropdownMenuLabel>
            <DropdownMenuRadioGroup
              value={preference}
              onValueChange={(value) => {
                if (isThemePreference(value)) setPreference(value)
              }}
            >
              {THEME_OPTIONS.map((option) => {
                const Icon = THEME_ICONS[option.value]
                return (
                  <DropdownMenuRadioItem key={option.value} value={option.value}>
                    <Icon />
                    {option.label}
                  </DropdownMenuRadioItem>
                )
              })}
            </DropdownMenuRadioGroup>
          </DropdownMenuGroup>
          {import.meta.env.DEV && <DevIdentityGroup />}
          <DropdownMenuSeparator />
          <DropdownMenuItem disabled={signOut.isPending} closeOnClick={false} onClick={leave}>
            <IconLogOut />
            {signOut.isPending ? '正在退出…' : '退出登录'}
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}
