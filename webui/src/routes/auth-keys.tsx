import { PageContainer, PageHeader } from "@/components/page"
import { Link } from "react-router-dom"
import { formatExpiryMoment, localEndOfDayIso } from "@/routes/auth-key-expiry"
import { withPrivacyChoice } from "@/lib/privacy"
import { BatchPrivacy, PrivacyAfterCreate } from "@/components/privacy-setup"
import { CreatedPrivacy } from "@/components/privacy-button"
import type { Scope } from "@/lib/privacy"
import { usePrivacyCoverage } from "@/lib/use-privacy-coverage"
import { useDialogReturnFocus } from "@/hooks/use-dialog-return-focus"
import { HelpPopover } from "@/components/help-popover"
import { ActionButton, RowActions } from "@/components/row-actions"
import { PrivacyButton } from "@/components/privacy-button"
import { OpenCodeConfigDialog } from "@/components/opencode-config-dialog"
import { useCallback, useEffect, useMemo, useReducer, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { z } from "zod";
import { useForm } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle
} from "@/components/ui/dialog";
import {
  Form,
  FormControl,
  FormField,
  FormItem,
  FormLabel,
  FormMessage
} from "@/components/ui/form";
import { Checkbox } from "@/components/ui/checkbox";
import { Switch } from "@/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow
} from "@/components/ui/table";
import { Badge } from "@/components/ui/badge";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle
} from "@/components/ui/alert-dialog";
import {
  Check,
  Copy,
  Plus,
  RefreshCw,
  Search,
  ChevronLeft,
  ChevronRight,
  ChevronDownIcon,
  Eye
} from "lucide-react";
import { Panel } from "@/components/panel";
import { ErrorState, ListSkeleton } from "@/components/state-views";
import { MobileInfoItem } from "@/components/mobile-info-item";
import { toast } from "sonner";
import { cn, copyToClipboard } from "@/lib/utils";
import { formatNumber } from "@/lib/format";
import { Calendar } from "@/components/ui/calendar";
import {
  getAuthKeys,
  createAuthKey,
  updateAuthKey,
  deleteAuthKey,
  toggleAuthKeyStatus,
  getModelOptions,
  getOpenCodeModels,
  type AuthKey,
  type Model,
  type OpenCodeModels
} from "@/lib/api";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";

const formSchema = z.object({
  name: z.string().min(1),
  key: z.string().optional(),
  status: z.boolean(),
  io_log: z.boolean(),
  allow_all: z.boolean(),
  models: z.array(z.string()),
  expires_at: z.string().nullable().optional(),
}).refine((value) => value.allow_all || value.models.length > 0, {
  path: ["models"],
});

type AuthKeyFormValues = z.infer<typeof formSchema>;

const defaultFormValues: AuthKeyFormValues = {
  name: "",
  status: true,
  io_log: false,
  allow_all: true,
  models: [],
  expires_at: null,
};

/**
 * 一条 Key 的派生展示值。
 *
 * 桌面表格与手机卡片是两套并行实现（同一个 Key 在 DOM 里出现两次），
 * 原先这段派生逻辑在两边各写了一遍——两处一旦有一处改动，同一份数据
 * 在两个断点下就会给出不同说法。提出来是为了让它们只有一个来源。
 */
function describeKey(item: AuthKey) {
  const models = item.Models ?? [];
  return {
    models,
    /** 只列前三个，其余折成 +N */
    overflow: Math.max(models.length - 3, 0),
    expired: item.ExpiresAt ? new Date(item.ExpiresAt) < new Date() : false,
  };
}

type KeyMaskLayout = "desktop" | "mobile";

const KEY_MASK = {
  desktop: { prefix: 8, suffix: 6, dots: 6 },
  mobile: { prefix: 6, suffix: 4, dots: 4 },
} as const;

/**
 * Key 遮蔽边界：
 * - 长度 <= 6：全部隐藏，任何字符都不露出（原实现长度 <= 6 时会泄露整串）
 * - 长度 7–10：只露首尾各 1 位
 * - 长度 11–19：只露首尾各 2 位
 * - 长度 >= 20：桌面露前 8 后 6，手机露前 6 后 4，中间用圆点弱化
 * 20 的门槛保证长格式至少遮住 6 个字符，不会把半截 Key 当成"长密钥"露出去。
 */
function maskKey(key: string, layout: KeyMaskLayout) {
  const spec = KEY_MASK[layout];
  const dots = "•".repeat(spec.dots);
  if (!key) return { prefix: "", dots: "", suffix: "" };
  if (key.length <= 6) return { prefix: "", dots, suffix: "" };
  if (key.length <= 10) return { prefix: key.slice(0, 1), dots, suffix: key.slice(-1) };
  if (key.length < 20) return { prefix: key.slice(0, 2), dots, suffix: key.slice(-2) };
  return {
    prefix: key.slice(0, spec.prefix),
    dots,
    suffix: key.slice(-spec.suffix),
  };
}

function MaskedKey({
  value,
  layout,
  className,
}: {
  value: string;
  layout: KeyMaskLayout;
  className?: string;
}) {
  const { prefix, dots, suffix } = maskKey(value, layout);
  return (
    <span
      data-slot="masked-key"
      className={cn(
        "inline-flex min-w-0 items-center font-mono leading-5 whitespace-nowrap",
        className,
      )}
    >
      {prefix && <span>{prefix}</span>}
      {dots && (
        <span
          data-slot="key-dots"
          className="mx-px text-muted-foreground/60 select-none"
        >
          {dots}
        </span>
      )}
      {suffix && <span>{suffix}</span>}
    </span>
  );
}

function IoLogHelp() {
  const { t } = useTranslation('auth-keys');
  return (
    <HelpPopover label={t('table.io_log_help_label')}>{t('table.io_log_help')}</HelpPopover>
  );
}

function formatMoment(value: string, withSeconds: boolean): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString(undefined, {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    ...(withSeconds ? { second: "2-digit" } : {}),
  });
}

function LastUsedValue({ value }: { value: string | null }) {
  const { t } = useTranslation('auth-keys');
  if (!value) return <span>{t('table.not_used')}</span>;
  if (Number.isNaN(new Date(value).getTime())) return <span>{value}</span>;
  const short = formatMoment(value, false);
  const full = formatMoment(value, true);
  return (
    <Popover>
      <PopoverTrigger asChild>
        <button
          type="button"
          aria-label={full}
          className="rounded-sm text-left tabular-nums underline decoration-muted-foreground/40 decoration-dotted underline-offset-2 focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-none"
        >
          <time dateTime={value}>{short}</time>
        </button>
      </PopoverTrigger>
      <PopoverContent className="w-auto p-3 text-sm tabular-nums">
        {full}
      </PopoverContent>
    </Popover>
  );
}

function KeyIconButton({
  label,
  tooltip,
  onClick,
  active = false,
  children,
}: {
  label: string;
  tooltip: string;
  onClick: () => void;
  active?: boolean;
  children: ReactNode;
}) {
  return (
    <Tooltip delayDuration={300}>
      <TooltipTrigger asChild>
        <Button
          type="button"
          size="icon"
          variant="ghost"
          className={cn("size-8 shrink-0", active && "text-status-good-ink")}
          onClick={onClick}
          aria-label={label}
        >
          {children}
        </Button>
      </TooltipTrigger>
      <TooltipContent>{tooltip}</TooltipContent>
    </Tooltip>
  );
}


/**
 * 有效期。过期不只把日期染红——颜色单独承载含义时色盲用户读不到，
 * 因此同时给出"已过期"三个字（与 StatusMark 同一条规矩）。
 */
function ExpiryValue({ item }: { item: AuthKey }) {
  const { t } = useTranslation('auth-keys');
  const { expired } = describeKey(item);
  return (
    <span className="inline-flex flex-wrap items-center gap-1.5">
      <span className={cn("text-sm", expired && "font-medium text-status-critical-ink")}>
        {item.ExpiresAt ? formatExpiryMoment(item.ExpiresAt) : t('table.never_expire')}
      </span>
      {expired && (
        <Badge
          variant="outline"
          className="border-status-critical/40 bg-status-critical/5 text-status-critical-ink"
        >
          {t('table.expired')}
        </Badge>
      )}
    </span>
  );
}


export default function AuthKeysPage() {
  const [createdPrivacy, setCreatedPrivacy] = useState<Scope>()
  const { t } = useTranslation(['auth-keys', 'common', 'privacy']);
  const [authKeys, setAuthKeys] = useState<AuthKey[]>([]);
  const [models, setModels] = useState<Model[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [modelsError, setModelsError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(20);
  const [total, setTotal] = useState(0);
  const [pages, setPages] = useState(0);
  const [statusFilter, setStatusFilter] = useState<"all" | "active" | "inactive">("all");
  const [allowAllFilter, setAllowAllFilter] = useState<"all" | "allow" | "restricted">("all");
  const [searchInput, setSearchInput] = useState("");
  const [searchTerm, setSearchTerm] = useState("");
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editingKey, setEditingKey] = useState<AuthKey | null>(null);
  const [modelSearch, setModelSearch] = useState("");
  const [pendingDelete, setPendingDelete] = useState<AuthKey | null>(null);
  const [toggleLoadingId, setToggleLoadingId] = useState<number | null>(null);
  const [deleteLoading, setDeleteLoading] = useState(false);
  const [open, setOpen] = useState(false);
  const [previewKey, setPreviewKey] = useState<AuthKey | null>(null);
  const previewFocus = useDialogReturnFocus();
  const [copiedKeyId, setCopiedKeyId] = useState<number | null>(null);
  const copyTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const copyRequest = useRef(0);
  const [openCodeKey, setOpenCodeKey] = useState<AuthKey | null>(null);
  const [openCodeModels, setOpenCodeModels] = useState<OpenCodeModels>({ responses: [], chat: [] });
  const [openCodeError, setOpenCodeError] = useState<string | null>(null);
  const [openCodeLoading, setOpenCodeLoading] = useState(false);
  const openCodeRequest = useRef(0);
  const loadOpenCodeModels = useCallback(async (keyId: number) => {
    const request = ++openCodeRequest.current;
    setOpenCodeError(null);
    setOpenCodeModels({ responses: [], chat: [] });
    setOpenCodeLoading(true);
    try {
      const result = await getOpenCodeModels(keyId);
      if (request !== openCodeRequest.current) return;
      setOpenCodeModels(result);
    } catch (error) {
      if (request !== openCodeRequest.current) return;
      setOpenCodeError(error instanceof Error ? error.message : String(error));
    } finally {
      if (request === openCodeRequest.current) setOpenCodeLoading(false);
    }
  }, []);

  const form = useForm<AuthKeyFormValues>({
    resolver: zodResolver(formSchema),
    defaultValues: defaultFormValues,
  });

  const allowAll = form.watch("allow_all");

  const fetchModels = useCallback(async () => {
    try {
      setModelsError(null);
      const list = await getModelOptions();
      setModels(list);
    } catch (error) {
      // 模型列表只在新建/编辑对话框里用到，但失败不能静默：那样"无匹配模型"
      // 会把"没取到"说成"没有"，与列表页是同一处缺陷
      console.error(error);
      setModelsError(error instanceof Error ? error.message : String(error));
    }
  }, []);

  // 写入完成时可能已经换了筛选条件。触发当前查询，而不是重放提交时的查询。
  const [revision, refreshList] = useReducer((value: number) => value + 1, 0);
  useEffect(() => {
    let current = true;
    setLoading(true);
    setLoadError(null);
    void getAuthKeys({
      page,
      page_size: pageSize,
      status: statusFilter === "all" ? undefined : statusFilter,
      allow_all: allowAllFilter === "all" ? undefined : allowAllFilter === "allow" ? "true" : "false",
      search: searchTerm || undefined,
    }).then(response => {
      if (!current) return;
      const lastPage = Math.max(response.pages, 1);
      if (page > lastPage) {
        setPage(lastPage);
        return;
      }
      setAuthKeys(response.data);
      setTotal(response.total);
      setPages(response.pages);
      setLoading(false);
    }).catch(error => {
      if (!current) return;
      // 失败要留在面板上。原先只 console.error，正文照旧显示"暂无 API Key"—
      // 于是"一个 Key 都没有"和"没取到"在页面上长得一模一样
      console.error(error);
      setLoadError(error instanceof Error ? error.message : String(error));
      setLoading(false);
    });
    return () => { current = false; };
  }, [page, pageSize, statusFilter, allowAllFilter, searchTerm, revision]);

  useEffect(() => {
    fetchModels();
  }, [fetchModels]);

  useEffect(() => () => {
    copyRequest.current += 1;
    if (copyTimer.current) clearTimeout(copyTimer.current);
  }, []);

  useEffect(() => {
    const timer = setTimeout(() => {
      setSearchTerm(searchInput.trim());
      setPage(1);
    }, 400);
    return () => clearTimeout(timer);
  }, [searchInput]);

  useEffect(() => {
    setPage(1);
  }, [statusFilter, allowAllFilter]);

  const filteredModels = useMemo(() => {
    if (!modelSearch) return models;
    return models.filter((model) =>
      model.Name.toLowerCase().includes(modelSearch.toLowerCase())
    );
  }, [models, modelSearch]);

  const handleDialogOpenChange = (open: boolean) => {
    setDialogOpen(open);
    if (!open) {
      setEditingKey(null);
      setModelSearch("");
      form.reset(defaultFormValues);
    }
  };

  const handleCreate = () => {
    setEditingKey(null);
    form.reset(defaultFormValues);
    setDialogOpen(true);
  };

  const handleEdit = (key: AuthKey) => {
    setEditingKey(key);
    form.reset({
      name: key.Name,
      key: key.Key,
      status: key.Status,
      io_log: key.IOLog,
      allow_all: key.AllowAll,
      models: key.Models ?? [],
      expires_at: key.ExpiresAt,
    });
    setDialogOpen(true);
  };

  const handleCopyKey = async (item: AuthKey) => {
    const request = ++copyRequest.current;
    if (copyTimer.current) {
      clearTimeout(copyTimer.current);
      copyTimer.current = null;
    }
    setCopiedKeyId(null);
    try {
      await copyToClipboard(item.Key);
      toast.success(t('toast.copy_success'));
      if (request !== copyRequest.current) return;
      setCopiedKeyId(item.ID);
      copyTimer.current = setTimeout(() => {
        if (request !== copyRequest.current) return;
        setCopiedKeyId(current => (current === item.ID ? null : current));
        copyTimer.current = null;
      }, 1500);
    } catch (error) {
      console.error(error);
      toast.error(t('toast.copy_failed'));
      if (request === copyRequest.current) setCopiedKeyId(null);
    }
  };

  const onSubmit = async (values: AuthKeyFormValues, configure: boolean) => {
    setSaving(true);
    try {
      const payload = {
        name: values.name,
        key: values.key?.trim() || undefined,
        status: values.status,
        io_log: values.io_log,
        allow_all: values.allow_all,
        models: values.allow_all ? [] : values.models,
        expires_at: values.expires_at ?? undefined,
      };
      if (editingKey) {
        await updateAuthKey(editingKey.ID, payload);
      } else {
        const created = await createAuthKey(payload);
        if (configure) setCreatedPrivacy({ kind: 'auth_key_ids', id: created.ID, name: created.Name });
      }
      handleDialogOpenChange(false);
      refreshList();
    } catch (error) {
      console.error(error);
      const message = error instanceof Error ? error.message : t('common:unknown');
      toast.error(t('toast.save_failed', { message }));
    } finally {
      setSaving(false);
    }
  };

  const handleToggleStatus = async (item: AuthKey, _checked: boolean) => {
    const previousStatus = item.Status;
    const next = _checked;
    setToggleLoadingId(item.ID);

    // 乐观更新：立即更新 UI
    setAuthKeys(prev =>
      prev.map(key =>
        key.ID === item.ID ? { ...key, Status: next } : key
      )
    );

    try {
      const updated = await toggleAuthKeyStatus(item.ID);
      // 用服务器返回的数据更新
      setAuthKeys(prev =>
        prev.map(key =>
          key.ID === item.ID ? updated : key
        )
      );
      refreshList();
    } catch (error) {
      // 失败时回滚到之前的状态
      setAuthKeys(prev =>
        prev.map(key =>
          key.ID === item.ID ? { ...key, Status: previousStatus } : key
        )
      );
      console.error(error);
      const message = error instanceof Error ? error.message : t('common:unknown');
      toast.error(t('toast.toggle_failed', { message }));
    } finally {
      setToggleLoadingId(null);
    }
  };

  const handleDeleteConfirmed = async () => {
    if (!pendingDelete) return;
    setDeleteLoading(true);
    try {
      await deleteAuthKey(pendingDelete.ID);
      toast.success(t('toast.delete_success'));
      refreshList();
    } catch (error) {
      console.error(error);
      const message = error instanceof Error ? error.message : t('common:unknown');
      toast.error(t('toast.delete_failed', { message }));
    } finally {
      setDeleteLoading(false);
      setPendingDelete(null);
    }
  };

  const handlePageChange = (nextPage: number) => {
    if (nextPage < 1 || nextPage > Math.max(pages, 1)) return;
    setPage(nextPage);
  };

  const handlePageSizeChange = (size: number) => {
    if (size === pageSize) return;
    setPage(1);
    setPageSize(size);
  };

  /**
   * 判"筛过"用输入框原文而不是防抖后的词：敲下第一个字符时列表还没重取，
   * 此时说"暂无数据"是错的，说"没有符合筛选条件"才对。
   */
  const hasFilter =
    searchInput.trim() !== "" || statusFilter !== "all" || allowAllFilter !== "all";

  const coverage = usePrivacyCoverage('auth_key_ids', authKeys)
  const renderPrivacy = (item: AuthKey) => (
    <PrivacyButton summary={coverage(item.ID)} target={{ kind: 'auth_key_ids', id: item.ID, name: item.Name }} />
  )

  const renderActions = (item: AuthKey) => (
    <RowActions>
      <ActionButton action="edit" label={t('common:actions.edit')} onClick={() => handleEdit(item)} />
      <ActionButton action="list" label={t('opencode.action')} onClick={() => {
        setOpenCodeKey(item);
        void loadOpenCodeModels(item.ID);
      }} />
      <ActionButton action="delete" label={t('common:actions.delete')} onClick={() => setPendingDelete(item)} />
    </RowActions>
  );

  const renderKeyControls = (item: AuthKey) => {
    const copied = copiedKeyId === item.ID;
    return (
      <div className="flex shrink-0 items-center gap-1.5">
        <KeyIconButton
          label={t('aria.show_key')}
          tooltip={t('aria.show_key')}
          onClick={() => setPreviewKey(item)}
        >
          <Eye className="size-4" aria-hidden="true" />
        </KeyIconButton>
        <KeyIconButton
          label={copied ? t('aria.copied_key') : t('aria.copy_key')}
          tooltip={copied ? t('aria.copied_key') : t('aria.copy_key')}
          onClick={() => void handleCopyKey(item)}
          active={copied}
        >
          {copied ? (
            <Check className="size-4" aria-hidden="true" />
          ) : (
            <Copy className="size-4" aria-hidden="true" />
          )}
        </KeyIconButton>
      </div>
    );
  };

  return (
    <PageContainer>
      {createdPrivacy && <CreatedPrivacy scope={createdPrivacy} close={() => setCreatedPrivacy(undefined)} />}
      <PageHeader title={t('title')}>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
          <BatchPrivacy kind="auth_key_ids" options={() => new Map(authKeys.map(k => [String(k.ID), k.Name]))} />
          <Button onClick={handleCreate} className="shrink-0 gap-1.5">
            <Plus className="size-4" aria-hidden="true" />
            {t('form.create_title')}
          </Button>
        </div>
      </PageHeader>

      <div className="flex flex-col gap-1.5">
        <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5">
          <div className="flex flex-col gap-1.5 text-xs lg:min-w-0">
            <Label htmlFor="key-search" className="text-xs text-muted-foreground">{t('filters.search')}</Label>
            <div className="relative">
              <Search className="size-4 absolute left-2 top-1/2 -translate-y-1/2 text-muted-foreground" />
              <Input
                id="key-search"
                value={searchInput}
                onChange={(event) => setSearchInput(event.target.value)}
                placeholder={t('filters.search_placeholder')}
                className="pl-8"
              />
            </div>
          </div>
          <div className="flex flex-col gap-1.5 text-xs lg:min-w-0">
            <Label htmlFor="key-status" className="text-xs text-muted-foreground">{t('filters.status')}</Label>
            <Select value={statusFilter} onValueChange={(value: "all" | "active" | "inactive") => setStatusFilter(value)}>
              <SelectTrigger id="key-status" className="w-full">
                <SelectValue placeholder={t('filters.status')} />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">{t('common:status.all')}</SelectItem>
                <SelectItem value="active">{t('filters.status_active')}</SelectItem>
                <SelectItem value="inactive">{t('filters.status_inactive')}</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className="col-span-2 flex flex-col gap-1.5 text-xs lg:min-w-0 sm:col-span-1">
            <Label htmlFor="key-scope" className="text-xs text-muted-foreground">{t('filters.scope')}</Label>
            <Select value={allowAllFilter} onValueChange={(value: "all" | "allow" | "restricted") => setAllowAllFilter(value)}>
              <SelectTrigger id="key-scope" className="w-full">
                <SelectValue placeholder={t('filters.scope')} />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">{t('common:status.all')}</SelectItem>
                <SelectItem value="allow">{t('filters.scope_all_models')}</SelectItem>
                <SelectItem value="restricted">{t('filters.scope_restricted')}</SelectItem>
              </SelectContent>
            </Select>
          </div>
        </div>
      </div>

        {loadError ? (
          <ErrorState
            title={t('load_failed')}
            message={loadError}
            retryLabel={t('retry')}
            onRetry={refreshList}
          />
        ) : (
        <Panel
          title={t('list_title')}
          note={t('count', { total: formatNumber(total) })}
          className="flex min-h-0 flex-1 flex-col"
          bodyClassName="flex min-h-0 flex-1 flex-col p-0"
        >
          {loading ? (
            <ListSkeleton label={t('loading')} />
          ) : authKeys.length === 0 ? (
            <div className="flex h-full items-center justify-center text-muted-foreground text-sm text-center px-6">
              {hasFilter ? t('no_match') : t('no_data')}
            </div>
          ) : (
            <div className="h-full flex flex-col">
              <div className="hidden sm:block flex-1 overflow-auto">
                <div className="w-full">
                  <Table className="min-w-[960px] panel-table [&_td]:px-1.5 [&_th]:px-1.5">
                    <TableHeader className="z-10 sticky top-0 bg-secondary/90 backdrop-blur text-secondary-foreground">
                      <TableRow>
                          <TableHead>{t('table.project')}</TableHead>
                          <TableHead className="w-[320px] min-w-[288px]">{t('table.key')}</TableHead>
                          <TableHead>{t('table.scope')}</TableHead>
                          <TableHead>
                            <span className="inline-flex items-center gap-(--space-micro)">
                              {t('table.io_log')}
                              <IoLogHelp />
                            </span>
                          </TableHead>
                          <TableHead>{t('table.expires_at')}</TableHead>
                          <TableHead>{t('table.usage_count')}</TableHead>
                          <TableHead>{t('table.last_used')}</TableHead>
                          <TableHead>{t('table.status')}</TableHead>
                          <TableHead>{t('privacy:title')}</TableHead>
                          <TableHead>{t('table.actions')}</TableHead>
                        </TableRow>
                    </TableHeader>
                    <TableBody>
                      {authKeys.map((item) => {
                        const { models, overflow } = describeKey(item);
                        const toggleDisabled = toggleLoadingId === item.ID;
                        return (
                          <TableRow key={item.ID}>
                            <TableCell>
                              <div className="flex flex-col gap-(--space-micro)">
                                <span className="font-medium">{item.Name}</span>
                              </div>
                            </TableCell>
                            <TableCell className="w-[320px] min-w-[288px]">
                              <div className="flex min-w-0 items-center justify-between gap-3">
                                <MaskedKey
                                  value={item.Key}
                                  layout="desktop"
                                  className="min-w-0 flex-1 text-sm"
                                />
                                {renderKeyControls(item)}
                              </div>
                            </TableCell>
                            <TableCell>
                              {item.AllowAll ? (
                                <Badge>{t('table.all_models')}</Badge>
                              ) : (
                                <div className="flex max-w-56 flex-wrap gap-(--space-micro)">
                                  {models.slice(0, 3).map((model) => (
                                    <Badge key={model} variant="outline">
                                      {model}
                                    </Badge>
                                  ))}
                                  {overflow > 0 && (
                                    <Badge variant="outline">+{overflow}</Badge>
                                  )}
                                </div>
                              )}
                            </TableCell>
                            <TableCell>
                              <Badge variant={item.IOLog ? "default" : "outline"}>
                                {item.IOLog ? t('table.io_log_on') : t('table.io_log_off')}
                              </Badge>
                            </TableCell>
                            <TableCell>
                              <ExpiryValue item={item} />
                            </TableCell>
                            <TableCell>
                              <div className="flex flex-col">
                                <Link
                                  to={`/logs?authKey=${item.ID}`}
                                  aria-label={t('aria.view_logs', { uses: formatNumber(item.UsageCount) })}
                                  className="text-primary tabular-nums underline-offset-4 hover:underline"
                                >
                                  {formatNumber(item.UsageCount)}
                                </Link>
                              </div>
                            </TableCell>
                            <TableCell className="max-2xl:[&_time]:block max-2xl:[&_time]:max-w-24 max-2xl:[&_time]:whitespace-normal">
                              <LastUsedValue value={item.LastUsedAt} />
                            </TableCell>
                            <TableCell>
                              <div className="flex items-center gap-1.5">
                                <Switch
                                  checked={item.Status}
                                  disabled={toggleDisabled}
                                  onCheckedChange={(checked) => handleToggleStatus(item, checked)}
                                  aria-label={t('aria.toggle_status')}
                                />
                              </div>
                            </TableCell>
                            <TableCell>{renderPrivacy(item)}</TableCell>
                            <TableCell>
                              {renderActions(item)}
                            </TableCell>
                          </TableRow>
                        );
                      })}
                    </TableBody>
                  </Table>
                </div>
              </div>
              <div className="sm:hidden flex-1 min-h-0 overflow-y-auto panel-rows divide-y divide-border">
                {authKeys.map((item) => {
                  const { models, overflow } = describeKey(item);
                  const toggleDisabled = toggleLoadingId === item.ID;

                  return (
                    <div key={item.ID} className="py-3 space-y-3">
                      <div className="flex items-start justify-between gap-3">
                        <div className="min-w-0 flex-1">
                          <h3 className="font-semibold text-sm truncate">{item.Name}</h3>
                          <p className="text-[11px] text-muted-foreground">ID: {item.ID}</p>
                        </div>
                        <span
                          className={cn(
                            "text-[11px] font-medium px-2 py-0.5 rounded-full",
                            item.Status
                              ? "bg-status-good/10 text-status-good-ink"
                              : "bg-status-critical/10 text-status-critical-ink"
                          )}
                        >
                          {item.Status ? t('filters.status_active') : t('filters.status_inactive')}
                        </span>
                      </div>
                      <div className="inset-surface rounded-md border bg-muted/20 p-3 space-y-1.5">
                        <p className="text-xs text-muted-foreground">{t('mobile.key_section')}</p>
                        <div className="flex min-w-0 items-center justify-between gap-1.5">
                          <MaskedKey
                            value={item.Key}
                            layout="mobile"
                            className="min-w-0 flex-1 text-xs"
                          />
                          {renderKeyControls(item)}
                        </div>
                      </div>
                      <div className="grid grid-cols-2 gap-3 text-xs">
                        <MobileInfoItem
                          label={t('mobile.scope')}
                          value={item.AllowAll ? <Badge>{t('table.all_models')}</Badge> : <Badge variant="outline">{t('table.specified_models')}</Badge>}
                        />
                        <div className="space-y-1">
                          <div className="flex items-center gap-(--space-micro)">
                            <p className="text-[11px] text-muted-foreground uppercase tracking-wide">{t('mobile.io_log')}</p>
                            <IoLogHelp />
                          </div>
                          <div className="text-sm font-medium break-words">
                            <Badge variant={item.IOLog ? "default" : "outline"}>{item.IOLog ? t('table.io_log_on') : t('table.io_log_off')}</Badge>
                          </div>
                        </div>
                        <MobileInfoItem
                          label={t('mobile.expires_at')}
                          value={<ExpiryValue item={item} />}
                        />
                        <MobileInfoItem
                          label={t('mobile.usage_count')}
                          value={
                            <Link
                              to={`/logs?authKey=${item.ID}`}
                              aria-label={t('aria.view_logs', { uses: formatNumber(item.UsageCount) })}
                              className="text-primary tabular-nums underline-offset-4 hover:underline"
                            >
                              {formatNumber(item.UsageCount)}
                            </Link>
                          }
                        />
                        <MobileInfoItem label={t('mobile.last_used')} value={<LastUsedValue value={item.LastUsedAt} />} />
                      </div>
                      {!item.AllowAll && models.length > 0 && (
                        <div className="flex flex-wrap gap-1.5">
                          {models.slice(0, 3).map((model) => (
                            <Badge key={model} variant="outline">
                              {model}
                            </Badge>
                          ))}
                          {overflow > 0 && <Badge variant="outline">+{overflow}</Badge>}
                        </div>
                      )}
                      <div className="inset-surface flex items-center justify-between rounded-md border bg-muted/30 px-3 py-1.5">
                        <p className="text-xs text-muted-foreground">{t('mobile.enable_status')}</p>
                              <div className="flex items-center gap-1.5">
                                <span className="text-sm font-medium">{item.Status ? t('filters.status_active') : t('filters.status_inactive')}</span>
                        <Switch
                          checked={item.Status}
                          disabled={toggleDisabled}
                          onCheckedChange={(checked) => handleToggleStatus(item, checked)}
                          aria-label={t('aria.toggle_status')}
                        />
                      </div>
                    </div>
                      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">{renderPrivacy(item)}{renderActions(item)}</div>
                    </div>
                  );
                })}
              </div>
            </div>
          )}
        </Panel>
        )}

        <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5 flex-shrink-0 border-t pt-1.5">
          <div className="text-sm text-muted-foreground whitespace-nowrap">
              {t('common:pagination.summary', { total: formatNumber(total), page, pages: Math.max(pages, 1) })}
          </div>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
          <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
            <Select value={String(pageSize)} onValueChange={(value) => handlePageSizeChange(Number(value))}>
              <SelectTrigger className="h-8 text-xs" aria-label={t('common:pagination.per_page')}>
                <SelectValue placeholder={t('common:pagination.per_page')} />
              </SelectTrigger>
              <SelectContent>
                {[10, 20, 50].map((size) => (
                  <SelectItem key={size} value={String(size)}>
                    {size}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className="flex gap-1.5">
            <Button
              variant="outline"
              size="icon"
              onClick={() => handlePageChange(page - 1)}
              disabled={page === 1}
              aria-label={t('common:pagination.prev')}
            >
              <ChevronLeft className="size-4" />
            </Button>
              <Button
                variant="outline"
                size="icon"
                onClick={() => handlePageChange(page + 1)}
                disabled={page === pages || pages === 0}
                aria-label={t('common:pagination.next')}
              >
                <ChevronRight className="size-4" />
              </Button>
          </div>
        </div>
      </div>

      <Dialog open={previewKey !== null} onOpenChange={(open) => !open && setPreviewKey(null)}>
        {/* 只有标题没有说明文字，显式声明"没有描述"，否则 Radix 会在控制台告警 */}
        <DialogContent {...previewFocus} className="max-h-[90dvh] grid-cols-1 overflow-y-auto sm:max-w-xl" aria-describedby={undefined}>
          <DialogHeader>
            <DialogTitle className="[overflow-wrap:anywhere]">{previewKey?.Name}</DialogTitle>
          </DialogHeader>
          <div className="inset-surface rounded-md border bg-muted/20 p-3">
            <p className="font-mono text-sm break-all">{previewKey?.Key}</p>
          </div>
        </DialogContent>
      </Dialog>

      {openCodeKey && (
        <OpenCodeConfigDialog
          key={openCodeKey.ID}
          open
          onOpenChange={(nextOpen) => {
            if (!nextOpen) {
              openCodeRequest.current += 1;
              setOpenCodeLoading(false);
              setOpenCodeKey(null);
            }
          }}
          keyName={openCodeKey.Name}
          allowAll={openCodeKey.AllowAll}
          keyModels={openCodeKey.Models}
          availableModels={openCodeModels}
          modelsLoading={openCodeLoading}
          modelsError={openCodeError}
          onRetryModels={() => loadOpenCodeModels(openCodeKey.ID)}
        />
      )}

      <Dialog open={dialogOpen} onOpenChange={handleDialogOpenChange}>
        {/* 这个对话框只有标题没有说明文字，显式声明"没有描述"。
            不写的话 Radix 会在控制台告警，而告警多了就没人看了。 */}
        <DialogContent className="max-h-[90dvh] grid-cols-1 overflow-y-auto sm:max-w-2xl" aria-describedby={undefined}>
          <DialogHeader>
            <DialogTitle>{editingKey ? t('form.edit_title') : t('form.create_title')}</DialogTitle>
          </DialogHeader>
          <Form {...form}>
            <form onSubmit={form.handleSubmit(withPrivacyChoice(onSubmit))} className="min-w-0 space-y-3">
              <FormField
                control={form.control}
                name="name"
                render={({ field }) => (
                  <FormItem>
                    <FormLabel>{t('form.name_label')}</FormLabel>
                    <FormControl>
                      <Input {...field} />
                    </FormControl>
                    <FormMessage />
                  </FormItem>
                )}
              />

              <FormField
                control={form.control}
                name="io_log"
                render={({ field }) => (
                  <FormItem className="inset-surface flex flex-row items-center justify-between rounded-md border p-3">
                    <div className="flex items-center gap-1.5">
                      <FormLabel>{t('form.io_log_label')}</FormLabel>
                      <IoLogHelp />
                    </div>
                    <FormControl>
                      <Switch checked={field.value} onCheckedChange={field.onChange} />
                    </FormControl>
                  </FormItem>
                )}
              />

              <FormField
                control={form.control}
                name="models"
                render={({ field }) => (
                  <FormItem className="rounded-lg space-y-3">
                    <div className="flex flex-wrap items-center justify-between gap-3">
                      <FormLabel>{t('form.models_label')}</FormLabel>
                      <FormField
                        control={form.control}
                        name="allow_all"
                        render={({ field: allowAllField }) => (
                          <FormControl>
                            <div className="flex items-center gap-1.5 text-sm">
                              <span className="text-muted-foreground">{t('form.allow_all_label')}</span>
                              <Checkbox
                                aria-label={t('form.allow_all_label')}
                                aria-describedby={allowAll ? "all-models-hint" : undefined}
                                checked={allowAllField.value}
                                onCheckedChange={(checked) => allowAllField.onChange(checked === true)}
                              />
                            </div>
                          </FormControl>
                        )}
                      />
                    </div>
                    {allowAll && (
                      <p id="all-models-hint" className="text-xs text-muted-foreground">
                        {t("form.allow_all_hint")}
                      </p>
                    )}
                    <FormControl>
                      <div className="space-y-3">
                        <Input
                          placeholder={t('form.search_model_placeholder')}
                          value={modelSearch}
                          onChange={(event) => setModelSearch(event.target.value)}
                          disabled={allowAll}
                        />
                        <div className={cn(
                          "inset-surface border rounded-md p-3 h-48 overflow-y-auto space-y-1.5",
                          allowAll ? "opacity-50 pointer-events-none" : ""
                        )}>
                          {modelsError ? (
                            // 取模型失败时说"无匹配模型"是把失败说成了没有，
                            // 而且这里正等着勾选，更不能让人以为自己没找到
                            <div className="flex flex-col items-start gap-1.5">
                              <p className="text-sm text-status-critical-ink">{t('form.models_load_failed')}</p>
                              <p className="reading break-all text-xs text-muted-foreground">{modelsError}</p>
                              <Button type="button" variant="outline" size="sm" className="gap-1.5" onClick={() => void fetchModels()}>
                                <RefreshCw className="size-3.5" aria-hidden="true" />
                                {t('retry')}
                              </Button>
                            </div>
                          ) : filteredModels.length === 0 ? (
                            <p className="text-sm text-muted-foreground">{t('form.no_model_match')}</p>
                          ) : (
                            filteredModels.map((model) => {
                              const checked = field.value.includes(model.Name);
                              return (
                                <label key={model.ID} className="flex items-center gap-1.5 text-sm cursor-pointer">
                                  <Checkbox
                                    checked={checked}
                                    onCheckedChange={(checkedState) => {
                                      const current = new Set(field.value);
                                      const nextChecked = checkedState === true;
                                      if (nextChecked) {
                                        current.add(model.Name);
                                      } else {
                                        current.delete(model.Name);
                                      }
                                      field.onChange(Array.from(current));
                                    }}
                                    className="border-muted-foreground/50"
                                  />
                                  <div className="flex flex-col">
                                    <span className="text-foreground">{model.Name}</span>
                                  </div>
                                </label>
                              );
                            })
                          )}
                        </div>
                      </div>
                    </FormControl>
                    <FormMessage />
                  </FormItem>
                )}
              />

              <FormField
                control={form.control}
                name="expires_at"
                render={({ field }) => {
                  const selected = field.value ? new Date(field.value) : undefined;
                  const isValidDate = selected && !Number.isNaN(selected.getTime()) ? selected : undefined;
                  return (
                    <FormItem className="grid gap-1.5">
                      <FormLabel>{t('form.expires_label')}</FormLabel>
                      <FormControl>
                        <div className="flex flex-col gap-3">
                          <div className="flex items-center gap-1.5">
                            <Popover open={open} onOpenChange={setOpen} modal={true}>
                              <PopoverTrigger asChild>
                                <Button
                                  variant="outline"
                                  id="date"
                                  className="min-w-0 max-w-48 flex-1 justify-between font-normal"
                                >
                                  {isValidDate ? isValidDate.toLocaleDateString() : t('form.select_date')}
                                  <ChevronDownIcon />
                                </Button>
                              </PopoverTrigger>
                              <PopoverContent className="w-auto overflow-hidden p-0" align="start">
                                <Calendar
                                  mode="single"
                                  selected={isValidDate}
                                  captionLayout="dropdown"
                                  startMonth={new Date()}
                                  disabled={{ before: new Date(new Date().setDate(new Date().getDate() + 1)) }}
                                  endMonth={new Date(new Date().getFullYear() + 10, 11, 31)}
                                  onSelect={(date) => {
                                    field.onChange(date ? localEndOfDayIso(date) : null);
                                    setOpen(false);
                                  }}
                                />
                              </PopoverContent>
                            </Popover>
                            <Button
                              type="button"
                              variant="ghost"
                              size="sm"
                              className="ml-auto text-muted-foreground"
                              onClick={() => {
                                field.onChange(null);
                                setOpen(false);
                              }}
                              disabled={!field.value}
                            >
                              {t('common:actions.reset')}
                            </Button>
                          </div>
                          <p className="text-xs text-muted-foreground">{t('form.expires_hint')}</p>
                        </div>
                      </FormControl>
                      <FormMessage />
                    </FormItem>
                  );
                }}
              />

              {!editingKey && <PrivacyAfterCreate />}
              <DialogFooter>
                <Button type="button" variant="outline" onClick={() => handleDialogOpenChange(false)}>
                  {t('form.cancel')}
                </Button>
                <Button type="submit" disabled={saving}>
                  {saving ? t('form.saving') : t('form.save')}
                </Button>
              </DialogFooter>
            </form>
          </Form>
        </DialogContent>
      </Dialog>

      <AlertDialog open={Boolean(pendingDelete)} onOpenChange={(open) => { if (!open) setPendingDelete(null); }}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t('delete_dialog.title')}</AlertDialogTitle>
            <AlertDialogDescription>
              {pendingDelete ? t('delete_dialog.description', { name: pendingDelete.Name }) : ""}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel
              onClick={() => setPendingDelete(null)}
              disabled={deleteLoading}
            >
              {t('delete_dialog.cancel')}
            </AlertDialogCancel>
            <AlertDialogAction
              onClick={handleDeleteConfirmed}
              className="bg-destructive hover:bg-destructive/90"
              disabled={deleteLoading}
            >
              {deleteLoading ? t('delete_dialog.confirming') : t('delete_dialog.confirm')}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </PageContainer>
  );
}
