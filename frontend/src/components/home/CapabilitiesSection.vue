<template>
  <section id="capabilities" class="relative py-20">
    <div class="mx-auto max-w-6xl px-6">
      <div class="mx-auto mb-14 max-w-2xl text-center">
        <span
          class="mb-3 inline-flex items-center gap-1.5 rounded-full border border-primary-500/20 bg-primary-500/10 px-3 py-1 text-xs font-semibold tracking-wide text-primary-700 dark:text-primary-300"
        >
          <Icon name="cube" size="xs" />
          <span>{{ t('home.features.eyebrow') }}</span>
        </span>
        <h2 class="text-3xl font-bold tracking-tight text-gray-900 dark:text-white sm:text-4xl">
          {{ t('home.features.title') }}
        </h2>
        <p class="mt-3 text-base text-gray-600 dark:text-dark-300">
          {{ t('home.features.subtitle') }}
        </p>
        <p class="mt-3 text-xs text-gray-500 dark:text-dark-400">{{ t('home.bento.demoNotice') }}</p>
      </div>

      <!-- Asymmetrical 12-Col Bento Grid -->
      <div class="grid gap-5 lg:grid-cols-12">
        <!-- Wide Interactive Card 1: Account Pool Failover Simulator -->
        <div
          class="relative overflow-hidden rounded-3xl border border-gray-200/80 bg-white/90 p-6 shadow-sm backdrop-blur-sm lg:col-span-7 dark:border-dark-700/80 dark:bg-dark-900/80"
        >
          <div class="flex flex-wrap items-start justify-between gap-4">
            <div class="max-w-md">
              <h3 class="text-xl font-bold text-gray-900 dark:text-white">
                {{ t('home.bento.poolTitle') }}
              </h3>
              <p class="mt-2 text-sm leading-relaxed text-gray-600 dark:text-dark-400">
                {{ t('home.bento.poolDesc') }}
              </p>
            </div>
            <button
              type="button"
              class="inline-flex shrink-0 items-center gap-1.5 rounded-xl border border-primary-500/30 bg-primary-500/10 px-3.5 py-2 text-xs font-semibold text-primary-700 transition-all hover:bg-primary-500/20 active:scale-95 dark:text-primary-300"
              @click="triggerFailover"
            >
              <Icon name="refresh" size="xs" />
              <span>{{ t('home.bento.simulateFailover') }}</span>
            </button>
          </div>

          <!-- Example Node Pool Status Strip -->
          <div class="mt-6 grid gap-3 sm:grid-cols-3">
            <div
              v-for="(node, idx) in poolNodes"
              :key="node.id"
              class="rounded-2xl border p-3.5 transition-all duration-300"
              :class="
                idx === activeNodeIndex
                  ? 'border-emerald-500/50 bg-emerald-500/10 shadow-sm'
                  : idx === degradedNodeIndex
                    ? 'border-amber-500/50 bg-amber-500/10'
                    : 'border-gray-200/80 bg-gray-50/70 dark:border-dark-700 dark:bg-dark-800/50'
              "
            >
              <div class="flex items-center justify-between">
                <span class="font-mono text-xs font-bold text-gray-900 dark:text-white">{{ node.id }}</span>
                <span
                  class="h-2 w-2 rounded-full"
                  :class="
                    idx === activeNodeIndex
                      ? 'animate-pulse bg-emerald-500'
                      : idx === degradedNodeIndex
                        ? 'bg-amber-500'
                        : 'bg-slate-400'
                  "
                ></span>
              </div>
              <div class="mt-1 font-mono text-[11px] text-gray-500 dark:text-dark-400">
                {{ node.type }}
              </div>
              <div
                class="mt-2 inline-block rounded-md px-2 py-0.5 text-[10px] font-semibold"
                :class="
                  idx === activeNodeIndex
                    ? 'bg-emerald-500/20 text-emerald-700 dark:text-emerald-300'
                    : idx === degradedNodeIndex
                      ? 'bg-amber-500/20 text-amber-700 dark:text-amber-300'
                      : 'bg-gray-200/80 text-gray-600 dark:bg-dark-700 dark:text-dark-300'
                "
              >
                {{
                  idx === activeNodeIndex
                    ? t('home.bento.nodeHealthy')
                    : idx === degradedNodeIndex
                      ? t('home.bento.nodeRateLimited')
                      : t('home.bento.nodeStandby')
                }}
              </div>
            </div>
          </div>
        </div>

        <!-- Wide Interactive Card 2: Billing Example -->
        <div
          class="relative flex flex-col justify-between overflow-hidden rounded-3xl border border-gray-200/80 bg-gradient-to-br from-slate-900 to-slate-950 p-6 text-white shadow-lg lg:col-span-5"
        >
          <div>
            <div class="flex items-center justify-between gap-2">
              <h3 class="text-xl font-bold">{{ t('home.bento.billingTitle') }}</h3>
              <button
                type="button"
                :aria-pressed="isOffPeak"
                class="rounded-full border border-white/15 bg-white/10 px-3 py-1 font-mono text-[11px] font-semibold text-primary-300 transition-colors hover:bg-white/20"
                @click="isOffPeak = !isOffPeak"
              >
                {{ isOffPeak ? t('home.bento.peakToggle') : t('home.bento.standardToggle') }}
              </button>
            </div>
            <p class="mt-2 text-sm leading-relaxed text-slate-300">
              {{ t('home.bento.billingDesc') }}
            </p>
          </div>

          <div class="mt-6 rounded-2xl border border-white/10 bg-white/5 p-4 font-mono">
            <div class="flex items-baseline justify-between">
              <span class="text-xs text-slate-400">1M Tokens · Cache 80%</span>
              <span class="text-2xl font-extrabold text-emerald-400">
                ${{ isOffPeak ? '0.42' : '0.84' }}
              </span>
            </div>
            <div class="mt-3 h-2 w-full overflow-hidden rounded-full bg-white/10">
              <div
                class="h-full rounded-full bg-gradient-to-r from-primary-400 to-emerald-400 transition-all duration-500"
                :style="{ width: isOffPeak ? '42%' : '84%' }"
              ></div>
            </div>
            <div class="mt-2 flex items-center justify-between text-[11px] text-slate-400">
              <span>{{ t('home.bento.cacheSave') }}</span>
              <span class="text-emerald-300">-70% Cache Read</span>
            </div>
          </div>
        </div>

        <!-- 4 Compact Feature Cards -->
        <div
          v-for="item in compactCards"
          :key="item.key"
          class="group rounded-3xl border border-gray-200/80 bg-white/85 p-6 shadow-sm backdrop-blur-sm transition-all duration-300 hover:-translate-y-1 hover:border-primary-300 hover:shadow-xl hover:shadow-primary-500/10 sm:col-span-6 lg:col-span-3 dark:border-dark-700/80 dark:bg-dark-900/75 dark:hover:border-primary-500/40"
        >
          <div
            class="mb-4 flex h-11 w-11 items-center justify-center rounded-xl text-white shadow-md transition-transform duration-300 group-hover:scale-110"
            :class="item.gradient"
          >
            <Icon :name="item.icon" size="md" />
          </div>
          <h3 class="mb-2 text-base font-bold text-gray-900 dark:text-white">
            {{ t(`home.features.${item.key}`) }}
          </h3>
          <p class="text-xs leading-relaxed text-gray-600 dark:text-dark-400">
            {{ t(`home.features.${item.key}Desc`) }}
          </p>
        </div>
      </div>

      <!-- Comparison Section -->
      <div id="comparison" class="mt-20">
        <div class="mx-auto mb-10 max-w-2xl text-center">
          <span
            class="mb-3 inline-flex items-center gap-1.5 rounded-full border border-primary-500/20 bg-primary-500/10 px-3 py-1 text-xs font-semibold tracking-wide text-primary-700 dark:text-primary-300"
          >
            <Icon name="badge" size="xs" />
            <span>{{ t('home.comparison.eyebrow') }}</span>
          </span>
          <h2 class="text-3xl font-bold tracking-tight text-gray-900 dark:text-white">
            {{ t('home.comparison.title') }}
          </h2>
          <p class="mt-2 text-sm text-gray-600 dark:text-dark-400 sm:text-base">
            {{ t('home.comparison.subtitle') }}
          </p>
        </div>

        <div
          class="overflow-hidden rounded-3xl border border-gray-200/80 bg-white/90 shadow-lg backdrop-blur-sm dark:border-dark-700/80 dark:bg-dark-900/80"
        >
          <div class="overflow-x-auto">
            <table class="w-full min-w-[600px] text-left text-sm">
              <thead>
                <tr class="border-b border-gray-200/80 bg-gray-50/80 dark:border-dark-700/80 dark:bg-dark-800/60">
                  <th class="px-6 py-4 font-semibold text-gray-700 dark:text-dark-200">
                    {{ t('home.comparison.headers.feature') }}
                  </th>
                  <th class="px-6 py-4 font-semibold text-gray-500 dark:text-dark-400">
                    {{ t('home.comparison.headers.official') }}
                  </th>
                  <th class="px-6 py-4 font-semibold text-primary-700 dark:text-primary-300">
                    <span class="inline-flex items-center gap-1.5">
                      <Icon name="sparkles" size="sm" class="text-primary-500" />
                      {{ t('home.comparison.headers.us') }}
                    </span>
                  </th>
                </tr>
              </thead>
              <tbody class="divide-y divide-gray-200/70 dark:divide-dark-800">
                <tr
                  v-for="row in comparisonRows"
                  :key="row"
                  class="transition-colors hover:bg-gray-50/70 dark:hover:bg-dark-800/40"
                >
                  <td class="px-6 py-4 font-medium text-gray-900 dark:text-white">
                    {{ t(`home.comparison.items.${row}.feature`) }}
                  </td>
                  <td class="px-6 py-4 text-gray-500 dark:text-dark-400">
                    <span class="inline-flex items-center gap-2">
                      <Icon name="xCircle" size="sm" class="shrink-0 text-gray-400 dark:text-dark-500" />
                      <span>{{ t(`home.comparison.items.${row}.official`) }}</span>
                    </span>
                  </td>
                  <td class="px-6 py-4 font-medium text-gray-900 dark:text-white">
                    <span class="inline-flex items-center gap-2">
                      <Icon name="checkCircle" size="sm" class="shrink-0 text-emerald-500" />
                      <span>{{ t(`home.comparison.items.${row}.us`) }}</span>
                    </span>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>
    </div>
  </section>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'

const { t } = useI18n()

const poolNodes = [
  { id: 'oauth-us-01', type: 'OAuth Token' },
  { id: 'setup-eu-02', type: 'Setup Token' },
  { id: 'apikey-sg-03', type: 'API Key' }
]
const activeNodeIndex = ref(0)
const degradedNodeIndex = ref<number | null>(null)
const isOffPeak = ref(true)

function triggerFailover() {
  degradedNodeIndex.value = activeNodeIndex.value
  activeNodeIndex.value = (activeNodeIndex.value + 1) % poolNodes.length
}

const compactCards = [
  {
    key: 'unifiedGateway',
    icon: 'server' as const,
    gradient: 'bg-gradient-to-br from-blue-500 to-indigo-600'
  },
  {
    key: 'compositeRouting',
    icon: 'swap' as const,
    gradient: 'bg-gradient-to-br from-cyan-500 to-sky-600'
  },
  {
    key: 'securityGuard',
    icon: 'shield' as const,
    gradient: 'bg-gradient-to-br from-amber-500 to-orange-600'
  },
  {
    key: 'observability',
    icon: 'monitorPulse' as const,
    gradient: 'bg-gradient-to-br from-violet-500 to-purple-600'
  }
] as const

const comparisonRows = ['pricing', 'models', 'management', 'stability', 'control'] as const
</script>
