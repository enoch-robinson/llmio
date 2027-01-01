import { execFileSync } from 'node:child_process'
import { readFileSync, statSync } from 'node:fs'
import { resolve } from 'node:path'

const binary = resolve(process.env.BINARY || './llmio')
const format = process.env.FORMAT || 'text'
try {
  if (!['text', 'json'].includes(format)) throw new Error()
  if (!statSync(binary).isFile() || !readFileSync(binary).includes('llmio version=%s commit=%s')) throw new Error()
  const info = execFileSync(binary, ['--version', `--format=${format}`], {
    encoding: 'utf8', timeout: 5000, stdio: 'pipe', env: { PATH: process.env.PATH, LLMIO_DB_PATH: `${binary}/disabled.db` },
  })
  process.stdout.write(info)
} catch {
  const error = '无法读取构建身份，请用 make build 构建新版程序，或指定 BINARY 为可信的本机产物（FORMAT=text|json）'
  console.log(format === 'json' ? JSON.stringify({ ok: false, error }) : error)
  process.exitCode = 1
}
