import { computed, inject, onScopeDispose, provide, shallowRef, type InjectionKey, type ShallowRef } from 'vue'

const activeConsent: InjectionKey<ShallowRef<symbol | null>> = Symbol('procurement-consent')

// One choice per panel, including nested tools. Two rows for the same model
// must never share consent, and an expiring row must not clear a newer choice.
export function useProcurementConsentGroup() {
  const parent = inject(activeConsent, null)
  const selected = parent ?? shallowRef<symbol | null>(null)
  if (!parent) provide(activeConsent, selected)

  function consentFor(action: string) {
    const owner = Symbol(action)
    function release() {
      if (selected.value === owner) selected.value = null
    }
    onScopeDispose(release)
    return computed({
      get: () => selected.value === owner,
      set: (checked: boolean) => {
        if (checked) selected.value = owner
        else release()
      }
    })
  }

  return { consentFor, clearConsent: () => { selected.value = null } }
}
