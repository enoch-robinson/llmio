# LLMIO 管理台

从仓库根执行 `make doctor`、`make setup`，然后用 `make dev` 开发或 `make preview` 查看一次性演示。浏览器打开 <http://127.0.0.1:5173/>。分开启动、端口和数据库隔离见[开发指南](../wiki/Development.md)。

## 按改动定位

| 任务 | 入口 | 先验证什么 |
|---|---|---|
| 新页面或导航 | [路由](src/App.tsx)、[外壳](src/routes/layout.tsx)、[组件索引](src/components/README.md) | 直接访问、键盘导航、窄屏 |
| 修改请求 | [请求基础](src/lib/api/request.ts)、[领域模块](src/lib/api/)、[兼容导出](src/lib/api.ts) | 请求方法、字段省略与错误；别把失败当空结果 |
| 模型与关联 | [页面](src/routes/model-providers.tsx)、[关联读取和状态](src/routes/model-providers/use-associations.ts) | A → B → A 乱序、写入后刷新、批量计数 |
| 提供商 | [草稿](src/routes/providers/use-provider-form.ts)、[编辑窗口](src/routes/providers/provider-form-dialog.tsx) | 模板晚到、保存失败、关闭后焦点 |
| 配置 | [配置项](src/routes/config/ConfigRow.tsx)、[维护操作](src/routes/compression-card.tsx) | 空值、读取失败和部分成功要分开；轮询不能重置草稿 |
| 第一次调用 | [首页引导](src/routes/home/HomeEmpty.tsx)、[快速开发](src/routes/quickstart.tsx) | 无历史与筛选无结果、密钥切换、无可用模型 |

## 验证

在 `webui/` 执行 `bun run test src/routes/model-providers.test.tsx` 这类定向测试（Vitest，不是 `bun test`）。再按需运行 `bun run lint:changed`、`bun run typecheck`。本地增量分流见[检查说明](../docs/commit-check.md)。

交互和文案按 [管理台规则](AGENTS.md) 与 [UI 约定](../docs/ui-design-system.md) 验收。`src/i18n/locales/en/` 对应界面语言 `en-US`。不要用组件测试代替浏览器中的焦点、布局和滚动验证。
