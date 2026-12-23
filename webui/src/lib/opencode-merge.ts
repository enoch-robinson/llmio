import { parseTree, type Node, type ParseError } from "jsonc-parser"
import type { buildOpenCodeProvider } from "./opencode-config"

export const maxConfigBytes = 2 * 1024 * 1024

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
export function mergeOpenCodeProvider(
  source: string,
  id: string,
  provider: ReturnType<typeof buildOpenCodeProvider>["provider"],
) {
  const bom = source.startsWith("\uFEFF") ? "\uFEFF" : ""
  const content = source.slice(bom.length)
  const errors: ParseError[] = []
  const root = parseTree(content, errors, { allowTrailingComma: true })
  if (errors.length || root?.type !== "object") throw new Error("invalid")
  const providers = objectProperty(root, "providers")
  for (const group of [providers, objectProperty(root, "provider")]) {
    if (group?.children?.some(property => property.children?.[0].value === id)) throw new Error("conflict")
  }
  if (referencesEnv(root, provider.env[0])) throw new Error("environment")
  const parent = providers ?? root
  const start = parent.offset + 1
  const eol = content.includes("\r\n") ? "\r\n" : "\n"
  const unit = content.match(/\n([ \t]{1,10})"/)?.[1] ?? "  "
  const indent = providers ? unit.repeat(2) : unit
  const entry = providers ? { [id]: provider } : { providers: { [id]: provider } }
  const insertion = JSON.stringify(entry, null, unit)
    .split("\n").slice(1, -1).map(line => (providers ? unit : "") + line).join(eol)
  const tail = content.slice(start)
  const separator = parent.children?.length ? "," : ""
  const padding = /^\s*[\r\n]/.test(tail) ? "" : eol + (parent.children?.length ? indent : indent.slice(unit.length))
  return bom + content.slice(0, start) + eol + insertion + separator + padding + tail
}
