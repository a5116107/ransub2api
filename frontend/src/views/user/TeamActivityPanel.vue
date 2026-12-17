<template>
  <section class="card space-y-3 break-words p-5" :aria-busy="busy">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h2 class="font-semibold">{{ t('teams.activity') }}</h2>
      <button class="btn btn-secondary" data-testid="load-activity" :disabled="busy" @click="load(1)">{{ t('teams.loadActivity') }}</button>
    </div>
    <p v-if="error" role="alert">{{ error }}</p>
    <template v-if="events && attention">
      <p>{{ t('teams.openInvites') }} {{ attention.pending_invitations }} · {{ t('teams.nearLimit') }}</p>
      <ul>
        <li v-for="row in attention.near_limit" :key="row.user_id">{{ row.username }} #{{ row.user_id }} · {{ row.used }} / {{ row.limit }}</li>
      </ul>
      <p v-if="!events.total">{{ t('teams.noActivity') }}</p>
      <article v-for="row in events.items" :key="row.id" class="space-y-1 border-t pt-3 dark:border-dark-700">
        <p>{{ formatDateTime(row.created_at) }} · {{ row.actor_name }} #{{ row.actor_id }} · <strong>{{ t(`teams.events.${row.action}`) }}</strong>
          <span v-if="row.object_id"> #{{ row.object_id }}</span>
          <span v-if="row.target_id && row.target_id !== row.actor_id"> → {{ row.target_name }} #{{ row.target_id }}</span>
        </p>
        <p v-if="row.details.kind">{{ t(row.details.kind === 'key' ? 'teams.requestKey' : 'teams.requestQuota') }}</p>
        <p v-if="row.details.amount">{{ t('teams.amount') }} {{ row.details.amount }}</p>
        <p v-if="row.details.quota != null">{{ t('teams.quota') }} <span v-if="row.details.previous_quota != null">{{ row.details.previous_quota }} → </span>{{ row.details.quota }}</p>
        <p v-if="row.details.group_ids">{{ row.details.group_ids.length ? `${t('teams.group')} #${row.details.group_ids.join(', #')}` : t('teams.inheritGroups') }}</p>
        <p v-if="row.details.changes">{{ row.details.changes.map(field => t(`teams.fields.${field}`)).join(' · ') }}</p>
      </article>
      <TeamPageButtons :page="events" :busy="busy" @load="load" />
    </template>
  </section>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { teamsAPI as api, type TeamAttention } from '@/api/teams'
import { extractApiErrorMessage } from '@/utils/apiError'
import { formatDateTime } from '@/utils/format'
import TeamPageButtons from './TeamPageButtons.vue'

const props = defineProps<{ teamId: number }>()
const { t } = useI18n()
const events = ref<Awaited<ReturnType<typeof api.activity>>>()
const attention = ref<TeamAttention>()
const busy = ref(false)
const error = ref('')
async function load(page: number) {
  if (busy.value) return
  busy.value = true
  error.value = ''
  events.value = undefined
  try {
    const [result, info] = await Promise.all([api.activity(props.teamId, page), api.attention(props.teamId)])
    if (result?.page !== page || !Array.isArray(result.items) || !Array.isArray(info?.near_limit)) throw new Error(t('teams.unconfirmed'))
    events.value = result
    attention.value = info
  } catch (e) {
    error.value = extractApiErrorMessage(e, t('teams.failed'))
  } finally { busy.value = false }
}
</script>
