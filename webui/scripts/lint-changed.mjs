import { execFileSync } from "node:child_process"
import { ESLint } from "eslint"

// Include staged, unstaged and new files. Never interpolate filenames into a shell.
const files = (...args) => execFileSync("git", args, { encoding: "utf8" }).split("\0").filter(Boolean)
const changed = new Set([
  ...files("diff", "--relative", "--name-only", "--diff-filter=ACMRT", "-z", "HEAD", "--", "."),
  ...files("ls-files", "--others", "--exclude-standard", "-z", "--", "."),
])
const full = [...changed].some(f => /^(?:eslint\.config\.|package\.json|bunfig\.toml$|bun\.lockb?$|tsconfig)/.test(f))
const targets = full ? ["."] : [...changed].filter(f => /\.[cm]?[jt]sx?$/.test(f))
if (targets.length) {
  const eslint = new ESLint({ globInputPaths: false })
  const results = await eslint.lintFiles(targets)
  const report = (await eslint.loadFormatter("stylish")).format(results)
  if (report) console.log(report)
  if (results.some(result => result.errorCount)) process.exitCode = 1
}
