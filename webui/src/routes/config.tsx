import { PageContainer, PageHeader, PageContent } from "@/components/page"
import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { zodResolver } from '@hookform/resolvers/zod';
import { useForm } from 'react-hook-form';
import { z } from 'zod';
import { Button } from '@/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import {
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage,
} from '@/components/ui/form';
import { ErrorState, ListSkeleton } from '@/components/state-views';
import { Loader2 } from 'lucide-react';
import { Card } from '@/components/ui/card';
import { Switch } from '@/components/ui/switch';
import { useDialogReturnFocus } from '@/hooks/use-dialog-return-focus';
import {
  type AnthropicCountTokens,
  type LogCleanupPolicy,
  type LogCleanupRecord,
  getCleanupHistory,
  testCountTokens,
} from '@/lib/api';
import { ConfigRow } from './config/ConfigRow';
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

const storedAnthropic = z.object({
  base_url: z.string(),
  api_key: z.string(),
  version: z.string(),
}).partial()
  .refine(value => Object.keys(value).length > 0)
  .transform(({ base_url = '', api_key = '', version = '' }) => ({ base_url, api_key, version }));

const anthropicConfigSchema = z.object({
  base_url: z.string().min(1),
  api_key: z.string().min(1),
  version: z.string().min(1),
});

const emptyAnthropic: AnthropicCountTokens = {
  base_url: 'https://api.anthropic.com/v1',
  api_key: '',
  version: '2023-06-01',
};

const logCleanupConfigSchema = z.object({
  enabled: z.boolean(),
  retention_days: z.int().positive(),
});

const defaultLogCleanupConfig: LogCleanupPolicy = {
  enabled: false,
  retention_days: 30,
};

const storedCleanupPolicy = z.looseObject({
  enabled: z.boolean().optional(),
  retention_days: z.int().optional(),
}).refine(value =>
  Object.keys(value).length === 0 || value.enabled !== undefined || value.retention_days !== undefined
)
  .transform(({ enabled, retention_days }) => ({
    enabled: enabled ?? defaultLogCleanupConfig.enabled,
    retention_days: retention_days !== undefined && retention_days > 0
      ? retention_days
      : defaultLogCleanupConfig.retention_days,
  }));

function canTestConnection(value?: AnthropicCountTokens) {
  return Boolean(value?.base_url && value.api_key && value.version);
}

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
  const [testing, setTesting] = useState(false);
  const [historyOpen, setHistoryOpen] = useState(false);
  const dialogFocus = useDialogReturnFocus();
  const [history, setHistory] = useState<LogCleanupRecord[]>([]);
  const [historyLoading, setHistoryLoading] = useState(false);
  const [historyError, setHistoryError] = useState<string | null>(null);
  const [historyPage, setHistoryPage] = useState(1);
  const [historyTotal, setHistoryTotal] = useState(0);

  const anthropicForm = useForm<AnthropicCountTokens>({
    resolver: zodResolver(anthropicConfigSchema, {
      error: issue => {
        const field = issue.path?.[0];
        if (field === 'base_url' || field === 'api_key' || field === 'version') {
          return t(`anthropic.${field}_validation`);
        }
      },
    }),
  });
  const logCleanupForm = useForm<LogCleanupPolicy>({
    resolver: zodResolver(logCleanupConfigSchema, {
      error: issue => issue.path?.[0] === 'retention_days' ? t('log_cleanup.retention_days_validation') : undefined,
    }),
  });

  const testConfig = async () => {
    try {
      setTesting(true);
      await testCountTokens();
      toast.success(t('toast.test_success'));
    } catch (error) {
      const errorMessage = error instanceof Error ? error.message : String(error);
      toast.error(t('toast.test_failed', { message: errorMessage }));
    } finally {
      setTesting(false);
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
      setHistoryError(error instanceof Error ? error.message : String(error));
    } finally {
      setHistoryLoading(false);
    }
  };

  function anthropicSummary(value: AnthropicCountTokens | null) {
    if (value === null) return t('anthropic.not_configured');
    if (!canTestConnection(value)) return t('anthropic.incomplete');
    const host = safeHostname(value.base_url);
    return host ? t('anthropic.configured_host', { host }) : t('anthropic.configured');
  }

  function cleanupSummary(value: LogCleanupPolicy | null) {
    if (!value?.enabled) return t('log_cleanup.enabled_off');
    const retention = t('log_cleanup.retention_days_value', { days: value.retention_days });
    return `${t('log_cleanup.enabled_on')} · ${retention}`;
  }

  return (
    <PageContainer>
      <PageHeader title={t('title')} />
      <PageContent className="space-y-(--space-block)">
        <section className="space-y-3" aria-labelledby="config-group-billing">
          <h2 id="config-group-billing" className="text-sm font-semibold">{t('groups.billing')}</h2>
          <Card className="gap-0 overflow-hidden py-0">
            <div className="divide-y divide-border">
              <ConfigRow
                name="anthropic"
                form={anthropicForm}
                empty={emptyAnthropic}
                parse={storedAnthropic.parse}
                summary={anthropicSummary}
                actions={value => canTestConnection(value) && (
                  <Button variant="outline" size="sm" onClick={testConfig} disabled={testing}>
                    {testing && <Loader2 className="size-3.5 animate-spin" aria-hidden="true" />}
                    {testing ? t('anthropic.testing') : t('anthropic.test_connection')}
                  </Button>
                )}
              >
                {(['base_url', 'api_key', 'version'] as const).map(name => (
                  <FormField
                    key={name}
                    control={anthropicForm.control}
                    name={name}
                    render={({ field }) => (
                      <FormItem>
                        <FormLabel>{t(`anthropic.${name}`)}</FormLabel>
                        <FormControl>
                          <Input placeholder={name === 'api_key' ? 'sk-ant-...' : emptyAnthropic[name]} {...field} />
                        </FormControl>
                        <FormMessage />
                      </FormItem>
                    )}
                  />
                ))}
              </ConfigRow>
              <ModelAutofillCard />
              {/* 时段与乘数是每条上游自己的商务条款，配在「模型 × 上游」。 */}
              <PeakCalendarCard />
            </div>
          </Card>
        </section>

        <section className="space-y-3" aria-labelledby="config-group-storage">
          <h2 id="config-group-storage" className="text-sm font-semibold">{t('groups.storage')}</h2>

          <Card className="gap-0 overflow-hidden py-0">
            <ConfigRow
              name="log_cleanup"
              form={logCleanupForm}
              empty={defaultLogCleanupConfig}
              parse={storedCleanupPolicy.parse}
              summary={cleanupSummary}
              actions={() => (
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
              )}
            >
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
                        step={1}
                        {...field}
                        onChange={event => field.onChange(event.target.value === '' ? '' : event.target.valueAsNumber)}
                      />
                    </FormControl>
                    <p className="text-xs text-muted-foreground">{t('log_cleanup.delete_note')}</p>
                    <FormMessage />
                  </FormItem>
                )}
              />
            </ConfigRow>
          </Card>

          <CompressionCard />
        </section>
      </PageContent>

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
