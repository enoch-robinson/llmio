import { fileURLToPath } from "node:url"

import react from "@vitejs/plugin-react-swc"
import { defineConfig } from "vitest/config"

export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: {
      "@": fileURLToPath(new URL("./src", import.meta.url)),
    },
  },
  test: {
    // Avoid scheduling every heavy jsdom page at once on many-core hosts.
    minWorkers: 1,
    maxWorkers: 2,
    environment: "jsdom",
    server: { deps: { inline: ["zod"] } },
    setupFiles: ["./src/test/setup.ts"],
    include: ["src/**/*.{test,spec}.{ts,tsx}"],
    coverage: {
      provider: "istanbul",
      reporter: ["text", "json-summary"],
      // 页面能渲染不代表解析、筛选或计费正确，因此对这些逻辑要求分支全覆盖。
      // 页面按加载、空、错误和有数据等状态验证；lib/api/ 的公共请求和特殊契约由 api.test.ts 验证。
      include: [
        "src/lib/palette.ts",
        "src/lib/chat-io/*.ts",
        "src/lib/format.ts",
        "src/lib/theme.ts",
        "src/lib/utils.ts",
        "src/lib/quota.ts",
        "src/lib/analytics.ts",
        "src/lib/logs.ts",
        "src/lib/logs-columns.ts",
        // 旧版刷新档位失效时必须关闭自动刷新，不能在界面无选项时继续发请求。
        "src/lib/prefs.ts",
        // 时段边界和重叠校验须与后端 validatePeakPricing 一致。
        "src/lib/peak.ts",
        "src/utils/**/*.ts",
        "src/hooks/**/*.ts",
        "src/stores/**/*.ts",
        "src/components/theme-provider.tsx",
      ],
      exclude: ["src/**/*.test.{ts,tsx}", "src/test/**"],
      thresholds: {
        statements: 100,
        branches: 100,
        functions: 100,
        lines: 100,
      },
    },
  },
})
