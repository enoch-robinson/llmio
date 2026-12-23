import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Check, ChevronDown, Search } from 'lucide-react'
import { getAuthKeysList, getModelOptions } from '@/lib/api'
import { cn } from '@/lib/utils'
import { Badge } from './ui/badge'
import { Button } from './ui/button'
import { Input } from './ui/input'
import { Popover, PopoverContent, PopoverTrigger } from './ui/popover'

type Catalog = 'keys' | 'models'
type Options = Map<string, string>

// Fetch the lightweight key directory, never the credential list.
async function loadNames(source: Catalog): Promise<Options> {
  if (source === 'keys') {
    const keys = await getAuthKeysList()
    return new Map(keys.filter(k => k.id > 0).map(k => [String(k.id), `#${k.id} · ${k.name}`]))
  }
  return new Map((await getModelOptions()).map(m => [m.Name, m.Name]))
}

export function PrivacyPicker({ label, empty, values, options, source, custom, single, disabled, change }: {
  label: string
  empty: string
  values: string[]
  options?: Options
  source?: Catalog
  custom?: 'id' | 'name'
  single?: boolean
  disabled?: boolean
  change: (values: string[]) => void
}) {
  const { t } = useTranslation('privacy')
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [names, setNames] = useState<Options>()
  const [failed, setFailed] = useState(false)
  const resolveKeys = source === 'keys' && !disabled && values.length > 0 && !names
  useEffect(() => {
    if (!source || !(open || resolveKeys)) return
    let current = true
    loadNames(source).then(result => {
      if (current) setNames(result)
    }).catch(() => { if (current) setFailed(true) })
    return () => { current = false }
  }, [open, source, resolveKeys])

  function toggle(next: boolean) {
    setOpen(next)
    setQuery('')
    setFailed(false)
  }
  function choose(value: string) {
    if (single) {
      change([value])
      toggle(false)
    } else {
      change(values.includes(value) ? values.filter(v => v !== value) : [...values, value])
      setQuery('')
    }
  }
  const display = (value: string) => names?.get(value) ?? options?.get(value) ??
    (source === 'keys' ? `#${value}` : value)
  const selected = values.map(display).join(', ')
  const choices = new Map<string, string>()
  const term = query.trim()
  if (open) {
    values.forEach(v => choices.set(v, display(v)))
    options?.forEach((name, v) => choices.set(v, name))
    names?.forEach((name, v) => choices.set(v, name))
    if (term && !choices.has(term) && (custom === 'name' ||
      (custom === 'id' && /^[1-9]\d*$/.test(term) && Number.isSafeInteger(Number(term))))) {
      choices.set(term, t('useValue', { value: term }))
    }
  }
  const matches = Array.from(choices).filter(([, name]) => name.toLowerCase().includes(term.toLowerCase()))
  return (
    <div className="grid min-w-0 grid-cols-1 gap-1.5 text-sm font-medium">
      <span>{label}</span>
      <Popover open={open} onOpenChange={toggle}>
        <PopoverTrigger asChild>
          <Button type="button" variant="outline" disabled={disabled} aria-label={label}
            title={selected || empty} className="w-full min-w-0 justify-between px-3 font-normal">
            <span className={cn('min-w-0 flex-1 truncate text-start', !values.length && 'text-muted-foreground')}>
              {selected || empty}
            </span>
            {values.length > 1 && <Badge variant="secondary">{values.length}</Badge>}
            <ChevronDown aria-hidden="true" className="size-4 text-muted-foreground" />
          </Button>
        </PopoverTrigger>
        <PopoverContent align="start" className="inset-menu flex max-h-(--radix-popover-content-available-height) w-[max(15rem,var(--radix-popover-trigger-width))] max-w-[calc(100vw-var(--space-block))] flex-col p-(--frame-pad)">
          <div className="flex shrink-0 items-center gap-1.5 border-b px-3 focus-within:border-ring">
            <Search aria-hidden="true" className="size-4 text-muted-foreground" />
            <Input value={query} onChange={e => setQuery(e.target.value)} autoComplete="off"
              className="min-w-0 border-0 px-0 shadow-none focus-visible:ring-0 dark:bg-transparent"
              placeholder={t('search')} aria-label={t('search')} />
          </div>
          <div className="mt-(--space-micro) max-h-[min(16.5rem,45dvh)] overflow-y-auto">
            {!term && (
              <Button type="button" variant="ghost" className="w-full justify-between rounded-(--inner-radius) px-3 text-muted-foreground focus-visible:ring-inset"
                onClick={() => { change([]); toggle(false) }}>
                {empty}{!values.length && <Check />}
              </Button>
            )}
            {failed && <p role="alert" className="p-3 text-xs text-destructive">{t('catalogFailed')}</p>}
            {source && !names && !failed && <p role="status" className="p-3 text-xs">{t('loadingPrivacy')}</p>}
            {matches.map(([value, name]) => (
              <Button key={value} type="button" variant="ghost" aria-pressed={values.includes(value)}
                className="h-auto min-h-(--control-md) w-full justify-between rounded-(--inner-radius) px-3 py-1.5 text-start font-normal focus-visible:ring-inset aria-pressed:bg-accent"
                onClick={() => choose(value)}>
                <span className="min-w-0 whitespace-normal break-all">{name}</span>
                {values.includes(value) && <Check className="text-primary" />}
              </Button>
            ))}
            {!matches.length && (!source || names) && <p className="p-3 text-xs text-muted-foreground">{t('empty')}</p>}
          </div>
        </PopoverContent>
      </Popover>
    </div>
  )
}
