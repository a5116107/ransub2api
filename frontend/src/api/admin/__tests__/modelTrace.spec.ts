import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { runModelTrace, validModelTraceValidity, type ModelTraceResult } from '../modelTrace'
import { modelTraceScheduledFixture } from '@/api/__tests__/modelTrace.fixture'

describe('versioned scheduled behavioral evidence', () => {
  it('reads a server conclusion without assigning identity or supply eligibility', () => {
    const { run, validity, at } = modelTraceScheduledFixture()
    expect(validModelTraceValidity(run, validity, at)).toBe(true)
    expect(run.assessment?.identity).toBe('unknown')
    expect(run.assessment?.dispatchable).toBe(false)
  })
  it('keeps a no-call missing-reference conclusion neutral and readable', () => {
    const { run, validity, at } = modelTraceScheduledFixture()
    Object.assign(run, { status: 'insufficient', samples: [], scope: undefined, analysis: undefined, observed_at: undefined })
    Object.assign(run.assessment!, { reason: 'model_not_in_bank', library_coverage: 'not_covered', candidate_alignment: 'not_comparable', mapped_model: 'gemini-3-pro-preview' })
    Object.assign(validity, { state: 'unknown', reason: 'model_not_in_bank', valid_until: null, route: { status: 'unknown', reason: 'route_not_observed' } })
    expect(validModelTraceValidity(run, validity, at)).toBe(true)
    Object.assign(validity, { state: 'consistent', reason: 'fingerprint_consistent' })
    expect(validModelTraceValidity(run, validity, at)).toBe(false)
  })
  it.each(['version', 'identity', 'reason', 'expired-green', 'private-route', 'missing-samples', 'other-model', 'changed-route', 'old-algorithm', 'partial', 'future-finish'])('withdraws %s instead of presenting green', scenario => {
    const { run, validity } = modelTraceScheduledFixture()
    if (scenario === 'version') validity.version = 2
    if (scenario === 'identity') Object.assign(validity, { identity: 'verified' })
    if (scenario === 'reason') validity.reason = 'future-success'
    if (scenario === 'expired-green') validity.valid_until = validity.evaluated_at
    if (scenario === 'private-route') Object.assign(validity.route, { fingerprint: 'private' })
    if (scenario === 'missing-samples') run.samples.pop()
    if (scenario === 'other-model') run.scope!.model = 'different'
    if (scenario === 'changed-route') validity.route = { status: 'changed', reason: 'route_changed' }
    if (scenario === 'old-algorithm') run.bank.algorithm = 'old'
    if (scenario === 'partial') run.status = 'partial'
    if (scenario === 'future-finish') run.finished_at = '2026-12-05T13:00:00.000Z'
    expect(validModelTraceValidity(run, validity)).toBe(false)
  })
})

const result = {
  requested_model: 'public-model', reasoning_effort: '', status: 'insufficient',
  bank: { source_commit: 'fixture', sha256: 'fixture', built_at: '', algorithm: 'fixture', models: [] },
  samples: [], disagreement: false, created_at: '2026-10-18T12:00:00Z'
} satisfies ModelTraceResult

function stream(chunks: string[]) {
  const encoder = new TextEncoder()
  const reader = {
    read: vi.fn(async () => chunks.length ? { value: encoder.encode(chunks.shift()!), done: false } : { value: undefined, done: true }),
    cancel: vi.fn(async () => undefined), releaseLock: vi.fn()
  }
  return { response: { ok: true, body: { getReader: () => reader } } as unknown as Response, reader }
}

beforeEach(() => { localStorage.clear(); localStorage.setItem('auth_token', 'mock-admin-token') })
afterEach(() => { vi.unstubAllGlobals() })

describe('ModelTrace stream', () => {
  it('handles split events and keepalives and requires a completed round', async () => {
    const { response, reader } = stream([': keepalive\n\nda', `ta: ${JSON.stringify({ type: 'modeltrace_complete', data: result })}\n\n`])
    const fetchMock = vi.fn().mockResolvedValue(response)
    vi.stubGlobal('fetch', fetchMock)
    const event = vi.fn()
    await expect(runModelTrace(42, 'public-model', '', new AbortController().signal, event)).resolves.toEqual(result)
    expect(event).toHaveBeenCalledTimes(1)
    expect(reader.cancel).toHaveBeenCalled()
    expect(reader.releaseLock).toHaveBeenCalled()
    const [url, request] = fetchMock.mock.calls[0]!
    expect(url).toContain('/admin/accounts/42/modeltrace-test')
    expect(JSON.parse(request.body)).toEqual({ model_id: 'public-model', reasoning_effort: '' })
    expect(request.body).not.toContain('mock-admin-token')
  })

  it('rejects early EOF and does not turn a keepalive into a result', async () => {
    const { response, reader } = stream([': keepalive\n\n'])
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response))
    await expect(runModelTrace(42, 'gpt-6-astra', '', new AbortController().signal, vi.fn())).rejects.toThrow('INCOMPLETE_STREAM')
    expect(reader.cancel).toHaveBeenCalled()
  })

  it('does not expose error response bodies', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: false, status: 409, text: () => 'sensitive provider body' }))
    await expect(runModelTrace(42, 'gpt-6-astra', '', new AbortController().signal, vi.fn())).rejects.toThrow('HTTP 409')
  })

  it('rejects completion after cancellation', async () => {
    const active = new AbortController()
    const { response } = stream([`data: ${JSON.stringify({ type: 'modeltrace_complete', data: result })}\n\n`])
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response))
    await expect(runModelTrace(42, 'gpt-6-astra', '', active.signal, () => active.abort())).rejects.toMatchObject({ name: 'AbortError' })
  })
})
