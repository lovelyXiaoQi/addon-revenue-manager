import { CircleAlertIcon, CircleCheckIcon, InfoIcon, LoaderCircleIcon, TriangleAlertIcon, XIcon } from 'lucide-react'
import { Toaster as Sonner, type ToasterProps } from 'sonner'

/*
 * 轻提示（sonner）。外观全部用令牌：不用 sonner 自带的配色，图标带颜色、文字始终是正文色
 * （状态不只靠颜色：成功、失败各有图标，文字本身也说清楚了结果）。
 * 弹出提示用 sonner 的 toast()：toast.success('已保存')、toast.error(errorMessage(e))。
 * 位置由 app.tsx 按宽度给（手机宽度下在顶部）；弹层打开时收起已有的提示（ui/dismiss-toasts）。
 */
function Toaster({ theme, ...props }: ToasterProps) {
  return (
    <Sonner
      theme={theme}
      position="bottom-right"
      gap={8}
      visibleToasts={4}
      containerAriaLabel="通知"
      icons={{
        success: <CircleCheckIcon aria-hidden className="size-4 text-ok" />,
        info: <InfoIcon aria-hidden className="size-4 text-ink2" />,
        warning: <TriangleAlertIcon aria-hidden className="size-4 text-warn" />,
        error: <CircleAlertIcon aria-hidden className="size-4 text-bad" />,
        loading: <LoaderCircleIcon aria-hidden className="size-4 animate-spin text-ink2" />,
        close: <XIcon aria-hidden className="size-3.5" />,
      }}
      toastOptions={{
        unstyled: true,
        classNames: {
          toast:
            'flex w-(--width) items-start gap-2.5 rounded-lg border border-line2 bg-surf px-3.5 py-3 text-base text-ink shadow-overlay font-sans',
          // relative + 定宽：toast.loading 的转圈被 sonner 包在绝对定位的 .sonner-loader 里，要以这个格子为准居中
          icon: 'relative mt-0.5 flex size-4 shrink-0',
          content: 'flex min-w-0 flex-1 flex-col gap-0.5',
          title: 'font-medium leading-snug',
          description: 'text-sm text-ink2',
          actionButton:
            'ml-2 h-7 shrink-0 rounded-md border border-brandhov bg-brand px-2.5 text-sm font-medium text-brandink hover:bg-brandhov',
          cancelButton: 'ml-2 h-7 shrink-0 rounded-md border border-line2 bg-surf px-2.5 text-sm text-ink hover:bg-hover',
          closeButton:
            'absolute top-2 right-2 grid size-6 place-items-center rounded-md text-ink3 hover:bg-hover hover:text-ink',
        },
      }}
      {...props}
    />
  )
}

export { Toaster }
