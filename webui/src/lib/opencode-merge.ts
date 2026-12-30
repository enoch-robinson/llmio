import { parseTree, type Node, type ParseError } from "jsonc-parser"
import type { OpenCodeProvider } from "./opencode-config"

export const maxConfigBytes = 2 * 1024 * 1024

export class OpenCodeMergeConflict extends Error {
  readonly value: string

  constructor(code: "conflict" | "environment", value: string) {
    super(code)
    this.value = value
  }
}

function objectProperty(object: Node, key: string) {
  const matches = object.children?.filter(item => item.children?.[0].value === key) ?? []
  const value = matches[0]?.children?.[1]
  if (matches.length > 1 || (value && value.type !== "object")) throw new Error("invalid")
  return value
}

function referencesEnv(node: Node, env: string): boolean {
  if (node.type === "string") {
    const value = String(node.value).toUpperCase()
    return value === env || value.includes(`{ENV:${env}}`)
  }
  return node.children?.some(child => referencesEnv(child, env)) ?? false
}

// Insert before existing properties. Never round-trip existing configuration
// through JSON.stringify: comments, trailing commas and large numbers matter.
export function mergeOpenCodeProviders(source: string, additions: Record<string, OpenCodeProvider>) {
  const entries = Object.values(additions)
  if (!entries.length) throw new Error("invalid")
  const bom = source.startsWith("\uFEFF") ? "\uFEFF" : ""
  const content = source.slice(bom.length)
  const errors: ParseError[] = []
  const root = parseTree(content, errors, { allowTrailingComma: true })
  if (errors.length || root?.type !== "object") throw new Error("invalid")
  const providers = objectProperty(root, "providers")
  for (const group of [providers, objectProperty(root, "provider")]) {
    for (const property of group?.children ?? []) {
      const id = property.children?.[0].value
      if (Object.hasOwn(additions, id)) throw new OpenCodeMergeConflict("conflict", id)
    }
  }
  const variables = new Set(entries.flatMap(provider => provider.env))
  for (const env of variables) {
    if (referencesEnv(root, env)) throw new OpenCodeMergeConflict("environment", env)
  }
  const parent = providers ?? root
  const start = parent.offset + 1
  const eol = content.includes("\r\n") ? "\r\n" : "\n"
  const unit = content.match(/\n([ \t]{1,10})"/)?.[1] ?? "  "
  const indent = providers ? unit.repeat(2) : unit
  const entry = providers ? additions : { providers: additions }
  const insertion = JSON.stringify(entry, null, unit)
    .split("\n").slice(1, -1).map(line => (providers ? unit : "") + line).join(eol)
  const tail = content.slice(start)
  const separator = parent.children?.length ? "," : ""
  const padding = /^\s*[\r\n]/.test(tail) ? "" : eol + (parent.children?.length ? indent : indent.slice(unit.length))
  return bom + content.slice(0, start) + eol + insertion + separator + padding + tail
}

export function mergeOpenCodeProvider(source: string, id: string, provider: OpenCodeProvider) {
  return mergeOpenCodeProviders(source, { [id]: provider })
}
