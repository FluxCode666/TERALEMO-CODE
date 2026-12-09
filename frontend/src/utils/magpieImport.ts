import type { GroupPlatform } from '@/types'

/**
 * magpie (https://usemagpie.ai) 的「Add to magpie」导入链接。
 *
 * 用网页链接 `https://usemagpie.ai/import#<参数>` 而不是 `magpie://import?<参数>`：
 * 参数放在 # 片段里不会发往 usemagpie.ai；已安装 magpie 时由它打开，未安装时页面引导下载，
 * 不需要像 CC Switch 那样靠焦点猜测协议是否注册成功。
 *
 * 不带 key：完整 Key 只在创建时显示一次，用户在 magpie 的确认对话框里粘贴自己保存的 Key。
 * 不带 balance：magpie 认识 sub2api，会自己去问 /v1/usage 查余额。
 * 不带 models：magpie 读 /v1/models（按 Key 所属分组返回）。
 *
 * 参数说明见 https://usemagpie.ai/docs/zh/import。
 */
export const MAGPIE_IMPORT_URL = 'https://usemagpie.ai/import'

const MAX_NAME_LENGTH = 80
const MAX_ID_LENGTH = 48

/** 经 OpenAI 网关转发的平台：提供 Chat Completions 与 Responses。 */
const OPENAI_GATEWAY_PLATFORMS = new Set<string>([
  'openai',
  'grok',
  'image',
  'video',
  'kimi',
  'zhipu',
  'deepseek',
  'minimax',
  'opencode_go',
  'command_code',
  'cline'
])

/** models.dev 供应商 id，只登记确定存在的，用于补全上下文长度、推理档位与价格。 */
const MAGPIE_CATALOG_BY_PLATFORM: Record<string, string> = {
  anthropic: 'anthropic',
  typesafe: 'anthropic',
  openai: 'openai',
  gemini: 'google',
  // 文档说可用逗号填多个，但 magpie 0.1.5560 实测多个 id 时一个模型都读不到，只填一个。
  antigravity: 'anthropic',
  grok: 'xai',
  deepseek: 'deepseek'
}

export interface MagpieEndpoints {
  anthropic?: string
  chat?: string
  responses?: string
  gemini?: string
}

export interface MagpieImportInput {
  /** 网关地址（api_base_url 或当前站点 origin），可带或不带结尾的 /v1。 */
  baseUrl: string
  platform?: GroupPlatform | null
  siteName: string
  groupName?: string | null
  groupId?: number | null
  /** 当前站点 origin，用于 website / keys 链接；不是 https 时不带。 */
  siteOrigin?: string
  /** 站点 Logo，只有 https 绝对地址（或在 https 站点上的相对路径）才带。 */
  siteLogo?: string | null
}

/** 去掉结尾斜杠与 /v1，得到网关根地址。 */
export function magpieGatewayRoot(baseUrl: string): string {
  return baseUrl
    .trim()
    .replace(/\/+$/, '')
    .replace(/\/v1$/, '')
}

export function resolveMagpieEndpoints(
  platform: GroupPlatform | undefined | null,
  baseUrl: string
): MagpieEndpoints {
  const root = magpieGatewayRoot(baseUrl)
  const resolved = platform || 'anthropic'

  if (resolved === 'gemini') {
    return { gemini: `${root}/v1beta` }
  }
  if (resolved === 'antigravity') {
    return {
      anthropic: `${root}/antigravity`,
      gemini: `${root}/antigravity/v1beta`
    }
  }
  if (OPENAI_GATEWAY_PLATFORMS.has(resolved)) {
    return {
      chat: `${root}/v1`,
      responses: `${root}/v1`
    }
  }
  // anthropic、typesafe、composite 及未知平台都走 Anthropic Messages。
  return { anthropic: root }
}

function slugify(value: string): string {
  return value
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
}

function hostnameOf(url: string): string {
  try {
    return new URL(url).hostname
  } catch {
    return ''
  }
}

/**
 * magpie 里的供应商 id（Agent 用 `id/model` 选模型）。同一 id 再次导入会变成「替换」，
 * 所以带上分组，避免同一站点的 Claude 分组与 OpenAI 分组互相覆盖。
 */
export function buildMagpieProviderId(input: MagpieImportInput): string {
  const site =
    slugify(input.siteName) ||
    slugify(hostnameOf(input.baseUrl).replace(/^(www|api)\./, '')) ||
    'sub2api'
  const group =
    slugify(input.groupName || '') ||
    [input.platform || 'anthropic', input.groupId ?? ''].filter(Boolean).join('-')
  const id = `${site}-${slugify(group)}`.slice(0, MAX_ID_LENGTH)
  return id.replace(/-+$/, '')
}

export function buildMagpieProviderName(siteName: string, groupName?: string | null): string {
  const site = siteName.trim() || 'sub2api'
  const group = (groupName || '').trim()
  const name = group ? `${site} · ${group}` : site
  return Array.from(name).slice(0, MAX_NAME_LENGTH).join('')
}

function httpsOrigin(origin?: string): string {
  if (!origin) return ''
  try {
    const url = new URL(origin)
    return url.protocol === 'https:' ? url.origin : ''
  } catch {
    return ''
  }
}

function resolveIconUrl(siteLogo: string | null | undefined, origin: string): string {
  const logo = (siteLogo || '').trim()
  if (!logo || logo.startsWith('data:')) return ''
  try {
    const url = origin ? new URL(logo, origin) : new URL(logo)
    return url.protocol === 'https:' ? url.toString() : ''
  } catch {
    return ''
  }
}

export function buildMagpieImportUrl(input: MagpieImportInput): string {
  const params = new URLSearchParams()
  params.set('name', buildMagpieProviderName(input.siteName, input.groupName))
  params.set('id', buildMagpieProviderId(input))

  const endpoints = resolveMagpieEndpoints(input.platform, input.baseUrl)
  for (const key of ['anthropic', 'chat', 'responses', 'gemini'] as const) {
    const value = endpoints[key]
    if (value) params.set(key, value)
  }

  const catalog = MAGPIE_CATALOG_BY_PLATFORM[input.platform || 'anthropic']
  if (catalog) params.set('catalog', catalog)

  const origin = httpsOrigin(input.siteOrigin)
  if (origin) {
    params.set('website', origin)
    params.set('keys', `${origin}/keys`)
  }
  const icon = resolveIconUrl(input.siteLogo, origin)
  if (icon) params.set('icon', icon)

  return `${MAGPIE_IMPORT_URL}#${params.toString()}`
}
