import { describe, expect, it } from 'vitest'
import {
  MAGPIE_IMPORT_URL,
  buildMagpieImportUrl,
  buildMagpieProviderId,
  buildMagpieProviderName,
  resolveMagpieEndpoints
} from '@/utils/magpieImport'

function paramsOf(url: string): URLSearchParams {
  expect(url.startsWith(`${MAGPIE_IMPORT_URL}#`)).toBe(true)
  return new URLSearchParams(url.slice(url.indexOf('#') + 1))
}

const baseInput = {
  baseUrl: 'https://api.example.com',
  siteName: 'Teralemo',
  groupName: 'Claude Max',
  groupId: 12,
  siteOrigin: 'https://code.example.com'
}

describe('magpieImport utils', () => {
  it.each([
    ['https://api.example.com'],
    ['https://api.example.com/'],
    ['https://api.example.com/v1'],
    ['https://api.example.com/v1/']
  ])('normalizes base URL %s for each protocol', (baseUrl) => {
    expect(resolveMagpieEndpoints('anthropic', baseUrl)).toEqual({ anthropic: 'https://api.example.com' })
    expect(resolveMagpieEndpoints('openai', baseUrl)).toEqual({
      chat: 'https://api.example.com/v1',
      responses: 'https://api.example.com/v1'
    })
    expect(resolveMagpieEndpoints('gemini', baseUrl)).toEqual({ gemini: 'https://api.example.com/v1beta' })
    expect(resolveMagpieEndpoints('antigravity', baseUrl)).toEqual({
      anthropic: 'https://api.example.com/antigravity',
      gemini: 'https://api.example.com/antigravity/v1beta'
    })
  })

  it.each(['grok', 'deepseek', 'kimi', 'zhipu', 'minimax', 'opencode_go'])(
    'routes OpenAI-gateway platform %s to chat and responses',
    (platform) => {
      expect(resolveMagpieEndpoints(platform, 'https://api.example.com')).toEqual({
        chat: 'https://api.example.com/v1',
        responses: 'https://api.example.com/v1'
      })
    }
  )

  it.each([null, undefined, 'composite', 'typesafe'])('defaults %s to Anthropic Messages', (platform) => {
    expect(resolveMagpieEndpoints(platform, 'https://api.example.com')).toEqual({
      anthropic: 'https://api.example.com'
    })
  })

  it('builds a web import link without the API key', () => {
    const params = paramsOf(buildMagpieImportUrl({ ...baseInput, platform: 'anthropic' }))
    expect(params.get('name')).toBe('Teralemo · Claude Max')
    expect(params.get('id')).toBe('teralemo-claude-max')
    expect(params.get('anthropic')).toBe('https://api.example.com')
    expect(params.get('catalog')).toBe('anthropic')
    expect(params.get('website')).toBe('https://code.example.com')
    expect(params.get('keys')).toBe('https://code.example.com/keys')
    expect(params.has('key')).toBe(false)
    expect(params.has('chat')).toBe(false)
    expect(params.has('balance')).toBe(false)
  })

  it('gives antigravity both protocols but a single catalog id', () => {
    const params = paramsOf(buildMagpieImportUrl({ ...baseInput, platform: 'antigravity' }))
    expect(params.get('anthropic')).toBe('https://api.example.com/antigravity')
    expect(params.get('gemini')).toBe('https://api.example.com/antigravity/v1beta')
    expect(params.get('catalog')).toBe('anthropic')
  })

  it('uses the platform and group id when the names have no ASCII letters', () => {
    expect(
      buildMagpieProviderId({ ...baseInput, siteName: '某中转', groupName: '官方分组', platform: 'openai' })
    ).toBe('example-com-openai-12')
  })

  it('caps the provider name at 80 characters', () => {
    expect(Array.from(buildMagpieProviderName('站'.repeat(100), 'g'))).toHaveLength(80)
    expect(buildMagpieProviderName('  ', null)).toBe('sub2api')
  })

  it('omits website, keys and icon outside https', () => {
    const params = paramsOf(
      buildMagpieImportUrl({
        ...baseInput,
        platform: 'gemini',
        siteOrigin: 'http://localhost:3000',
        siteLogo: '/logo.png'
      })
    )
    expect(params.get('gemini')).toBe('https://api.example.com/v1beta')
    expect(params.get('catalog')).toBe('google')
    expect(params.has('website')).toBe(false)
    expect(params.has('keys')).toBe(false)
    expect(params.has('icon')).toBe(false)
  })

  it.each([
    ['/logo.png', 'https://code.example.com/logo.png'],
    ['https://cdn.example.com/logo.svg', 'https://cdn.example.com/logo.svg'],
    ['http://cdn.example.com/logo.svg', null],
    ['data:image/png;base64,AAAA', null]
  ])('only passes https icons (%s)', (siteLogo, expected) => {
    const params = paramsOf(buildMagpieImportUrl({ ...baseInput, platform: 'openai', siteLogo }))
    expect(params.get('icon')).toBe(expected)
  })
})
