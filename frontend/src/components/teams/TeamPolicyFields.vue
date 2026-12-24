<template>
  <fieldset class="w-full min-w-0 space-y-2 text-sm" :disabled="busy">
    <div class="grid gap-3 sm:grid-cols-2">
      <label class="min-w-0">{{ t('teams.limit') }}
        <input v-model.trim="quota" inputmode="decimal" required maxlength="19" class="input mt-1 w-full" :data-testid="editing ? 'quota' : 'invite-limit'" />
      </label>
      <label v-if="extended" class="min-w-0">{{ t('teams.quotaPeriod') }}
        <select v-model="period" class="input mt-1 w-full" :data-testid="`${scope}-period`">
          <option value="lifetime">{{ t('teams.lifetime') }}</option>
          <option value="monthly">{{ t('teams.monthly') }}</option>
        </select>
      </label>
    </div>
    <p v-if="teamAmount(quota) === null" role="alert">{{ t('teams.invalidLimit') }}</p>
    <template v-if="extended">
      <p v-if="editing" class="text-xs">{{ t('teams.periodChange') }}</p>
      <p>{{ t('teams.policyGroups') }}</p>
      <div class="flex max-h-40 flex-wrap gap-2 overflow-y-auto">
        <button v-for="group in options" :key="group.id" type="button" :data-testid="`${scope}-group-${group.id}`"
          :aria-pressed="selected.includes(group.id)" :disabled="selected.length >= 100 && !selected.includes(group.id)"
          class="btn max-w-full break-all text-xs" :class="selected.includes(group.id) ? 'btn-primary' : 'btn-secondary'" @click="toggle(group.id)">
          {{ selected.includes(group.id) ? '✓ ' : '' }}#{{ group.id }} {{ group.name }}
        </button>
      </div>
      <p v-if="!groups" role="alert">{{ t('teams.groupsUnavailable') }}</p>
      <p v-if="!selected.length" aria-live="polite" :class="{ 'text-amber-700 dark:text-amber-300': original.length }">
        {{ t(original.length ? 'teams.clearGroups' : 'teams.inheritGroups') }}
      </p>
    </template>
  </fieldset>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { teamAmount, type TeamQuotaPeriod } from '@/api/teams'

const { t } = useI18n()
const props = defineProps<{
  groups: { id: number; name: string }[] | null
  original: number[]
  editing?: boolean
  extended: boolean
  busy: boolean
}>()
const quota = defineModel<string>('quota', { required: true })
const period = defineModel<TeamQuotaPeriod>('period', { required: true })
const selected = defineModel<number[]>('selected', { required: true })
const scope = computed(() => props.editing ? 'member' : 'invite')
const options = computed(() => {
  const choices = new Map((props.groups ?? []).map(group => [group.id, group.name]))
  for (const id of props.original) if (!choices.has(id)) choices.set(id, '')
  return Array.from(choices, ([id, name]) => ({ id, name }))
})
function toggle(id: number) {
  const ids = selected.value
  selected.value = ids.includes(id) ? ids.filter(item => item !== id) : [...ids, id]
}
</script>
