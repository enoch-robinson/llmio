import { createContext, useContext, type ComponentProps, type ReactNode } from 'react'
import { Boxes, Eye, Link, ListCollapse, MessageSquare, Pencil, ShieldCheck, Trash2, Zap } from 'lucide-react'
import { Button } from './ui/button'
import { Tooltip, TooltipContent, TooltipTrigger } from './ui/tooltip'
import { cn } from '@/lib/utils'

const icons = {
  edit: Pencil, test: Zap, associate: Link, list: ListCollapse, models: Boxes,
  detail: Eye, io: MessageSquare, privacy: ShieldCheck, audit: ShieldCheck, delete: Trash2,
}
const Compact = createContext(false)

export function RowActions({ children, compact = false, align = 'start' }: {
  children: ReactNode
  compact?: boolean
  align?: 'start' | 'center' | 'end'
}) {
  return (
    <Compact.Provider value={compact}>
      <div data-slot="row-actions" onClick={event => event.stopPropagation()}
        className={cn('flex items-center', compact ? 'gap-1' : 'gap-1.5',
          align === 'center' && 'justify-center', align === 'end' && 'justify-end')}>
        {children}
      </div>
    </Compact.Provider>
  )
}

// Forward Radix trigger props and ref so Sheet and AlertDialog retain focus management.
export function ActionButton({ action, label, hint = label, ...props }: {
  action: keyof typeof icons
  label: string
  hint?: string
} & Omit<ComponentProps<'button'>, 'children' | 'className' | 'style' | 'title'>) {
  const compact = useContext(Compact)
  const Icon = icons[action]
  return (
    <Tooltip delayDuration={350}>
      <TooltipTrigger asChild>
        <Button {...props} type="button" aria-label={label} data-action={action}
          variant={compact ? 'ghost' : 'outline'} size={compact ? 'icon-xs' : 'icon-sm'}
          className={action === 'delete'
            ? 'text-destructive hover:bg-destructive/10 hover:text-destructive dark:hover:bg-destructive/15'
            : undefined}>
          <Icon aria-hidden="true" className={compact ? 'size-3.5' : 'size-4'} />
        </Button>
      </TooltipTrigger>
      <TooltipContent>{hint}</TooltipContent>
    </Tooltip>
  )
}
