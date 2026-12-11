import { fileURLToPath } from 'node:url'
import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

const entry = (file: string) => fileURLToPath(new URL(file, import.meta.url))

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: { tsconfigPaths: true },
  // vite preview 沿用这里的代理（preview.proxy 默认等于 server.proxy）。
  // 不改写 Host（changeOrigin: false；只写地址的简写会改成后端的地址）：后端没设 ARRIS_PUBLIC_ORIGIN 时，
  // 写请求的 Origin 要与 Host 一致，两者都是开发服务器的地址才过得了来源检查。
  server: { proxy: { '/api': { target: 'http://127.0.0.1:8000', changeOrigin: false } } },
  build: {
    outDir: 'dist',
    // Go 服务端读 dist/.vite/manifest.json，从 login.html 出发找出未登录时允许下载的文件。
    manifest: true,
    rolldownOptions: {
      input: { index: entry('./index.html'), login: entry('./login.html') },
      // src/fixtures 只给开发服务器上的示例身份用：正式构建里没有代码用到它们的导出（都在 import.meta.env.DEV 的分支里，
      // 构建时整段删掉），但这些模块顶层会算示例数据（MONTHS.map、refreshBalances()……），打包工具看着像有副作用就留下了。
      // 标成没有副作用，没人用就整个丢掉，示例数据不会跟着进正式产物（核对：grep '齿轮工坊' dist/assets 应当没有结果）。
      treeshake: { moduleSideEffects: [{ test: /[\\/]src[\\/]fixtures[\\/]/, sideEffects: false }] },
      // 文件名只含哈希：未登录的访客看不出这些文件里装的是什么。
      output: {
        entryFileNames: 'assets/[hash].js',
        chunkFileNames: 'assets/[hash].js',
        assetFileNames: 'assets/[hash][extname]',
      },
    },
  },
})
