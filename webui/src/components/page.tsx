import type { ReactNode } from "react"
import { cn } from "@/lib/utils"

export function PageContainer({ children }: { children: ReactNode }) {
  return <div className="flex h-full min-h-0 min-w-0 flex-col gap-(--space-related)">{children}</div>
}

export function PageHeader({ title, children }: { title: ReactNode; children?: ReactNode }) {
  return (
    <header className="flex shrink-0 flex-wrap items-center gap-1.5">
      <h1 className="me-auto flex min-h-9 min-w-0 items-center gap-1.5 text-xl font-semibold tracking-tight">
        {title}
      </h1>
      {children}
    </header>
  )
}

export function PageContent({ children, className }: { children: ReactNode; className?: string }) {
  return <div className={cn("min-h-0 min-w-0 flex-1 overflow-y-auto -m-(--space-micro) p-(--space-micro)", className)}>{children}</div>
}
