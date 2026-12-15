import { useEffect } from 'react'
import { toast } from 'sonner'

/**
 * 放在弹层（对话框、抽屉）的 Popup 里：弹层打开时收起已有的轻提示。手机上轻提示会盖住弹层底部的按钮；弹层里发生的事由弹层
 * 自己说，开着弹层时新弹出的轻提示照常显示。Popup 只在弹层开着时挂着，所以页面上常驻的 <ConfirmDialog open={false}> 不会误收。
 */
export function DismissToasts() {
  useEffect(() => {
    toast.dismiss()
  }, [])
  return null
}
