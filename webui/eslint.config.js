import js from '@eslint/js'
import globals from 'globals'
import reactHooks from 'eslint-plugin-react-hooks'
import reactRefresh from 'eslint-plugin-react-refresh'
import tseslint from 'typescript-eslint'
import { globalIgnores } from 'eslint/config'

const rowRules = [
  {
    selector: 'JSXOpeningElement[name.name="select"]',
    message: '使用 @/components/ui/select，避免平台原生下拉菜单。',
  },
  {
    selector: 'CallExpression[callee.object.name="window"][callee.property.name="confirm"]',
    message: '使用 @/components/ui/alert-dialog。',
  },
  {
    selector: 'JSXElement[openingElement.name.name="RowActions"] JSXOpeningElement[name.name="Button"]',
    message: '行操作请使用 ActionButton，样式由 RowActions 统一控制。',
  },
  {
    selector: 'JSXOpeningElement[name.name="ActionButton"]:not(:has(JSXAttribute[name.name="label"]))',
    message: '为操作提供翻译后的 label。',
  },
]

export default tseslint.config([
  globalIgnores(['dist']),
  {
    files: ['**/*.{ts,tsx}'],
    extends: [
      js.configs.recommended,
      tseslint.configs.recommended,
      reactHooks.configs['recommended-latest'],
      reactRefresh.configs.vite,
    ],
    languageOptions: {
      ecmaVersion: 2020,
      globals: globals.browser,
    },
  },
  {
    files: ['src/{routes,components}/**/*.tsx'],
    ignores: ['src/components/ui/**', '**/*.test.tsx'],
    rules: {
      'no-restricted-syntax': ['error', ...rowRules, {
        selector: 'JSXOpeningElement[name.name="details"]',
        message: '使用 @/components/ui/collapsible。',
      }],
      'no-restricted-globals': ['error', { name: 'confirm', message: '使用 AlertDialog。' }],
    },
  },
  {
    // 保留旧的 JSON / 分布明细折叠，迁移后移除此例外。
    files: ['src/routes/decision-results.tsx', 'src/routes/log-chat.tsx'],
    rules: { 'no-restricted-syntax': ['error', ...rowRules] },
  },
  {
    // shadcn 的组件原样收在 ui/ 下，它们按设计同时导出组件与配套常量
    // （badgeVariants / buttonVariants / useFormField）。逐个拆文件只会让
    // 这个目录离上游模板越来越远，因此点名放行这三个导出，其余照旧受管。
    files: ['src/components/ui/**/*.{ts,tsx}'],
    rules: {
      'react-refresh/only-export-components': [
        'error',
        { allowExportNames: ['badgeVariants', 'buttonVariants', 'useFormField'] },
      ],
    },
  },
  {
    // 入口只挂载、不导出组件，这条规则在它身上没有意义
    files: ['src/main.tsx'],
    rules: {
      'react-refresh/only-export-components': 'off',
    },
  },
])
