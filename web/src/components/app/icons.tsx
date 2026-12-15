import { cn } from 'cn'
import type * as React from 'react'

/*
 * 应用自己的图标：照搬版式稿的线条图标（16×16 视框、1.6px 线、圆头圆角），导航和顶栏用它们，
 * 保证和稿子一模一样。稿子里没有的几个（年终结算、通知设置、主题、退出……）按同样的规格补画。
 * 都是装饰：默认 aria-hidden，需要说明的地方由旁边的文字或按钮的 aria-label 说。
 * shadcn 基础组件里的 lucide 图标由 app.tsx 的 LucideProvider 调成同样的线宽。
 */

type IconProps = React.SVGProps<SVGSVGElement>

function Icon({ className, children, ...props }: IconProps) {
  return (
    <svg
      viewBox="0 0 16 16"
      fill="none"
      stroke="currentColor"
      strokeWidth={1.6}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden
      focusable="false"
      className={cn('size-4 shrink-0', className)}
      {...props}
    >
      {children}
    </svg>
  )
}

export function IconOverview(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M2.5 2.5h4.5v4.5H2.5zM9 2.5h4.5v4.5H9zM2.5 9h4.5v4.5H2.5zM9 9h4.5v4.5H9z" />
    </Icon>
  )
}

export function IconFlow(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M2 13.5h12M3.5 10.5l3-3.5 2.5 2 3.5-5" />
    </Icon>
  )
}

export function IconComponents(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M8 1.8l5.5 3v6.4L8 14.2l-5.5-3V4.8zM2.5 4.8L8 7.8l5.5-3M8 7.8v6.4" />
    </Icon>
  )
}

export function IconCalendar(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M2.5 3.5h11v10h-11zM2.5 6.5h11M5.5 2v3M10.5 2v3" />
    </Icon>
  )
}

export function IconYearEnd(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M2.5 3.5h11v10h-11zM2.5 6.5h11M5.5 2v3M10.5 2v3M5.6 10.1l1.6 1.5 3.2-3.2" />
    </Icon>
  )
}

export function IconPayments(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M2 4.5h12v8H2zM2 7.5h12M4.5 10.5h2.5" />
    </Icon>
  )
}

export function IconMembers(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M6 7.5a2.5 2.5 0 1 0 0-5 2.5 2.5 0 0 0 0 5zM1.5 13.5c.4-2.4 2.2-3.8 4.5-3.8s4.1 1.4 4.5 3.8M11 2.8a2.4 2.4 0 0 1 0 4.5M12.2 9.9c1.3.5 2.1 1.7 2.3 3.6" />
    </Icon>
  )
}

export function IconUpload(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M8 10.5V2.5M4.8 5.5L8 2.3l3.2 3.2M2.5 10.5v3h11v-3" />
    </Icon>
  )
}

export function IconPromotion(props: IconProps) {
  return (
    <Icon {...props}>
      <rect x="1.5" y="2.5" width="13" height="11" rx="2" />
      <path d="m2 11 3.5-3.5 3 3L11 8l3 3" />
      <circle cx="10.8" cy="5.7" r=".7" />
    </Icon>
  )
}

export function IconKey(props: IconProps) {
  return (
    <Icon {...props}>
      <circle cx="10.5" cy="5.5" r="3" />
      <path d="M8.3 7.7L2.5 13.5M4.5 11.5l1.8 1.8M6.5 9.5l1.5 1.5" />
    </Icon>
  )
}

export function IconSync(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M13.5 8a5.5 5.5 0 0 1-9.6 3.6M2.5 8a5.5 5.5 0 0 1 9.6-3.6M12.3 1.8v2.8H9.5M3.7 14.2v-2.8h2.8" />
    </Icon>
  )
}

export function IconShield(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M8 1.8l5 1.8v4c0 3.1-2 5.4-5 6.6-3-1.2-5-3.5-5-6.6v-4z" />
    </Icon>
  )
}

export function IconAudit(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M5.5 4h8M5.5 8h8M5.5 12h8M2.5 4h.01M2.5 8h.01M2.5 12h.01" />
    </Icon>
  )
}

export function IconMegaphone(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M2.5 6.3v3.4h2.2l4.3 3V3.3l-4.3 3zM11.2 6a2.6 2.6 0 0 1 0 4M12.9 4.3a5 5 0 0 1 0 7.4" />
    </Icon>
  )
}

/** 团队信息：一面小旗。 */
export function IconFlag(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M3.5 14V2.5M3.5 3h8.7l-2 2.75 2 2.75H3.5" />
    </Icon>
  )
}

export function IconSearch(props: IconProps) {
  return (
    <Icon {...props}>
      <circle cx="7" cy="7" r="4.2" />
      <path d="M10.2 10.2l3.3 3.3" />
    </Icon>
  )
}

export function IconBell(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M4 11V7.2a4 4 0 0 1 8 0V11l1.2 1.5H2.8zM6.5 14h3" />
    </Icon>
  )
}

export function IconChevronDown(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M4 6l4 4 4-4" />
    </Icon>
  )
}

export function IconChevronLeft(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M10 4L6 8l4 4" />
    </Icon>
  )
}

export function IconChevronRight(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M6 4l4 4-4 4" />
    </Icon>
  )
}

export function IconArrowLeft(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M13 8H3M7 4L3 8l4 4" />
    </Icon>
  )
}

export function IconCheck(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M3.5 8.5l3 3 6-6.5" />
    </Icon>
  )
}

export function IconMenu(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M2.5 4h11M2.5 8h11M2.5 12h11" />
    </Icon>
  )
}

export function IconUser(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M8 8a2.8 2.8 0 1 0 0-5.6A2.8 2.8 0 0 0 8 8zM2.8 13.8c.5-2.6 2.6-4.1 5.2-4.1s4.7 1.5 5.2 4.1" />
    </Icon>
  )
}

/** 设置 · 工具：两根滑杆。 */
export function IconSettings(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M2.5 4.8h5.6M11.6 4.8h1.9M2.5 11.2h1.9M7.9 11.2h5.6" />
      <circle cx="9.85" cy="4.8" r="1.75" />
      <circle cx="6.15" cy="11.2" r="1.75" />
    </Icon>
  )
}

export function IconLogOut(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M6.5 2.5h-3v11h3M10 5l3 3-3 3M13 8H6.5" />
    </Icon>
  )
}

export function IconSun(props: IconProps) {
  return (
    <Icon {...props}>
      <circle cx="8" cy="8" r="2.8" />
      <path d="M8 1.5V3M8 13v1.5M1.5 8H3M13 8h1.5M3.4 3.4l1.1 1.1M11.5 11.5l1.1 1.1M3.4 12.6l1.1-1.1M11.5 4.5l1.1-1.1" />
    </Icon>
  )
}

export function IconMoon(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M13.2 9.6A5.5 5.5 0 1 1 6.4 2.8a4.4 4.4 0 0 0 6.8 6.8z" />
    </Icon>
  )
}

export function IconMonitor(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M2 3h12v8H2zM5.5 14h5M8 11v3" />
    </Icon>
  )
}

export function IconSwap(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M2.5 5.5h10M10 3l2.5 2.5L10 8M13.5 10.5h-10M6 8l-2.5 2.5L6 13" />
    </Icon>
  )
}

export function IconLock(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M3.8 7.2h8.4v6.3H3.8zM5.6 7.2V5.1a2.4 2.4 0 0 1 4.8 0v2.1" />
    </Icon>
  )
}

export function IconAlert(props: IconProps) {
  return (
    <Icon {...props}>
      <circle cx="8" cy="8" r="6" />
      <path d="M8 4.9v3.6M8 11.1h.01" />
    </Icon>
  )
}

export function IconInbox(props: IconProps) {
  return (
    <Icon {...props}>
      <path d="M2 9.5l1.8-5.5h8.4L14 9.5v4H2zM2 9.5h3.5l.8 1.6h3.4l.8-1.6H14" />
    </Icon>
  )
}

export function IconCompass(props: IconProps) {
  return (
    <Icon {...props}>
      <circle cx="8" cy="8" r="6" />
      <path d="M10.4 5.6L9.1 9.1 5.6 10.4l1.3-3.5z" />
    </Icon>
  )
}
