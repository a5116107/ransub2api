import {
  createProcurementSource, getProcurementSource, reviewProcurementRegistration, matchesRegistration,
  type CreateProcurementSourceMapping, type ProcurementRegistration, type ProcurementSourceMapping
} from '@/api/admin/procurementSources'

export interface RegistrationAttempt {
  command: CreateProcurementSourceMapping
  receipt?: ProcurementSourceMapping
}

type Draft = Pick<CreateProcurementSourceMapping, 'platform' | 'account_id' | 'local_group_id' | 'site_code' | 'site_name' | 'external_group_id' | 'external_group_name'>

export function prepareRegistration(draft: Draft, checked: ProcurementRegistration): RegistrationAttempt {
  if (!checked.version_key || checked.account_id !== draft.account_id || checked.local_group_id !== draft.local_group_id ||
    checked.platform !== draft.platform || !['join', 'declare'].includes(checked.action)) throw new Error('Unverified registration')
  return { command: {
    version: 1, ...draft, confirm: true, expected_registration: checked.version_key,
    join_local_group: checked.action === 'join', confirm_mixed_channel_risk: checked.mixed
  } }
}

export function confirmedRegistration(read: ProcurementSourceMapping, attempt: RegistrationAttempt) {
  const written = attempt.receipt
  return matchesRegistration(read, attempt.command) && (!written || read.id === written.id && read.revision === written.revision &&
    read.site_id === written.site_id && read.site_revision === written.site_revision && read.source_group_id === written.source_group_id &&
    read.source_group_revision === written.source_group_revision)
}

// Recovery only ever calls this read path, even when the POST response was lost.
export async function inspectRegistration(target: Pick<Draft, 'account_id' | 'local_group_id' | 'platform'>, signal: AbortSignal) {
  const current = await reviewProcurementRegistration(target, signal)
  signal.throwIfAborted()
  const existing = current.mapping_id ? await getProcurementSource(current.mapping_id) : null
  signal.throwIfAborted()
  if (existing && (existing.id !== current.mapping_id || existing.account_id !== target.account_id || existing.platform !== target.platform)) {
    throw new Error('Registration changed')
  }
  return { current, existing }
}

export async function saveRegistration(attempt: RegistrationAttempt, active: () => boolean) {
  const written = await createProcurementSource(attempt.command)
  if (!active()) return null
  attempt.receipt = written
  const read = await getProcurementSource(written.id)
  if (!confirmedRegistration(read, attempt)) throw new Error('Saved state changed')
  return active() ? read : null
}
