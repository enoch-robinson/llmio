# 组件索引

| 场景 | 首选组件 | 参考 |
| --- | --- | --- |
| 一级页面、标题操作栏、滚动正文 | [PageContainer、PageHeader、PageContent](page.tsx) | [首页](../routes/home.tsx)，列表保留独立表格滚动区 |
| 列表行与移动卡片操作 | [RowActions、ActionButton](row-actions.tsx) | [模型列表](../routes/model-providers/model-list.tsx) |
| 隐私配置与审计 | [PrivacyButton](privacy-button.tsx) | `target` 指定对象，列表用 [usePrivacyCoverage](../lib/use-privacy-coverage.ts) 提供 `summary`，`text` 仅用于详情 |
| 审计记录级别与脱敏命中明细 | [AuditOptions、AuditHits](privacy-audit.tsx) | 策略页与隐私审计抽屉，独立于 IO 日志 |
| 隐私概览与线路覆盖 | [PrivacyAnalysis、RouteCoverage](privacy-analysis.tsx) | [隐私保护](../routes/privacy.tsx) 按需加载；排行复用统计截止时间，线路覆盖取当前配置 |
| 批量保护与创建后配置 | [BatchPrivacy、PrivacyAfterCreate](privacy-setup.tsx) | [模型管理](../routes/model-providers.tsx)，使用 `withPrivacyChoice` 读取创建选项 |
| 保护预设与检测项 | [ProtectionPreset、DetectionSwitches](privacy-controls.tsx) | [全局默认](../routes/privacy.tsx) 与对象面板复用 |
| 带搜索的隐私绑定 | [PrivacyPicker](privacy-picker.tsx) | [策略编辑](../routes/privacy.tsx) |
| 通用多选筛选 | [MultiSelectFilter](multi-select-filter.tsx) | [日志](../routes/logs.tsx) |
| 单选、分段参数、页面切换 | [Select](ui/select.tsx)、[ToggleGroup](ui/toggle-group.tsx)、[Tabs](ui/tabs.tsx) | 按选项数量及是否切换视图区分 |
| 状态与计数 | [StatusMark](status-mark.tsx)、[Badge](ui/badge.tsx) | 状态同时提供文字 |
| 折叠、短提示、点击帮助 | [Collapsible](ui/collapsible.tsx)、[Tooltip](ui/tooltip.tsx)、[HelpPopover](help-popover.tsx)、[Popover](ui/popover.tsx) | 触屏需要读取的说明用 HelpPopover，见[系统配置](../routes/config.tsx) |
| 详情、编辑、危险确认 | [Sheet](ui/sheet.tsx)、[Dialog](ui/dialog.tsx)、[AlertDialog](ui/alert-dialog.tsx) | 触发器用 `asChild` |
| 加载、失败和空数据 | [状态视图](state-views.tsx)、[Skeleton](ui/skeleton.tsx) | 加载失败不要显示为空列表 |

新增通用组件时，在此表补上入口和首个调用点。尺寸、行为和验收见 [UI 约定](../../../docs/ui-design-system.md)。
