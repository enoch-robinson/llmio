import { PageContainer, PageHeader, PageContent } from "@/components/page"
import { useState, useEffect, useCallback } from 'react';
import { useTranslation } from 'react-i18next';
import { zodResolver } from '@hookform/resolvers/zod';
import { useForm } from 'react-hook-form';
import { z } from 'zod';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form';
import Loading from '@/components/loading';
import { ErrorState, ListSkeleton } from '@/components/state-views';
import { AlertTriangle, Loader2 } from 'lucide-react';
import { Card } from '@/components/ui/card';
import { Switch } from '@/components/ui/switch';
import { HelpPopover } from '@/components/help-popover';
import { useDialogReturnFocus } from '@/hooks/use-dialog-return-focus';
import { configAPI, type AnthropicCountTokens, type LogCleanupPolicy, type LogCleanupRecord, getCleanupHistory, testCountTokens } from '@/lib/api';
import { PeakCalendarCard } from '@/routes/peak-calendar';
import { CompressionCard } from '@/routes/compression-card';
import { ModelAutofillCard } from '@/routes/model-autofill-card';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import { toast } from 'sonner';

const anthropicConfigSchema = z.object({
  base_url: z.string().min(1),
  api_key: z.string().min(1),
  version: z.string().min(1),
});

type AnthropicConfigForm = z.infer<typeof anthropicConfigSchema>;

const logCleanupConfigSchema = z.object({
  enabled: z.boolean(),
  retention_days: z.number().min(1),
});

type LogCleanupConfigForm = z.infer<typeof logCleanupConfigSchema>;

const defaultLogCleanupConfig: LogCleanupPolicy = {
  enabled: false,
  retention_days: 30,
};

/** 只取安全的主机名，不带协议、路径、查询参数或凭据。 */
function safeHostname(baseUrl?: string): string | null {
  if (!baseUrl) return null;
  try {
    const url = new URL(baseUrl);
    if (url.protocol !== 'http:' && url.protocol !== 'https:') return null;
    return url.host || null;
  } catch {
    return null;
  }
}

export default function ConfigPage() {
  const { t } = useTranslation(['config', 'common']);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [anthropicOpen, setAnthropicOpen] = useState(false);
  const [logCleanupOpen, setLogCleanupOpen] = useState(false);
  const [anthropicConfig, setAnthropicConfig] = useState<AnthropicCountTokens | null>(null);
  const [logCleanupConfig, setLogCleanupConfig] = useState<LogCleanupPolicy>(defaultLogCleanupConfig);
  const [testing, setTesting] = useState(false);
  const [historyOpen, setHistoryOpen] = useState(false);
  const dialogFocus = useDialogReturnFocus();
  const [history, setHistory] = useState<LogCleanupRecord[]>([]);
  const [historyLoading, setHistoryLoading] = useState(false);
  const [historyError, setHistoryError] = useState<string | null>(null);
  const [historyPage, setHistoryPage] = useState(1);
  const [historyTotal, setHistoryTotal] = useState(0);

  const anthropicForm = useForm<AnthropicConfigForm>({
    resolver: zodResolver(anthropicConfigSchema),
    defaultValues: {
      base_url: '',
      api_key: '',
      version: '2023-06-01',
    },
  });

  const logCleanupForm = useForm<LogCleanupConfigForm>({
    resolver: zodResolver(logCleanupConfigSchema),
    defaultValues: defaultLogCleanupConfig,
  });

  /**
   * 读取现有配置。
   *
   * 两种"没有配置"要分开：某个 key 不存在时后端返回 200 + 空 value，这是正常的
   * 新装状态，界面照旧说"未配置"即可；而请求失败（或存进去的 JSON 坏了）是另一回事
   * ——那时界面上的"未配置"是在替一个未知状态作断言。原先两者共用同一个 catch
   * 且都不出声，等于把失败说成了"没配过"。
   *
   * 这里不把整页换成失败态：编辑与保存本身不依赖这次读取，因此失败只作提示——
   * 但必须说清"下面显示的可能不是已保存的值"，并把两项的状态显示为未知而非默认值。
   */
  const loadConfig = useCallback(async () => {
    try {
      setLoading(true);
      setLoadError(null);
      const [anthropicResponse, logCleanupResponse] = await Promise.all([
        configAPI.getConfig('anthropic_count_tokens'),
        configAPI.getConfig('log_cleanup_policy'),
      ]);

      if (anthropicResponse.value) {
        const nextAnthropicConfig = JSON.parse(anthropicResponse.value) as AnthropicCountTokens;
        setAnthropicConfig(nextAnthropicConfig);
      } else {
        setAnthropicConfig(null);
      }

      if (logCleanupResponse.value) {
        const nextLogCleanupConfig = {
          ...defaultLogCleanupConfig,
          ...(JSON.parse(logCleanupResponse.value) as Partial<LogCleanupPolicy>),
        };
        setLogCleanupConfig(nextLogCleanupConfig);
      } else {
        setLogCleanupConfig(defaultLogCleanupConfig);
      }
    } catch (error) {
      console.error('Failed to load config:', error);
      setLoadError(error instanceof Error ? error.message : String(error));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadConfig();
  }, [loadConfig]);

  const openAnthropicDialog = () => {
    anthropicForm.reset({
      base_url: anthropicConfig?.base_url || 'https://api.anthropic.com/v1',
      api_key: anthropicConfig?.api_key || '',
      version: anthropicConfig?.version || '2023-06-01',
    });
    setAnthropicOpen(true);
  };

  const openLogCleanupDialog = () => {
    logCleanupForm.reset(logCleanupConfig);
    setLogCleanupOpen(true);
  };

  const testConfig = async () => {
    try {
      setTesting(true);
      await testCountTokens();
      toast.success(t('toast.test_success'));
    } catch (error) {
      console.error('Config test failed:', error);
      const errorMessage = error instanceof Error ? error.message : String(error);
      toast.error(t('toast.test_failed', { message: errorMessage }));
    } finally {
      setTesting(false);
    }
  };

  const onSubmitAnthropic = async (values: AnthropicConfigForm) => {
    try {
      await configAPI.updateConfig('anthropic_count_tokens', values);
      setAnthropicConfig(values);
      toast.success(t('toast.save_success'));
      setAnthropicOpen(false);
    } catch (error) {
      console.error('Failed to save config:', error);
      toast.error(t('toast.save_failed'));
    }
  };

  const onSubmitLogCleanup = async (values: LogCleanupConfigForm) => {
    try {
      await configAPI.updateConfig('log_cleanup_policy', values);
      setLogCleanupConfig(values);
      toast.success(t('toast.save_success'));
      setLogCleanupOpen(false);
    } catch (error) {
      console.error('Failed to save log cleanup config:', error);
      toast.error(t('toast.save_failed'));
    }
  };

  const fetchHistory = async (page: number = 1) => {
    try {
      setHistoryLoading(true);
      setHistoryError(null);
      const response = await getCleanupHistory({ page, page_size: 10 });
      setHistory(response.data);
      setHistoryTotal(response.total);
      setHistoryPage(response.page);
    } catch (error) {
      // 同样不能静默：失败之后这张表会说"暂无数据"，而那是一句关于
      // 服务端事实的断言，不该由一次失败的请求替它说
      console.error('Failed to load cleanup history:', error);
      setHistoryError(error instanceof Error ? error.message : String(error));
    } finally {
      setHistoryLoading(false);
    }
  };

  const anthropicConfigured = Boolean(
    anthropicConfig?.base_url && anthropicConfig?.api_key && anthropicConfig?.version
  );
  const anthropicHost = anthropicConfigured ? safeHostname(anthropicConfig?.base_url) : null;
  const anthropicSummary = loadError
    ? t('load_unknown')
    : anthropicConfigured
      ? anthropicHost
        ? t('anthropic.configured_host', { host: anthropicHost })
        : t('anthropic.configured')
      : t('anthropic.not_configured');

  const logCleanupSummary = loadError
    ? t('load_unknown')
    : logCleanupConfig.enabled
      ? `${t('log_cleanup.enabled_on')} · ${t('log_cleanup.retention_days_value', { days: logCleanupConfig.retention_days })}`
      : t('log_cleanup.enabled_off');

  if (loading) {
    return <Loading message={t('common:loading')} />;
  }

  return (
    <PageContainer>
      <PageHeader title={t('title')} />
      {loadError ? (
        <div className="inset-surface flex flex-wrap items-start gap-1.5 rounded-md border border-status-warning/40 bg-status-warning/5 px-3 py-1.5">
          <AlertTriangle className="mt-0.5 size-4 shrink-0 text-status-warning-ink" aria-hidden="true" />
          <div className="min-w-0 flex-1 space-y-0.5">
            <p className="text-sm font-medium text-status-warning-ink">{t('load_failed')}</p>
            <p className="text-xs text-muted-foreground">{t('load_failed_hint')}</p>
            <p className="reading break-all text-xs text-muted-foreground">{loadError}</p>
          </div>
          <Button variant="outline" size="sm" onClick={() => void loadConfig()}>
            {t('retry')}
          </Button>
        </div>
      ) : null}

      <PageContent className="space-y-(--space-block)">
        <section className="space-y-3" aria-labelledby="config-group-billing">
          <h2 id="config-group-billing" className="text-sm font-semibold">{t('groups.billing')}</h2>
          <Card className="gap-0 overflow-hidden py-0">
            <div className="divide-y divide-border">
              <div className="flex flex-col gap-3 p-(--card-inset) sm:flex-row sm:items-center sm:justify-between">
                <div className="min-w-0 flex-1 space-y-1.5">
                  <div className="flex flex-wrap items-center gap-1">
                    <h3 className="text-sm font-medium">{t('anthropic.title')}</h3>
                    <HelpPopover label={t('anthropic.help_label')}>
                      <p>{t('anthropic.help')}</p>
                    </HelpPopover>
                  </div>
                  <p className="break-words text-xs text-muted-foreground">{anthropicSummary}</p>
                </div>
                <div className="flex shrink-0 flex-wrap items-center gap-1.5 sm:justify-end">
                  {anthropicConfigured && !loadError ? (
                    <Button
                      type="button"
                      variant="outline"
                      size="sm"
                      onClick={testConfig}
                      disabled={testing}
                    >
                      {testing ? (
                        <>
                          <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />
                          {t('anthropic.testing')}
                        </>
                      ) : (
                        t('anthropic.test_connection')
                      )}
                    </Button>
                  ) : null}
                  <Button size="sm" onClick={openAnthropicDialog}>
                    {t('anthropic.edit')}
                  </Button>
                </div>
              </div>

              <ModelAutofillCard />

              {/*
                峰谷的工作日日历自带一个端点与四种状态，因此它是一行自带取数的设置，
                而不是并进上面 loadConfig 的那一次 Promise.all——并进去的话，它读失败
                会把整页说成"读取现有配置失败"，而另外两项其实好着。
                时段与乘数不在这里：那是每条上游自己的商务条款，配在「模型 × 上游」。
              */}
              <PeakCalendarCard />
            </div>
          </Card>
        </section>

        <section className="space-y-3" aria-labelledby="config-group-storage">
          <h2 id="config-group-storage" className="text-sm font-semibold">{t('groups.storage')}</h2>

          <Card className="gap-0 overflow-hidden py-0">
            <div className="flex flex-col gap-3 p-(--card-inset) sm:flex-row sm:items-center sm:justify-between">
              <div className="min-w-0 flex-1 space-y-1.5">
                <div className="flex flex-wrap items-center gap-1">
                  <h3 className="text-sm font-medium">{t('log_cleanup.title')}</h3>
                  <HelpPopover label={t('log_cleanup.help_label')}>
                    <p>{t('log_cleanup.help')}</p>
                  </HelpPopover>
                </div>
                <p className="break-words text-xs text-muted-foreground">{logCleanupSummary}</p>
              </div>
              <div className="flex shrink-0 flex-wrap items-center gap-1.5 sm:justify-end">
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => {
                    fetchHistory(1);
                    setHistoryOpen(true);
                  }}
                >
                  {t('log_cleanup.view_history')}
                </Button>
                <Button size="sm" onClick={openLogCleanupDialog}>
                  {t('log_cleanup.edit')}
                </Button>
              </div>
            </div>
          </Card>

          <CompressionCard />
        </section>
      </PageContent>

      <Dialog open={anthropicOpen} onOpenChange={setAnthropicOpen}>
        <DialogContent {...dialogFocus} className="max-h-[90dvh] overflow-y-auto sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle>{t('anthropic.edit_title')}</DialogTitle>
            <DialogDescription>
              {t('anthropic.edit_desc')}
            </DialogDescription>
          </DialogHeader>

          <Form {...anthropicForm}>
            <form onSubmit={anthropicForm.handleSubmit(onSubmitAnthropic)} className="space-y-3">
              <FormField
                control={anthropicForm.control}
                name="base_url"
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('anthropic.base_url')}</FormLabel>
                    <FormControl>
                      <Input placeholder="https://api.anthropic.com/v1" {...field} />
                    </FormControl>
                    <FormMessage />
                  </FormItem>
                )}
              />

              <FormField
                control={anthropicForm.control}
                name="api_key"
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('anthropic.api_key')}</FormLabel>
                    <FormControl>
                      <Input placeholder="sk-ant-..." {...field} />
                    </FormControl>
                    <FormMessage />
                  </FormItem>
                )}
              />

              <FormField
                control={anthropicForm.control}
                name="version"
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('anthropic.version')}</FormLabel>
                    <FormControl>
                      <Input placeholder="2023-06-01" {...field} />
                    </FormControl>
                    <FormMessage />
                  </FormItem>
                )}
              />

              <DialogFooter>
                <Button type="button" variant="outline" onClick={() => setAnthropicOpen(false)}>
                  {t('common:actions.cancel')}
                </Button>
                <Button type="submit">{t('common:actions.save')}</Button>
              </DialogFooter>
            </form>
          </Form>
        </DialogContent>
      </Dialog>

      <Dialog open={logCleanupOpen} onOpenChange={setLogCleanupOpen}>
        <DialogContent {...dialogFocus} className="max-h-[90dvh] overflow-y-auto sm:max-w-xl">
          <DialogHeader>
            <DialogTitle>{t('log_cleanup.edit_title')}</DialogTitle>
            <DialogDescription>{t('log_cleanup.edit_desc')}</DialogDescription>
          </DialogHeader>

          <Form {...logCleanupForm}>
            <form onSubmit={logCleanupForm.handleSubmit(onSubmitLogCleanup)} className="space-y-3">
              <FormField
                control={logCleanupForm.control}
                name="enabled"
                render={({ field }) => (
                  <FormItem className="inset-surface flex flex-row items-center justify-between rounded-md border p-3">
                    <div className="space-y-0.5">
                      <FormLabel>{t('log_cleanup.enabled')}</FormLabel>
                    </div>
                    <FormControl>
                      <Switch checked={field.value} onCheckedChange={field.onChange} />
                    </FormControl>
                  </FormItem>
                )}
              />

              <FormField
                control={logCleanupForm.control}
                name="retention_days"
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('log_cleanup.retention_days')}</FormLabel>
                    <FormControl>
                      <Input
                        type="number"
                        min={1}
                        {...field}
                        onChange={(event) => field.onChange(Number(event.target.value))}
                      />
                    </FormControl>
                    <p className="text-xs text-muted-foreground">{t('log_cleanup.delete_note')}</p>
                    <FormMessage />
                  </FormItem>
                )}
              />

              <DialogFooter>
                <Button type="button" variant="outline" onClick={() => setLogCleanupOpen(false)}>
                  {t('common:actions.cancel')}
                </Button>
                <Button type="submit">{t('common:actions.save')}</Button>
              </DialogFooter>
            </form>
          </Form>
        </DialogContent>
      </Dialog>

      <Dialog open={historyOpen} onOpenChange={setHistoryOpen}>
        <DialogContent {...dialogFocus} className="sm:max-w-4xl max-h-[80vh] flex flex-col">
          <DialogHeader>
            <DialogTitle>{t('log_cleanup.history_title')}</DialogTitle>
            <DialogDescription>{t('log_cleanup.history_desc')}</DialogDescription>
          </DialogHeader>

          <div className="flex-1 min-h-0 overflow-auto">
            {historyLoading ? (
              <ListSkeleton label={t('common:loading')} rows={4} />
            ) : historyError ? (
              <ErrorState
                title={t('log_cleanup.history_load_failed')}
                message={historyError}
                retryLabel={t('retry')}
                onRetry={() => void fetchHistory(historyPage)}
              />
            ) : history.length === 0 ? (
              <p className="text-center text-muted-foreground py-6">{t('common:no_data')}</p>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>{t('log_cleanup.history_time')}</TableHead>
                    <TableHead>{t('log_cleanup.history_source')}</TableHead>
                    <TableHead>{t('log_cleanup.history_type')}</TableHead>
                    <TableHead className="text-right">{t('log_cleanup.history_retention')}</TableHead>
                    <TableHead className="text-right">{t('log_cleanup.history_deleted')}</TableHead>
                    <TableHead className="text-right">{t('log_cleanup.history_duration')}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {history.map((record) => (
                    <TableRow key={record.ID}>
                      <TableCell className="whitespace-nowrap">{new Date(record.CreatedAt).toLocaleString()}</TableCell>
                      <TableCell>
                        {record.Source === 'scheduled'
                          ? t('log_cleanup.source_scheduled')
                          : t('log_cleanup.source_manual')}
                      </TableCell>
                      <TableCell>{record.Type}</TableCell>
                      <TableCell className="text-right">
                        {record.Type === 'days' ? t('log_cleanup.retention_days_value', { days: record.RetentionDays }) : '-'}
                      </TableCell>
                      <TableCell className="text-right">{record.DeletedCount}</TableCell>
                      <TableCell className="text-right whitespace-nowrap">
                        {record.DurationMs > 0 ? record.DurationMs + 'ms' : '-'}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </div>

          {historyTotal > 10 && (
            <div className="flex items-center justify-between pt-3 border-t">
              <span className="text-sm text-muted-foreground">
                {t('common:pagination.summary', { total: historyTotal, page: historyPage, pages: Math.ceil(historyTotal / 10) })}
              </span>
              <div className="flex gap-2">
                <Button variant="outline" size="sm" disabled={historyPage <= 1} onClick={() => fetchHistory(historyPage - 1)}>
                  {t('common:pagination.prev')}
                </Button>
                <Button variant="outline" size="sm" disabled={historyPage * 10 >= historyTotal} onClick={() => fetchHistory(historyPage + 1)}>
                  {t('common:pagination.next')}
                </Button>
              </div>
            </div>
          )}
        </DialogContent>
      </Dialog>
    </PageContainer>
  );
}
