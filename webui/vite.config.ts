import path from "path"
import tailwindcss from "@tailwindcss/vite"
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react-swc'

// https://vite.dev/config/
export default defineConfig({
    plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      "@": path.resolve(__dirname, "./src"),
    },

  },
  build: {
    chunkSizeWarningLimit: 1000,
    rollupOptions: {
      output: {
        manualChunks: {
          // React 生态系统
          'react-vendor': ['react', 'react-dom', 'react-router-dom'],

          // UI 组件库
          'ui-vendor': [
            '@radix-ui/react-alert-dialog',
            '@radix-ui/react-checkbox',
            '@radix-ui/react-dialog',
            '@radix-ui/react-label',
            '@radix-ui/react-radio-group',
            '@radix-ui/react-select',
            '@radix-ui/react-slot',
            '@radix-ui/react-switch',
            '@radix-ui/react-tooltip'
          ],

          // 图表库。lucide-react 不进 vendor：它被首屏急加载组件引用，捆进来会把
          // recharts 一起拖进 entry 的 modulepreload，无图表页面也要下载解析。
          'charts-vendor': ['recharts'],

          // 表单和验证
          'form-vendor': ['react-hook-form', '@hookform/resolvers', 'zod'],

          // 工具库
          'utils-vendor': ['clsx', 'tailwind-merge', 'class-variance-authority']
        }
      }
    }
  },
  server: {
    host: "127.0.0.1",
    strictPort: true,
    proxy: Object.fromEntries(
      ["/api", "/v1", "/openai", "/anthropic", "/gemini"].map(prefix => [
        prefix, `http://127.0.0.1:${process.env.LLMIO_SERVER_PORT || "7070"}`,
      ])
    ),
  }
})
