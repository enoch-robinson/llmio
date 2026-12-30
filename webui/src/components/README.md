# 组件索引

| 场景 | 首选组件 | 参考 |
| --- | --- | --- |
| 一级页面、标题操作栏、滚动正文 | [PageContainer、PageHeader、PageContent](page.tsx) | [首页](../routes/home.tsx)，列表保留独立表格滚动区 |
| 列表行与移动卡片操作 | [RowActions、ActionButton](row-actions.tsx) | [模型列表](../routes/model-providers/model-list.tsx) |
| 通用多选筛选 | [MultiSelectFilter](multi-select-filter.tsx) | [日志](../routes/logs.tsx) |
| 单选、分段参数、页面切换 | [Select](ui/select.tsx)、[ToggleGroup](ui/toggle-group.tsx)、[Tabs](ui/tabs.tsx) | 按选项数量及是否切换视图区分 |
| 状态与计数 | [StatusMark](status-mark.tsx)、[Badge](ui/badge.tsx) | 状态同时提供文字 |
| 折叠、短提示、点击帮助 | [Collapsible](ui/collapsible.tsx)、[Tooltip](ui/tooltip.tsx)、[HelpPopover](help-popover.tsx)、[Popover](ui/popover.tsx) | 触屏需要读取的说明用 HelpPopover，见[系统配置](../routes/config.tsx) |
| 详情、编辑、危险确认 | [Sheet](ui/sheet.tsx)、[Dialog](ui/dialog.tsx)、[AlertDialog](ui/alert-dialog.tsx) | 触发器用 `asChild` |
| 加载、失败和空数据 | [状态视图](state-views.tsx)、[Skeleton](ui/skeleton.tsx) | 加载失败不要显示为空列表 |

新增通用组件时，在此表补上入口和首个调用点。尺寸、行为和验收见 [UI 约定](../../../docs/ui-design-system.md)。
