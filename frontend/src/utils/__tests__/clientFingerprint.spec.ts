import { describe, expect, it } from 'vitest'
import {
  formatClientFingerprintDetail,
  formatClientFingerprintSummary,
  hasClientFingerprint,
} from '../clientFingerprint'

describe('clientFingerprint utils', () => {
  it('treats null, undefined and all-empty fingerprints as absent', () => {
    expect(hasClientFingerprint(null)).toBe(false)
    expect(hasClientFingerprint(undefined)).toBe(false)
    expect(hasClientFingerprint({})).toBe(false)
    expect(hasClientFingerprint({ x_app: '  ' })).toBe(false)
    expect(hasClientFingerprint({ x_app: 'cli' })).toBe(true)
  })

  it('summarizes identity, version, sdk, runtime, platform and short device id', () => {
    const fp = {
      x_app: 'cli',
      originator: 'codex_cli_rs',
      client_version: '0.88.0',
      sdk_lang: 'js',
      sdk_version: '0.60.0',
      runtime: 'node',
      runtime_version: 'v22.14.0',
      os: 'MacOS',
      arch: 'arm64',
      device_id: '0123456789abcdef0123456789abcdef',
    }
    expect(formatClientFingerprintSummary(fp)).toBe(
      'cli / codex_cli_rs · v0.88.0 · js 0.60.0 · node v22.14.0 · MacOS/arm64 · dev 01234567'
    )
  })

  it('falls back to protocol headers so a UA-only spoof is never blank', () => {
    expect(formatClientFingerprintSummary({ anthropic_version: '2023-06-01' })).toBe('anthropic-version 2023-06-01')
    expect(formatClientFingerprintSummary({ openai_beta: 'x' })).toBe('openai-beta x')
    expect(formatClientFingerprintSummary({ x_app: 'cli', anthropic_version: '2023-06-01' })).toBe('cli')
  })

  it('omits missing fields in summary and detail', () => {
    expect(formatClientFingerprintSummary({ sdk_lang: 'python' })).toBe('python')
    expect(formatClientFingerprintSummary(null)).toBe('')
    expect(formatClientFingerprintDetail({ x_app: 'cli', anthropic_beta: 'a,b', device_id: 'dev-1' })).toBe(
      'X-App: cli\nAnthropic-Beta: a,b\nDevice: dev-1'
    )
    expect(formatClientFingerprintDetail({})).toBe('')
  })
})
