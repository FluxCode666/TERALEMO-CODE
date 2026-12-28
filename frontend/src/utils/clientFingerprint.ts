import type { ClientFingerprint } from '@/types'

export function hasClientFingerprint(fp?: ClientFingerprint | null): fp is ClientFingerprint {
  if (!fp) return false
  return Object.values(fp).some((v) => typeof v === 'string' && v.trim() !== '')
}

/** 把指纹压成一行便于在表格里快速辨认；完整内容放 title。 */
export function formatClientFingerprintSummary(fp?: ClientFingerprint | null): string {
  if (!hasClientFingerprint(fp)) return ''
  const parts: string[] = []
  const identity = [fp.x_app, fp.originator].filter(Boolean).join(' / ')
  if (identity) parts.push(identity)
  if (fp.client_version) parts.push(`v${fp.client_version}`)
  const sdk = [fp.sdk_lang, fp.sdk_version].filter(Boolean).join(' ')
  if (sdk) parts.push(sdk)
  const runtime = [fp.runtime, fp.runtime_version].filter(Boolean).join(' ')
  if (runtime) parts.push(runtime)
  const platform = [fp.os, fp.arch].filter(Boolean).join('/')
  if (platform) parts.push(platform)
  if (fp.device_id) parts.push(`dev ${fp.device_id.slice(0, 8)}`)
  // 只有协议头、没有任何 SDK/身份信息的请求（常见于只伪造了 UA 的客户端），不能显示成空白
  if (parts.length === 0) {
    if (fp.anthropic_version) parts.push(`anthropic-version ${fp.anthropic_version}`)
    if (fp.anthropic_beta) parts.push(`anthropic-beta ${fp.anthropic_beta}`)
    if (fp.openai_beta) parts.push(`openai-beta ${fp.openai_beta}`)
  }
  return parts.join(' · ')
}

/** 指纹完整字段的逐行文本，用于悬停提示。 */
export function formatClientFingerprintDetail(fp?: ClientFingerprint | null): string {
  if (!hasClientFingerprint(fp)) return ''
  const lines: string[] = []
  const add = (label: string, value?: string) => {
    if (value) lines.push(`${label}: ${value}`)
  }
  add('X-App', fp.x_app)
  add('Originator', fp.originator)
  add('Version', fp.client_version)
  add('SDK', [fp.sdk_lang, fp.sdk_version].filter(Boolean).join(' '))
  add('Runtime', [fp.runtime, fp.runtime_version].filter(Boolean).join(' '))
  add('OS/Arch', [fp.os, fp.arch].filter(Boolean).join('/'))
  add('Anthropic-Beta', fp.anthropic_beta)
  add('Anthropic-Version', fp.anthropic_version)
  add('OpenAI-Beta', fp.openai_beta)
  add('Device', fp.device_id)
  return lines.join('\n')
}
