import type { ReactNode } from "react"
import { CircleHelp } from "lucide-react"
import { Button } from "./ui/button"
import { Popover, PopoverContent, PopoverTrigger } from "./ui/popover"

export function HelpPopover({ label, children }: { label: string; children: ReactNode }) {
  return (
    <Popover>
      <PopoverTrigger asChild>
        <Button type="button" variant="ghost" size="icon" className="size-6 shrink-0 text-muted-foreground" aria-label={label}>
          <CircleHelp className="size-3.5" aria-hidden="true" />
        </Button>
      </PopoverTrigger>
      <PopoverContent
        aria-label={label}
        align="start"
        className="w-80 max-w-[calc(100vw-2rem)] p-3 text-sm leading-relaxed"
      >
        {children}
      </PopoverContent>
    </Popover>
  )
}
