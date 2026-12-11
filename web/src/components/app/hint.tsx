import { cn } from 'cn'
import type * as React from 'react'

import { IconLock } from '@/components/app/icons'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'

import { useToggleTip } from './use-toggle-tip'

/**
 * 悬停、键盘聚焦出现浮层，Esc 收起；触屏上点一下出现、再点收起（点按钮切换）。
 * 图标 16px 以内，命中区桌面 24px、触屏 44px（按钮本身是命中区，图标居中）。
 */
function ToggleTip({ label, icon, className, children }: { label: string; icon: React.ReactNode; className?: string; children: React.ReactNode }) {
  const tip = useToggleTip()
  return (
    <Tooltip open={tip.open} onOpenChange={tip.onOpenChange}>
      <TooltipTrigger
        closeOnClick={false}
        render={
          <button
            type="button"
            aria-label={label}
            {...tip.trigger}
            className={cn(
              'group/hint -m-1 inline-grid size-6 shrink-0 place-items-center rounded-full align-middle text-ink3 hover:text-ink pointer-coarse:-m-3.5 pointer-coarse:size-11',
              className,
            )}
          />
        }
      >
        {icon}
      </TooltipTrigger>
      <TooltipContent className="max-w-72">{children}</TooltipContent>
    </Tooltip>
  )
}

/**
 * 悬停才出现的说明（「?」图标）。只放：被截断的全称、完整时间，同名指标的口径，难以从数据推知的禁用原因。
 * 每处一个事实，建议不超过 32 个字。数据、输入错误、金额影响、恢复码保存、主要操作不能只靠它。
 * label 是按钮的可读名字（读屏软件读它），children 是浮层里的内容。
 */
export function Hint({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <ToggleTip
      label={label}
      icon={
        <span
          aria-hidden
          className="grid size-4 place-items-center rounded-full border border-line2 text-[10px] leading-none group-hover/hint:border-ink3"
        >
          ?
        </span>
      }
    >
      {children}
    </ToggleTip>
  )
}

/**
 * 被禁用、只读的输入为什么改不了（锁图标）：全站被锁住的输入都用它，放在标签后面或那一行的末尾。
 * reason 只写事实短词（「不能改自己的」「建好后不能改」「超出你的权限：…」），不在页面上常驻说明。
 * 读屏读「what：reason」（what 是被锁住的是什么，省略时只读原因）。
 */
export function LockHint({ reason, what, className }: { reason: string; what?: string; className?: string }) {
  return (
    <ToggleTip label={what ? `${what}：${reason}` : reason} icon={<IconLock aria-hidden className="size-3.5" />} className={className}>
      {reason}
    </ToggleTip>
  )
}
