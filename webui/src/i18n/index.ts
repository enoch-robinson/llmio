import i18n from 'i18next';
import { initReactI18next } from 'react-i18next';
import LanguageDetector from 'i18next-browser-languagedetector';

// zh-CN 是回退语言，始终随入口打包，保证回退与首屏同步可用。
import zhCNCommon from './locales/zh-CN/common.json';
import zhCNLayout from './locales/zh-CN/layout.json';
import zhCNHome from './locales/zh-CN/home.json';
import zhCNQuickstart from './locales/zh-CN/quickstart.json';
import zhCNLogin from './locales/zh-CN/login.json';
import zhCNProviders from './locales/zh-CN/providers.json';
import zhCNModels from './locales/zh-CN/models.json';
import zhCNLogs from './locales/zh-CN/logs.json';
import zhCNAuthKeys from './locales/zh-CN/auth-keys.json';
import zhCNConfig from './locales/zh-CN/config.json';
import zhCNCompare from './locales/zh-CN/compare.json';
import zhCNQuota from './locales/zh-CN/quota.json';
import zhCNAnalytics from './locales/zh-CN/analytics.json';
import zhCNPeak from './locales/zh-CN/peak.json';
import zhCNPrivacy from './locales/zh-CN/privacy.json';

export const SUPPORTED_LANGUAGES = [
  { code: 'zh-CN', label: '简体中文' },
  { code: 'zh-TW', label: '繁體中文' },
  { code: 'en-US', label: 'English' },
] as const;

export type SupportedLanguage = typeof SUPPORTED_LANGUAGES[number]['code'];

type LazyLanguage = Exclude<SupportedLanguage, 'zh-CN'>;
type LocaleBundle = Record<string, Record<string, unknown>>;

const lazyLoaders: Record<LazyLanguage, () => Promise<{ default: LocaleBundle }>> = {
  'zh-TW': () => import('./locale-zh-TW'),
  'en-US': () => import('./locale-en-US'),
};

const bundleCache = new Map<LazyLanguage, Promise<LocaleBundle>>();

function loadBundle(language: LazyLanguage): Promise<LocaleBundle> {
  const cached = bundleCache.get(language);
  if (cached) return cached;
  const pending = lazyLoaders[language]()
    .then((mod) => mod.default)
    .catch((error: unknown) => {
      // 失败不缓存，之后切到该语言或重试仍有机会重新加载
      bundleCache.delete(language);
      throw error;
    });
  bundleCache.set(language, pending);
  return pending;
}

/**
 * 按语言拆分的资源加载器。
 *
 * 非当前语言不再随入口静态打包：只有切到该语言（或回退到它）时才会
 * 下载并注册对应语言包。zh-CN 已经内联在 resources 里，backend 不会重复请求。
 */
const lazyBackend = {
  type: 'backend' as const,
  init() {},
  read(
    language: string,
    namespace: string,
    callback: (error: Error | null, data?: Record<string, unknown> | null) => void,
  ) {
    if (!(language in lazyLoaders)) {
      callback(null, null);
      return;
    }
    loadBundle(language as LazyLanguage)
      .then((bundle) => callback(null, bundle[namespace] ?? null))
      .catch((error: unknown) =>
        callback(error instanceof Error ? error : new Error(String(error))),
      );
  },
};

/**
 * 按现有 detection 配置（localStorage → navigator）同步挑出首个候选语言。
 *
 * 显式把结果传给 init，一是让首屏在挂载前就能等待当前语言包就绪，
 * 二是避免初始化加载与测试中的 changeLanguage 竞争 languageChanged 事件。
 */
function detectInitialLanguage(): string {
  try {
    const stored = typeof window !== 'undefined'
      ? window.localStorage.getItem('llmio-language')
      : null;
    if (stored) return stored;
  } catch {
    // 存储不可用时回退到 navigator
  }
  if (typeof navigator !== 'undefined') {
    const nav = navigator as Navigator & { userLanguage?: string };
    const candidates = [
      ...(nav.languages ?? []),
      nav.userLanguage,
      nav.language,
    ];
    const first = candidates.find((value) => typeof value === 'string' && value.length > 0);
    if (first) return first;
  }
  return 'zh-CN';
}

i18n.on('languageChanged', (language) => {
  if (typeof document !== 'undefined') {
    document.documentElement.lang = i18n.resolvedLanguage ?? language;
  }
});

export const i18nReady = i18n
  .use(LanguageDetector)
  .use(lazyBackend)
  .use(initReactI18next)
  .init({
    lng: detectInitialLanguage(),
    resources: {
      'zh-CN': {
        common: zhCNCommon,
        layout: zhCNLayout,
        home: zhCNHome,
        quickstart: zhCNQuickstart,
        login: zhCNLogin,
        providers: zhCNProviders,
        models: zhCNModels,
        logs: zhCNLogs,
        'auth-keys': zhCNAuthKeys,
        config: zhCNConfig,
        compare: zhCNCompare,
        quota: zhCNQuota,
        analytics: zhCNAnalytics,
        peak: zhCNPeak,
        privacy: zhCNPrivacy,
      },
    },
    partialBundledLanguages: true,
    fallbackLng: 'zh-CN',
    defaultNS: 'common',
    ns: ['common', 'layout', 'home', 'quickstart', 'login', 'providers', 'models', 'logs', 'auth-keys', 'config', 'compare', 'quota', 'analytics', 'peak', 'privacy'],
    detection: {
      order: ['localStorage', 'navigator'],
      lookupLocalStorage: 'llmio-language',
      caches: ['localStorage'],
    },
    interpolation: {
      escapeValue: false,
    },
  });

export default i18n;

// ── TypeScript type augmentation ─────────────────────────────────────────────
// Pointing all namespaces at zh-CN as the source of truth gives full
// key-autocomplete and compile-time typo detection via useTranslation().
declare module 'i18next' {
  interface CustomTypeOptions {
    defaultNS: 'common';
    resources: {
      common: typeof zhCNCommon;
      layout: typeof zhCNLayout;
      home: typeof zhCNHome;
      quickstart: typeof zhCNQuickstart;
      login: typeof zhCNLogin;
      providers: typeof zhCNProviders;
      models: typeof zhCNModels;
      logs: typeof zhCNLogs;
      'auth-keys': typeof zhCNAuthKeys;
      config: typeof zhCNConfig;
      compare: typeof zhCNCompare;
      quota: typeof zhCNQuota;
      analytics: typeof zhCNAnalytics;
      peak: typeof zhCNPeak;
      privacy: typeof zhCNPrivacy;
    };
  }
}
