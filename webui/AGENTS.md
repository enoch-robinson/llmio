# 管理台改动

- 新增界面或控件时，先按用途查 [组件索引](src/components/README.md)。涉及列表操作、弹层或视觉规格时，按 [UI 约定](../docs/ui-design-system.md) 验收。
- 表格与移动卡片共享同一个 `renderActions`。行内操作用 `RowActions` 和 `ActionButton`，按“常用 → 关联 → 扩展 → 删除”排列。隐私配置用独立状态列，日志审计放在详情和 IO 之后。操作图标和尺寸在公共组件维护。
- 用 `src/index.css` 的语义色、Lucide 图标和 `components/ui` 控件。用户可见文本、可访问名称、提示同步更新 `zh-CN`、`zh-TW`、`en`。
- 在 `webui/` 执行 `pnpm run lint`、受影响的 `pnpm test <文件>` 和 `pnpm run build`。改动交互时验证桌面和窄屏；报告未验证的关键状态。
