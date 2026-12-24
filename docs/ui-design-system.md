# 管理台 UI 约定

## 间距与圆角

- [样式令牌](../webui/src/index.css) 以默认根字号的 6px 为单位，3px 用于紧密内缩。`--space-tight`（6）用于图标与文字，`--space-related`（12）用于同组控件，`--space-inset`（18）用于卡片，`--space-block`（24）用于页面；36、48 留给需要更强分隔的区域。不重定义 Tailwind 的 `--spacing`。
- 页面留白由外壳统一提供，窄屏 12px、桌面 24px；不要在 `PageContainer` 里重复加。卡片由父级决定 `--card-inset`（窄屏 12px、640px 起 18px），标题、正文和底部共用这条边线。全宽列表、分隔行可以取消正文内边距，由行接管。
- 常规控件高度 30 / 36 / 42px，列表图标操作遵循下方独立规格。控件、卡片、弹窗的圆角分别为 9 / 12 / 18px。紧贴外框的标签、菜单项按 `max(0, 外半径 − 边框 − 内边距)` 取内半径。例如有 1px 边框的分段控件留 2px 内边距，无边框的标签栏留 3px，二者内半径均为 6px。不要对独立内容卡片逐层扣减半径。
- 支持 `corner-shape` 时启用 `squircle`，不支持时用普通圆角。分段控件和标签栏的外框、选项及移动背景使用相同曲线，仅按内缩调整半径。菜单项单独补偿对角间距。圆形、胶囊形和图表标记保留原形状。

- 全宽 `Panel` 列表正文用 `p-0`。桌面将 `panel-table` 放在 `Table` 上，仅首尾单元格对齐标题；手机将 `panel-rows` 放在直接包裹各行的滚动层上，行用 `py-3`，首尾由容器消除重复留白。
- 自定义单选按钮组用 `segment-frame` 包裹直接子元素 `[role=radio]`，由外框统一控制内缩与曲率。独立手写面板用 `inset-surface` 配合圆角类启用连续圆角，不改变圆形标记。

## 列表操作

在页面内声明一个按对象渲染的函数，桌面和移动布局调用同一个函数。按使用顺序排列 DOM，键盘顺序与视觉顺序一致。用对象类型和已翻译的动作名描述操作；在 Radix 弹层触发器中直接复用按钮。

```tsx
<RowActions>
  <ActionButton action="edit" label={t('common:actions.edit')} onClick={() => edit(item)} />
  <ActionButton action="delete" label={t('common:actions.delete')} onClick={() => askDelete(item)} />
</RowActions>
```

- 标准栏使用 32px 描边按钮。高密度的请求日志用 `compact` 整组切换到 28px 无边框按钮。`Button` 原有的 `icon` 保持 36px。样式入口是 [row-actions.tsx](../webui/src/components/row-actions.tsx) 和 [Button](../webui/src/components/ui/button.tsx)。
- 优先编辑或详情，其次关联和列表，删除在最后。密钥、模型和提供商使用独立隐私状态列：在列表调用一次 `usePrivacyCoverage`，将 `summary={coverage(item.ID)}` 传给 `PrivacyButton`。请求日志的隐私审计排在详情和 IO 之后。删除使用危险色图标，最终确认用明确的动作名称。空间不足时优先让操作组换到下一行；在操作数量继续增加时再引入更多菜单。
- `label` 必填，默认兼作提示；`hint` 可以说明禁用原因。操作栏拦截行点击，不要在路由里为每个按钮重复写。按钮触发抽屉或确认框时，避免嵌套 button。
- 在 `webui/eslint.config.js` 中维护可自动检查的限制；已有原生折叠的例外仅限两个旧页面。产品语义、危险操作排序、长翻译和焦点返回仍需交互验证。

## 验收

在桌面用鼠标点击、在 390px 移动端用触屏点选，确认选中态用勾选标记、底色或文字区分，不新增高亮边框、描边、`ring`、阴影或外发光。普通边框保持不变。用键盘切换焦点时，`focus-visible` 提示应随焦点移动，不留在已选项上；`aria-invalid` 错误提示应独立保留。

在 390px 和桌面宽度检查同一条记录。检查同组按钮等高、同序、名称可读，长对象名不挤掉操作栏。用 Tab 和 Enter 打开弹层，Esc 退出后检查焦点；在可点击行内操作时确认没有触发行跳转。浅色和深色下检查危险操作、禁用和焦点状态。修改公共组件时至少验证一个标准栏和一个紧凑栏。
