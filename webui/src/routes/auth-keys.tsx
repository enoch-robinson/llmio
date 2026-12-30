import { PageContainer, PageHeader } from "@/components/page"
import { Link } from "react-router-dom"
import { formatExpiryMoment } from "@/routes/auth-key-expiry"
import { AuthKeyForm, IoLogHelp } from "@/routes/auth-keys/auth-key-form"
import type { Scope } from "@/lib/privacy"
import { BatchPrivacy } from "@/components/privacy-setup"
import { CreatedPrivacy, PrivacyButton } from "@/components/privacy-button"
import { usePrivacyCoverage } from "@/lib/use-privacy-coverage"
import { usePrivacyManagement } from "@/lib/use-privacy-status"
import { useDialogReturnFocus } from "@/hooks/use-dialog-return-focus"
import { useEditor } from "@/hooks/use-editor"
import { ActionButton, RowActions } from "@/components/row-actions"
import { OpenCodeConfigDialog } from "@/components/opencode-config-dialog"
import { useEffect, useMemo, useRef, useState } from "react";
import { useKeyedResource, useResource } from "@/lib/use-resource";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle
} from "@/components/ui/dialog";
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
  Search,
  ChevronLeft,
  ChevronRight,
  Eye
} from "lucide-react";
import { Panel } from "@/components/panel";
import { ErrorState, ListSkeleton } from "@/components/state-views";
import { MobileInfoItem } from "@/components/mobile-info-item";
import { toast } from "sonner";
import { cn, copyToClipboard } from "@/lib/utils";
import { formatNumber } from "@/lib/format";
import {
  getAuthKeys,
  createAuthKey,
  updateAuthKey,
  deleteAuthKey,
  toggleAuthKeyStatus,
  getModelOptions,
  getOpenCodeModels,
  type AuthKey,
  type AuthKeyPayload,
} from "@/lib/api";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";

type KeyDialog =
  | { kind: "preview" | "opencode" | "delete"; item: AuthKey }
  | { kind: "privacy"; scope: Scope };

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

function MaskedKey({ value, layout }: { value: string; layout: KeyMaskLayout }) {
  const { prefix, dots, suffix } = maskKey(value, layout);
  return (
    <span
      data-slot="masked-key"
      className={cn(
        "inline-flex min-w-0 items-center font-mono leading-5 whitespace-nowrap",
        layout === "desktop" ? "flex-1 text-sm" : "flex-1 text-xs",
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

function LastUsedValue({ value }: { value: string | null }) {
  const { t } = useTranslation("auth-keys");
  if (!value) return <span>{t("table.not_used")}</span>;
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return <span>{value}</span>;
  const short = date.toLocaleString(undefined, {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
  });
  const full = formatExpiryMoment(value);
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

function KeyIconButton({ label, onClick, active, icon: Icon }: {
  label: string;
  onClick: () => void;
  active?: boolean;
  icon: typeof Eye;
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
          <Icon className="size-4" aria-hidden="true" />
        </Button>
      </TooltipTrigger>
      <TooltipContent>{label}</TooltipContent>
    </Tooltip>
  );
}


/**
 * 有效期。过期不只把日期染红——颜色单独承载含义时色盲用户读不到，
 * 因此同时给出"已过期"三个字（与 StatusMark 同一条规矩）。
 */
function ExpiryValue({ item }: { item: AuthKey }) {
  const { t } = useTranslation('auth-keys');
  const expired = item.ExpiresAt && new Date(item.ExpiresAt) < new Date();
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
  const { t } = useTranslation(['auth-keys', 'common', 'privacy']);
  const editor = useEditor<AuthKey>();
  const [dialog, setDialog] = useState<KeyDialog>();
  const closeDialog = () => setDialog(undefined);
  const previewKey = dialog?.kind === "preview" ? dialog.item : undefined;
  const openCodeKey = dialog?.kind === "opencode" ? dialog.item : undefined;
  const pendingDelete = dialog?.kind === "delete" ? dialog.item : undefined;
  const [query, setQuery] = useState<{
    page: number;
    pageSize: number;
    search: string;
    status: "all" | "active" | "inactive";
    scope: "all" | "allow" | "restricted";
  }>({ page: 1, pageSize: 20, search: "", status: "all", scope: "all" });
  const { page, pageSize, search, status, scope } = query;
  const [{ total, pages }, setPagination] = useState({ total: 0, pages: 0 });
  const [searchInput, setSearchInput] = useState("");
  const [pendingStatus, setPendingStatus] = useState(() => new Map<number, boolean>());
  const [deleteLoading, setDeleteLoading] = useState(false);
  const previewFocus = useDialogReturnFocus();
  const editorFocus = useDialogReturnFocus();
  const [copiedKeyId, setCopiedKeyId] = useState<number | null>(null);
  const copyTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const copyRequest = useRef(0);
  const openCode = useKeyedResource(getOpenCodeModels, openCodeKey?.ID);
  const modelOptions = useResource(getModelOptions, { report: console.error });

  const filterOptions = {
    status: { active: t("filters.status_active"), inactive: t("filters.status_inactive") },
    scope: { allow: t("filters.scope_all_models"), restricted: t("filters.scope_restricted") },
  };

  const loadList = useMemo(() => ({
    withSignal: async (signal: AbortSignal) => {
      const response = await getAuthKeys({
        page,
        page_size: pageSize,
        status: status === "all" ? undefined : status,
        allow_all: scope === "all" ? undefined : scope === "allow" ? "true" : "false",
        search: search || undefined,
      });
      if (signal.aborted) return;
      const lastPage = Math.max(response.pages, 1);
      if (page > lastPage) {
        setQuery(current => ({ ...current, page: lastPage }));
        return;
      }
      // 纠偏、加载和重试期间只保留上次有效的分页统计。
      setPagination({ total: response.total, pages: response.pages });
      return response.data;
    },
  }), [page, pageSize, status, scope, search]);
  const { data: list = [], loading, error: loadError, retry: refreshList } = useResource(loadList, {
    report: console.error,
    keep: "always",
  });
  const authKeys = loading || loadError !== undefined ? [] : list;

  useEffect(() => () => {
    copyRequest.current += 1;
    if (copyTimer.current) clearTimeout(copyTimer.current);
  }, []);

  useEffect(() => {
    const term = searchInput.trim();
    if (term === search) return;
    const timer = setTimeout(() => {
      setQuery(current => ({ ...current, search: term, page: 1 }));
    }, 400);
    return () => clearTimeout(timer);
  }, [searchInput, search]);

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

  const reportFailure = (action: "save_failed" | "toggle_failed" | "delete_failed", error: unknown) => {
    console.error(error);
    const message = error instanceof Error ? error.message : t("common:unknown");
    toast.error(t(`toast.${action}`, { message }));
  };

  const onSubmit = (payload: AuthKeyPayload, configure: boolean) => {
    return editor.save(
      async () => {
        const saved = editor.editing
          ? await updateAuthKey(editor.editing.ID, payload)
          : await createAuthKey(payload);
        refreshList();
        return saved;
      },
      saved => {
        if (!editor.editing && configure) {
          setDialog({ kind: "privacy", scope: { kind: "auth_key_ids", id: saved.ID, name: saved.Name } });
        }
      },
      error => reportFailure("save_failed", error),
    );
  };

  const handleToggleStatus = async (id: number, checked: boolean) => {
    setPendingStatus(current => new Map(current).set(id, checked));
    try {
      await toggleAuthKeyStatus(id);
      refreshList();
    } catch (error) {
      reportFailure("toggle_failed", error);
    } finally {
      setPendingStatus(current => {
        const next = new Map(current);
        next.delete(id);
        return next;
      });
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
      reportFailure("delete_failed", error);
    } finally {
      setDeleteLoading(false);
    }
  };

  const handlePageSizeChange = (size: number) => {
    if (size === pageSize) return;
    setQuery({ ...query, page: 1, pageSize: size });
  };

  /**
   * 判"筛过"用输入框原文而不是防抖后的词：敲下第一个字符时列表还没重取，
   * 此时说"暂无数据"是错的，说"没有符合筛选条件"才对。
   */
  const hasFilter =
    searchInput.trim() !== "" || status !== "all" || scope !== "all";

  const showPrivacy = usePrivacyManagement();
  const coverage = usePrivacyCoverage("auth_key_ids", list);

  const renderActions = (item: AuthKey) => (
    <RowActions>
      <ActionButton action="edit" label={t('common:actions.edit')} onClick={() => editor.begin(item)} />
      <ActionButton action="list" label={t("opencode.action")} onClick={() => setDialog({ kind: "opencode", item })} />
      <ActionButton action="delete" label={t('common:actions.delete')} onClick={() => setDialog({ kind: "delete", item })} />
    </RowActions>
  );

  const renderKey = (item: AuthKey, layout: KeyMaskLayout) => {
    const copied = copiedKeyId === item.ID;
    const CopyIcon = copied ? Check : Copy;
    return (
      <div className={cn("flex min-w-0 items-center justify-between", layout === "desktop" ? "gap-3" : "gap-1.5")}>
        <MaskedKey value={item.Key} layout={layout} />
        <div className="flex shrink-0 items-center gap-1.5">
          <KeyIconButton label={t("aria.show_key")} onClick={() => setDialog({ kind: "preview", item })} icon={Eye} />
          <KeyIconButton
            label={copied ? t("aria.copied_key") : t("aria.copy_key")}
            onClick={() => void handleCopyKey(item)}
            active={copied}
            icon={CopyIcon}
          />
        </div>
      </div>
    );
  };

  const rows = authKeys.map(key => {
    const pending = pendingStatus.get(key.ID);
    const item = pending === undefined ? key : { ...key, Status: pending };
    const models = item.Models ?? [];
    const uses = formatNumber(item.UsageCount);
    return {
      item,
      actions: renderActions(item),
      privacy: showPrivacy && (
        <PrivacyButton summary={coverage(item.ID)} target={{ kind: "auth_key_ids", id: item.ID, name: item.Name }} />
      ),
      status: item.Status ? filterOptions.status.active : filterOptions.status.inactive,
      allModels: item.AllowAll && <Badge>{t("table.all_models")}</Badge>,
      modelBadges: !item.AllowAll && models.length > 0 && (
        <div className="flex flex-wrap gap-1.5 sm:max-w-56 sm:gap-(--space-micro)">
          {models.slice(0, 3).map(model => <Badge key={model} variant="outline">{model}</Badge>)}
          {models.length > 3 && <Badge variant="outline">+{models.length - 3}</Badge>}
        </div>
      ),
      ioLog: (
        <Badge variant={item.IOLog ? "default" : "outline"}>
          {item.IOLog ? t("table.io_log_on") : t("table.io_log_off")}
        </Badge>
      ),
      expiry: <ExpiryValue item={item} />,
      usage: (
        <Link
          to={`/logs?authKey=${item.ID}`}
          aria-label={t("aria.view_logs", { uses })}
          className="text-primary tabular-nums underline-offset-4 hover:underline"
        >
          {uses}
        </Link>
      ),
      lastUsed: <LastUsedValue value={item.LastUsedAt} />,
      toggle: (
        <Switch
          checked={item.Status}
          disabled={pending !== undefined}
          onCheckedChange={checked => handleToggleStatus(item.ID, checked)}
          aria-label={t("aria.toggle_status")}
        />
      ),
    };
  });

  return (
    <PageContainer>
      {dialog?.kind === "privacy" && <CreatedPrivacy scope={dialog.scope} close={closeDialog} />}
      <PageHeader title={t('title')}>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
          <BatchPrivacy kind="auth_key_ids" options={() => new Map(authKeys.map(k => [String(k.ID), k.Name]))} />
          <Button onClick={() => editor.begin()} className="shrink-0 gap-1.5">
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
          {(["status", "scope"] as const).map(name => {
            const label = t(name === "status" ? "filters.status" : "filters.scope");
            const id = "key-" + name;
            return (
              <div key={name} className={cn("flex flex-col gap-1.5 text-xs lg:min-w-0", name === "scope" && "col-span-2 sm:col-span-1")}>
                <Label htmlFor={id} className="text-xs text-muted-foreground">{label}</Label>
                <Select value={query[name]} onValueChange={value => setQuery({ ...query, [name]: value, page: 1 })}>
                  <SelectTrigger id={id} className="w-full">
                    <SelectValue placeholder={label} />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="all">{t("common:status.all")}</SelectItem>
                    {Object.entries(filterOptions[name]).map(([value, text]) => (
                      <SelectItem key={value} value={value}>{text}</SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
            );
          })}
        </div>
      </div>

        {loadError !== undefined ? (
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
                          {showPrivacy && <TableHead>{t('privacy:title')}</TableHead>}
                          <TableHead>{t('table.actions')}</TableHead>
                        </TableRow>
                    </TableHeader>
                    <TableBody>
                      {rows.map(row => (
                        <TableRow key={row.item.ID}>
                          <TableCell className="font-medium">{row.item.Name}</TableCell>
                          <TableCell className="w-[320px] min-w-[288px]">
                            {renderKey(row.item, "desktop")}
                          </TableCell>
                          <TableCell>{row.allModels || row.modelBadges}</TableCell>
                          <TableCell>{row.ioLog}</TableCell>
                          <TableCell>{row.expiry}</TableCell>
                          <TableCell>
                            <div className="flex flex-col">{row.usage}</div>
                          </TableCell>
                          <TableCell className="max-2xl:[&_time]:block max-2xl:[&_time]:max-w-24 max-2xl:[&_time]:whitespace-normal">
                            {row.lastUsed}
                          </TableCell>
                          <TableCell>
                            <div className="flex items-center gap-1.5">{row.toggle}</div>
                          </TableCell>
                          {showPrivacy && <TableCell>{row.privacy}</TableCell>}
                          <TableCell>{row.actions}</TableCell>
                        </TableRow>
                      ))}
                    </TableBody>
                  </Table>
                </div>
              </div>
              <div className="sm:hidden flex-1 min-h-0 overflow-y-auto panel-rows divide-y divide-border">
                {rows.map(row => {
                  const { item, status } = row;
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
                          {status}
                        </span>
                      </div>
                      <div className="inset-surface rounded-md border bg-muted/20 p-3 space-y-1.5">
                        <p className="text-xs text-muted-foreground">{t('mobile.key_section')}</p>
                        {renderKey(item, "mobile")}
                      </div>
                      <div className="grid grid-cols-2 gap-3 text-xs">
                        <MobileInfoItem
                          label={t('mobile.scope')}
                          value={row.allModels || <Badge variant="outline">{t('table.specified_models')}</Badge>}
                        />
                        <div className="space-y-1">
                          <div className="flex items-center gap-(--space-micro)">
                            <p className="text-[11px] text-muted-foreground uppercase tracking-wide">{t('mobile.io_log')}</p>
                            <IoLogHelp />
                          </div>
                          <div className="text-sm font-medium break-words">{row.ioLog}</div>
                        </div>
                        <MobileInfoItem label={t("mobile.expires_at")} value={row.expiry} />
                        <MobileInfoItem label={t("mobile.usage_count")} value={row.usage} />
                        <MobileInfoItem label={t("mobile.last_used")} value={row.lastUsed} />
                      </div>
                      {row.modelBadges}
                      <div className="inset-surface flex items-center justify-between rounded-md border bg-muted/30 px-3 py-1.5">
                        <p className="text-xs text-muted-foreground">{t('mobile.enable_status')}</p>
                        <div className="flex items-center gap-1.5">
                          <span className="text-sm font-medium">{status}</span>
                          {row.toggle}
                        </div>
                      </div>
                      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1.5">
                        {row.privacy}
                        {row.actions}
                      </div>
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
            {["prev", "next"].map(direction => {
              const prev = direction === "prev";
              const Icon = prev ? ChevronLeft : ChevronRight;
              return (
                <Button
                  key={direction}
                  variant="outline"
                  size="icon"
                  onClick={() => setQuery({ ...query, page: page + (prev ? -1 : 1) })}
                  disabled={prev ? page === 1 : page >= pages}
                  aria-label={t(prev ? "common:pagination.prev" : "common:pagination.next")}
                >
                  <Icon className="size-4" />
                </Button>
              );
            })}
          </div>
        </div>
      </div>

      <Dialog open={Boolean(previewKey)} onOpenChange={closeDialog}>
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
          onOpenChange={closeDialog}
          keyName={openCodeKey.Name}
          allowAll={openCodeKey.AllowAll}
          keyModels={openCodeKey.Models}
          availableModels={openCode.data ?? { responses: [], chat: [] }}
          modelsLoading={openCode.loading}
          modelsRefreshing={openCode.refreshing}
          modelsError={openCode.error}
          onRetryModels={openCode.retry}
        />
      )}

      <Dialog open={editor.open} onOpenChange={editor.close}>
        <DialogContent {...editorFocus} className="max-h-[90dvh] grid-cols-1 overflow-y-auto sm:max-w-2xl" aria-describedby={undefined}>
          <DialogHeader>
            <DialogTitle>{t(editor.editing ? "form.edit_title" : "form.create_title")}</DialogTitle>
          </DialogHeader>
          {editor.open && (
            <AuthKeyForm
              editing={editor.editing}
              saving={editor.saving}
              options={modelOptions}
              onSubmit={onSubmit}
            />
          )}
        </DialogContent>
      </Dialog>

      <AlertDialog open={Boolean(pendingDelete)} onOpenChange={closeDialog}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t('delete_dialog.title')}</AlertDialogTitle>
            <AlertDialogDescription>
              {pendingDelete ? t('delete_dialog.description', { name: pendingDelete.Name }) : ""}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deleteLoading}>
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
