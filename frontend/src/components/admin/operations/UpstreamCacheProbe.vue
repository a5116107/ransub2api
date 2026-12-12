<template>
  <details class="rounded-xl border border-gray-200 bg-white p-5 dark:border-dark-700 dark:bg-dark-800" data-testid="upstream-cache-probe">
    <summary class="cursor-pointer font-semibold">{{ t('admin.groupCacheTest.upstream.title') }}</summary>
    <p class="mt-3 text-sm text-gray-500">{{ t('admin.groupCacheTest.upstream.description') }}</p>
    <form class="mt-4 space-y-4" @submit.prevent="start">
      <fieldset :disabled="busy" class="grid gap-4 md:grid-cols-2 xl:grid-cols-4">
        <label class="text-sm"><span>{{ t('admin.groupCacheTest.upstream.account') }}</span><select v-model="accountId" class="input mt-1" data-testid="upstream-cache-account"><option :value="null">{{ t('admin.groupCacheTest.upstream.selectAccount') }}</option><option v-for="account in accounts" :key="account.id" :value="account.id">{{ account.name }} · {{ account.platform === 'anthropic' ? 'Claude' : account.platform === 'gemini' ? 'Gemini' : 'OpenAI' }} · #{{ account.id }}</option></select></label>
        <UpstreamCacheProbeFields v-model="settings" :platform="platform" />
        <label class="text-sm"><span>{{ t('admin.groupCacheTest.upstream.search') }}</span><span class="mt-1 flex gap-2"><input v-model="search" class="input min-w-0" maxlength="200" /><button type="button" class="btn btn-secondary shrink-0" :disabled="loading" @click="loadAccounts">{{ t('admin.groupCacheTest.reload') }}</button></span></label>
      </fieldset>
      <p class="text-xs text-gray-500">{{ t('admin.groupCacheTest.upstream.limits') }}</p>
      <p v-if="error" role="alert" class="text-sm text-red-700 dark:text-red-300">{{ error }}</p>
      <div class="flex flex-wrap gap-2"><button class="btn btn-primary" :disabled="busy || loading || !canStart" data-testid="upstream-cache-start">{{ t('admin.groupCacheTest.start') }}</button><button v-if="busy" type="button" class="btn btn-secondary" @click="stop">{{ t('admin.groupCacheTest.stop') }}</button><button v-if="result && !busy" type="button" class="btn btn-secondary" @click="download">{{ t('admin.groupCacheTest.export') }}</button><button type="button" class="btn btn-secondary" :disabled="busy || loading || accountId === null" :aria-expanded="showSchedule" data-testid="upstream-cache-schedule" @click="showSchedule = !showSchedule">{{ t('admin.groupCacheTest.upstream.schedule.title') }}</button></div>
    </form>
    <ScheduledTestsPanel v-if="showSchedule && accountId" :key="accountId" class="mt-5" show embedded :account-id="accountId" :account-platform="platform" account-type="apikey" :default-model="input.model" :model-options="[]" :pelican-config="{ question_kind: 'upstream_cache', prompt: '', reasoning_effort: input.reasoning_effort, parallel_count: 1, cache_probe: input }" :disabled="busy" />
    <UpstreamCacheProbeResult v-if="result" :value="result" />
  </details>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { saveAs } from 'file-saver'
import { list } from '@/api/admin/accounts'
import { defaultUpstreamCacheProbeInput, runUpstreamCacheProbe, validUpstreamCacheProbeInput, type UpstreamCacheProbeRun } from '@/api/admin/upstreamCacheProbe'
import { useAuthStore } from '@/stores/auth'
import UpstreamCacheProbeFields from './UpstreamCacheProbeFields.vue'
import UpstreamCacheProbeResult from './UpstreamCacheProbeResult.vue'
import ScheduledTestsPanel from '../account/ScheduledTestsPanel.vue'

const { t } = useI18n(), auth = useAuthStore()
const accounts = ref<{ id: number; name: string; platform: string }[]>([]), accountId = ref<number | null>(null), search = ref(''), loading = ref(false), busy = ref(false), error = ref('')
const result = ref<UpstreamCacheProbeRun | null>(null)
const showSchedule = ref(false)
const settings = ref(defaultUpstreamCacheProbeInput())
const platform = computed(() => accounts.value.find(account => account.id === accountId.value)?.platform)
const input = computed(() => ({ ...settings.value, model: settings.value.model.trim() }))
const canStart = computed(() => accountId.value !== null && validUpstreamCacheProbeInput(input.value))
let active = true, generation = 0, runGeneration = 0, controller: AbortController | null = null, loadController: AbortController | null = null
async function loadAccounts() {
  loadController?.abort(); loadController = new AbortController()
  const request = ++generation, user = auth.user?.id
  loading.value = true; error.value = ''
  try {
    const data = await Promise.all(['openai', 'anthropic', 'gemini'].map(async platform => {
      const data = await list(1, 100, { platform, type: 'apikey', status: 'active', search: search.value, lite: 'true' }, { signal: loadController!.signal })
      return data.items.filter(account => account.platform === platform).map(account => ({ id: account.id, name: account.name, platform }))
    }))
    if (!active || request !== generation || user !== auth.user?.id) return
    accounts.value = data.flat()
    if (!accounts.value.some(account => account.id === accountId.value)) accountId.value = null
  } catch { if (active && request === generation) { accounts.value = []; accountId.value = null; error.value = t('admin.groupCacheTest.upstream.loadError') } }
  finally { if (active && request === generation) loading.value = false }
}
async function start() {
  if (!canStart.value || busy.value || !accountId.value) return
  const user = auth.user?.id, target = accountId.value, request = ++runGeneration
  controller = new AbortController(); const signal = controller.signal
  busy.value = true; result.value = null; error.value = ''
  let accepting = true
  try {
    await runUpstreamCacheProbe(target, input.value, signal, run => { if (accepting && active && request === runGeneration && !signal.aborted && user === auth.user?.id) result.value = run })
  } catch {
    if (active && request === runGeneration && user === auth.user?.id) {
      error.value = t(signal.aborted ? 'admin.groupCacheTest.upstream.stopped' : 'admin.groupCacheTest.upstream.runError')
      invalidateResult(signal.aborted)
    }
  }
  finally { accepting = false; if (active && request === runGeneration) busy.value = false }
}
function invalidateResult(stopped: boolean) {
  const run = result.value
  if (run) {
    const withdrawnRoute = run.route_continuity === 'changed' || run.route_continuity === 'unconfirmed'
    run.status = stopped || withdrawnRoute ? 'stopped' : 'unknown'; run.verdict = 'insufficient'
    if (!withdrawnRoute) run.reason = stopped ? 'canceled' : 'response_not_confirmed'
    run.finished_at = new Date().toISOString(); run.request_hit_rate = null; run.token_hit_rate = null
    delete run.reuse
    run.cold_baseline = run.rounds[0]?.status !== 'completed' ? 'not_observed' : run.rounds[0]?.cache?.read_tokens === 0 ? 'zero_read_observed' : 'cold_not_confirmed'
    for (const round of run.rounds) if (round.status === 'running') { round.status = run.status; round.reason = run.reason; round.finished_at = run.finished_at }
  }
}
function stop() { controller?.abort() }
function download() { if (result.value) saveAs(new Blob([JSON.stringify(result.value, null, 2)], { type: 'application/json' }), 'upstream-cache-probe.json') }
watch(platform, () => { settings.value.service_tier = ''; settings.value.reasoning_effort = ''; delete settings.value.speed; if (settings.value.capability) { delete settings.value.capability; settings.value.version = 2 } })
watch(() => auth.user?.id, () => { generation++; runGeneration++; controller?.abort(); loadController?.abort(); busy.value = false; showSchedule.value = false; error.value = ''; accounts.value = []; result.value = null; accountId.value = null; if (active && auth.isAdmin) void loadAccounts() })
onMounted(() => { if (auth.isAdmin) void loadAccounts() })
onBeforeUnmount(() => { active = false; generation++; runGeneration++; controller?.abort(); loadController?.abort() })
</script>
