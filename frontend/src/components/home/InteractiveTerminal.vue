<template>
  <div class="terminal-container w-full max-w-5xl mx-auto">
    <div
      class="relative overflow-hidden rounded-3xl border border-gray-200/80 bg-white/90 shadow-2xl shadow-primary-950/10 backdrop-blur-xl dark:border-primary-500/20 dark:bg-slate-950/90 dark:shadow-primary-950/40"
    >
      <!-- Top Window Chrome -->
      <div
        class="flex flex-wrap items-center justify-between gap-3 border-b border-gray-200/80 bg-gray-50/90 px-5 py-3.5 dark:border-white/10 dark:bg-slate-900/90"
      >
        <div class="flex items-center gap-3">
          <div class="flex items-center gap-1.5">
            <span class="h-3 w-3 rounded-full bg-rose-500/90"></span>
            <span class="h-3 w-3 rounded-full bg-amber-400/90"></span>
            <span class="h-3 w-3 rounded-full bg-emerald-500/90"></span>
          </div>
          <span class="font-mono text-xs font-semibold text-gray-700 dark:text-slate-200">
            {{ t('home.simulator.title') }}
          </span>
          <span
            class="inline-flex items-center gap-1.5 rounded-full bg-emerald-500/15 px-2.5 py-0.5 font-mono text-[10px] font-bold tracking-wider text-emerald-700 dark:text-emerald-300"
          >
            <span class="h-1.5 w-1.5 animate-pulse rounded-full bg-emerald-500"></span>
            {{ t('home.simulator.demoBadge') }}
          </span>
        </div>

        <div class="flex flex-wrap items-center gap-2">
          <!-- Model Selector Pills -->
          <div class="flex items-center gap-1 rounded-xl bg-gray-200/70 p-1 dark:bg-slate-800/80">
            <button
              v-for="preset in presets"
              :key="preset.id"
              type="button"
              :aria-pressed="activePresetId === preset.id"
              class="rounded-lg px-2.5 py-1 font-mono text-[11px] font-medium transition-all"
              :class="
                activePresetId === preset.id
                  ? 'bg-white text-primary-700 shadow-sm dark:bg-primary-500/20 dark:text-primary-300 dark:ring-1 dark:ring-primary-400/40'
                  : 'text-gray-600 hover:text-gray-900 dark:text-slate-400 dark:hover:text-white'
              "
              @click="selectPreset(preset.id)"
            >
              {{ preset.shortLabel }}
            </button>
          </div>

          <button
            type="button"
            class="inline-flex items-center gap-1.5 rounded-xl bg-primary-600 px-3.5 py-1.5 text-xs font-semibold text-white shadow-sm shadow-primary-500/30 transition-all hover:bg-primary-500 active:scale-95"
            @click="runSimulation"
          >
            <Icon :name="isSimulating ? 'refresh' : 'play'" size="xs" :class="{ 'animate-spin': isSimulating }" />
            <span>{{ isSimulating ? t('home.simulator.running') : t('home.simulator.runButton') }}</span>
          </button>
        </div>
      </div>

      <!-- Interactive Hop-by-Hop Routing Trace -->
      <div class="p-5 sm:p-7">
        <p class="mb-4 text-xs leading-relaxed text-gray-600 dark:text-slate-300">{{ t('home.simulator.demoNotice') }}</p>
        <div class="relative grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
          <!-- Hop 1: Inbound -->
          <div
            class="hop-card rounded-2xl border p-4 transition-all duration-300"
            :class="hopClass(1)"
          >
            <div class="mb-2 flex items-center justify-between">
              <span class="font-mono text-[11px] font-semibold uppercase tracking-wider text-gray-400 dark:text-slate-500">
                01 · {{ t('home.simulator.pipeline.inbound') }}
              </span>
              <span class="h-2 w-2 rounded-full transition-colors" :class="dotClass(1)"></span>
            </div>
            <div class="font-mono text-xs font-bold text-gray-900 dark:text-white">
              {{ currentPreset.endpoint }}
            </div>
            <div class="mt-1.5 truncate font-mono text-[11px] text-primary-600 dark:text-primary-400">
              model: "{{ currentPreset.model }}"
            </div>
          </div>

          <!-- Hop 2: Gateway Guard -->
          <div
            class="hop-card rounded-2xl border p-4 transition-all duration-300"
            :class="hopClass(2)"
          >
            <div class="mb-2 flex items-center justify-between">
              <span class="font-mono text-[11px] font-semibold uppercase tracking-wider text-gray-400 dark:text-slate-500">
                02 · {{ t('home.simulator.pipeline.guard') }}
              </span>
              <span class="h-2 w-2 rounded-full transition-colors" :class="dotClass(2)"></span>
            </div>
            <div class="text-xs font-semibold text-gray-900 dark:text-white">
              {{ currentPreset.routePolicy }}
            </div>
            <div class="mt-1.5 font-mono text-[11px] text-emerald-600 dark:text-emerald-400">
              {{ t('home.simulator.guardChecks') }}
            </div>
          </div>

          <!-- Hop 3: Pool Scheduler -->
          <div
            class="hop-card rounded-2xl border p-4 transition-all duration-300"
            :class="hopClass(3)"
          >
            <div class="mb-2 flex items-center justify-between">
              <span class="font-mono text-[11px] font-semibold uppercase tracking-wider text-gray-400 dark:text-slate-500">
                03 · {{ t('home.simulator.pipeline.scheduler') }}
              </span>
              <span class="h-2 w-2 rounded-full transition-colors" :class="dotClass(3)"></span>
            </div>
            <div class="font-mono text-xs font-bold text-gray-900 dark:text-white">
              {{ currentPreset.accountNode }}
            </div>
            <div class="mt-1.5 font-mono text-[11px] text-cyan-600 dark:text-cyan-400">
              {{ t('home.simulator.schedulerNote') }} #{{ currentPreset.slot }}
            </div>
          </div>

          <!-- Hop 4: Upstream -->
          <div
            class="hop-card rounded-2xl border p-4 transition-all duration-300"
            :class="hopClass(4)"
          >
            <div class="mb-2 flex items-center justify-between">
              <span class="font-mono text-[11px] font-semibold uppercase tracking-wider text-gray-400 dark:text-slate-500">
                04 · {{ t('home.simulator.pipeline.upstream') }}
              </span>
              <span class="h-2 w-2 rounded-full transition-colors" :class="dotClass(4)"></span>
            </div>
            <div class="flex items-center gap-2">
              <span
                class="rounded bg-emerald-500/15 px-1.5 py-0.5 font-mono text-[11px] font-bold text-emerald-700 dark:text-emerald-300"
              >
                200 OK
              </span>
              <span class="font-mono text-xs font-semibold text-gray-900 dark:text-white">
                {{ currentPreset.upstreamName }}
              </span>
            </div>
            <div class="mt-1.5 font-mono text-[11px] text-gray-500 dark:text-slate-400">
              {{ currentPreset.transport }}
            </div>
          </div>
        </div>

        <!-- Example Payload & Stream Output -->
        <div
          class="mt-4 grid gap-4 rounded-2xl border border-gray-200/80 bg-slate-950 p-4 text-slate-200 lg:grid-cols-12 dark:border-white/10"
        >
          <div class="space-y-2 border-b border-white/10 pb-3 lg:col-span-7 lg:border-b-0 lg:border-r lg:pb-0 lg:pr-4">
            <div class="flex items-center justify-between text-[11px] text-slate-400">
              <span class="font-mono uppercase tracking-wider">{{ t('home.simulator.outputLabel') }}</span>
              <button
                type="button"
                class="inline-flex items-center gap-1 rounded-md bg-white/5 px-2 py-0.5 font-mono text-[11px] text-slate-300 transition-colors hover:bg-white/10 hover:text-white"
                @click="copyEndpoint"
              >
                <Icon :name="copied ? 'check' : 'copy'" size="xs" />
                <span>{{ copied ? t('home.simulator.copiedBaseUrl') : t('home.simulator.copyBaseUrl') }}</span>
              </button>
            </div>
            <div class="font-mono text-xs leading-relaxed text-primary-300">
              <span class="text-emerald-400">$ curl </span>{{ fullEndpoint }}
            </div>
            <div class="break-all font-mono text-xs leading-relaxed text-amber-300/95">
              {{ currentPreset.streamChunk }}
            </div>
          </div>

          <div class="grid grid-cols-3 gap-3 lg:col-span-5 lg:pl-1">
            <div class="rounded-xl bg-white/5 p-3">
              <div class="text-[11px] text-slate-400">{{ t('home.simulator.metrics.ttft') }}</div>
              <div class="mt-1 font-mono text-base font-bold text-emerald-400">{{ currentPreset.ttft }}</div>
            </div>
            <div class="rounded-xl bg-white/5 p-3">
              <div class="text-[11px] text-slate-400">{{ t('home.simulator.metrics.tokens') }}</div>
              <div class="mt-1 font-mono text-base font-bold text-white">{{ currentPreset.tokens }}</div>
            </div>
            <div class="rounded-xl bg-white/5 p-3">
              <div class="text-[11px] text-slate-400">{{ t('home.simulator.metrics.route') }}</div>
              <div class="mt-1 truncate font-mono text-xs font-bold text-primary-300">
                {{ currentPreset.routeTag }}
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'

type PresetId = 'claude' | 'codex' | 'deepseek' | 'gemini'

const props = withDefaults(
  defineProps<{
    apiBaseUrl?: string
  }>(),
  { apiBaseUrl: '' }
)

const { t } = useI18n()

const activePresetId = ref<PresetId>('claude')
const activeHop = ref(4)
const isSimulating = ref(false)
const copied = ref(false)
let timers: ReturnType<typeof setTimeout>[] = []
let copyTimer: ReturnType<typeof setTimeout> | undefined
let copyRevision = 0
let disposed = false

const presets = [
  {
    id: 'claude' as const,
    shortLabel: 'Claude 4.5',
    model: 'claude-sonnet-4-5',
    endpoint: 'POST /v1/messages',
    path: '/v1/messages',
    routePolicy: 'Composite → Anthropic',
    routeTag: 'composite:claude',
    accountNode: 'oauth-us-east-04',
    slot: '2/5',
    upstreamName: 'Anthropic',
    transport: 'SSE · Cache Read 82%',
    ttft: '138ms',
    tokens: '192 tok',
    streamChunk: '{"type":"content_block_delta","delta":{"text":"Composite route verified. Sticky session active."}}'
  },
  {
    id: 'codex' as const,
    shortLabel: 'GPT-5.3 Codex',
    model: 'gpt-5.3-codex',
    endpoint: 'POST /v1/responses',
    path: '/v1/responses',
    routePolicy: 'OpenAI WS Bridge',
    routeTag: 'ws:responses',
    accountNode: 'codex-pool-11',
    slot: '1/4',
    upstreamName: 'OpenAI Codex',
    transport: 'WebSocket Acceleration',
    ttft: '94ms',
    tokens: '256 tok',
    streamChunk: '{"type":"response.output_text.delta","delta":"Patched router middleware & added unit tests."}'
  },
  {
    id: 'deepseek' as const,
    shortLabel: 'DeepSeek-R1',
    model: 'deepseek-reasoner',
    endpoint: 'POST /v1/chat/completions',
    path: '/v1/chat/completions',
    routePolicy: 'Multi-Protocol Direct',
    routeTag: 'cn:deepseek',
    accountNode: 'ds-key-pool-02',
    slot: '3/8',
    upstreamName: 'DeepSeek',
    transport: 'SSE · 0.5x Off-Peak',
    ttft: '116ms',
    tokens: '310 tok',
    streamChunk: '{"choices":[{"delta":{"reasoning_content":"Analyzing gateway latency..."}}]}'
  },
  {
    id: 'gemini' as const,
    shortLabel: 'Gemini 2.5 Pro',
    model: 'gemini-2.5-pro',
    endpoint: 'POST /v1beta/models/*',
    path: '/v1beta/models/gemini-2.5-pro:streamGenerateContent',
    routePolicy: 'Native v1beta Pass',
    routeTag: 'gemini:v1beta',
    accountNode: 'antigravity-sg-07',
    slot: '1/6',
    upstreamName: 'Gemini / Antigravity',
    transport: 'SSE · Long Context',
    ttft: '129ms',
    tokens: '420 tok',
    streamChunk: '{"candidates":[{"content":{"parts":[{"text":"Multi-region health probe: 99.98% available."}]}}]}'
  }
]

const currentPreset = computed(
  () => presets.find((p) => p.id === activePresetId.value) ?? presets[0]
)

const normalizedBaseUrl = computed(() => {
  const raw = props.apiBaseUrl.trim().replace(/\/+$/, '')
  return raw || window.location.origin
})

const fullEndpoint = computed(() => `${normalizedBaseUrl.value}${currentPreset.value.path}`)

function clearTimers() {
  for (const timer of timers) clearTimeout(timer)
  timers = []
}

function runSimulation() {
  clearTimers()
  isSimulating.value = true
  activeHop.value = 1
  timers.push(
    setTimeout(() => {
      activeHop.value = 2
    }, 180),
    setTimeout(() => {
      activeHop.value = 3
    }, 360),
    setTimeout(() => {
      activeHop.value = 4
      isSimulating.value = false
    }, 560)
  )
}

function selectPreset(id: PresetId) {
  activePresetId.value = id
  runSimulation()
}

function hopClass(hop: number): string {
  if (activeHop.value === hop && isSimulating.value) {
    return 'border-primary-500 bg-primary-50/70 shadow-md shadow-primary-500/15 dark:border-primary-400 dark:bg-primary-950/40'
  }
  if (activeHop.value >= hop) {
    return 'border-gray-200/90 bg-gray-50/70 dark:border-white/10 dark:bg-slate-900/80'
  }
  return 'border-gray-200/50 bg-gray-50/30 opacity-50 dark:border-white/5 dark:bg-slate-900/40'
}

function dotClass(hop: number): string {
  if (activeHop.value === hop && isSimulating.value) {
    return 'bg-primary-500 ring-4 ring-primary-500/25'
  }
  if (activeHop.value >= hop) {
    return 'bg-emerald-500'
  }
  return 'bg-gray-300 dark:bg-slate-700'
}

async function copyEndpoint() {
  clearCopyFeedback()
  const revision = copyRevision
  try {
    await navigator.clipboard.writeText(normalizedBaseUrl.value)
    if (disposed || revision !== copyRevision) return
    copied.value = true
    copyTimer = setTimeout(() => {
      copied.value = false
      copyTimer = undefined
    }, 1600)
  } catch {
    if (!disposed && revision === copyRevision) copied.value = false
  }
}

function clearCopyFeedback() {
  copyRevision++
  if (copyTimer !== undefined) clearTimeout(copyTimer)
  copyTimer = undefined
  copied.value = false
}

watch(normalizedBaseUrl, clearCopyFeedback, { flush: 'sync' })
onBeforeUnmount(() => {
  disposed = true
  clearTimers()
  clearCopyFeedback()
})
</script>
