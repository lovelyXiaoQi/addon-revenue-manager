// 登录页入口：只能引用 src/login/ 和 components/ui 里的基础控件，绝不能引用应用代码
// （Go 服务端按 manifest 从 login.html 出发放行文件，引用了应用代码就等于把页面清单公开）。
// 加了新的基础控件要同时加进 login.css 的 @source，否则它的样式不会出现在登录页的 CSS 里。
import { LucideProvider } from 'lucide-react'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'

import { LoginApp } from './login-app'
import './login.css'

const root = document.getElementById('root')
if (root) {
  createRoot(root).render(
    <StrictMode>
      {/* 图标线宽与应用一致（16px 图标上 1.6px） */}
      <LucideProvider strokeWidth={2.4}>
        <LoginApp />
      </LucideProvider>
    </StrictMode>,
  )
}
