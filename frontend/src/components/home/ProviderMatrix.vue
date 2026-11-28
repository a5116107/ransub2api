<template>
  <section id="providers" class="relative py-20 overflow-hidden">
    <div class="mx-auto max-w-6xl px-6">
      <!-- Section Header -->
      <div class="mx-auto mb-12 max-w-2xl text-center">
        <span
          class="mb-3 inline-flex items-center gap-1.5 rounded-full border border-primary-500/20 bg-primary-500/10 px-3 py-1 text-xs font-semibold tracking-wide text-primary-700 dark:text-primary-300"
        >
          <Icon name="globe" size="xs" />
          <span>{{ t('home.inspector.eyebrow') }}</span>
        </span>
        <h2 class="text-3xl font-bold tracking-tight text-gray-900 dark:text-white sm:text-4xl">
          {{ t('home.inspector.title') }}
        </h2>
        <p class="mt-3 text-base text-gray-600 dark:text-dark-300">
          {{ t('home.inspector.subtitle') }}
        </p>
      </div>
    </div>

    <!-- One selectable entry per supported integration; no duplicated moving controls. -->
    <div class="relative mx-auto max-w-7xl space-y-3 px-2 py-2">
      <div class="mx-auto max-w-6xl px-4">
        <div class="flex flex-wrap justify-center gap-3 py-1">
          <button
            v-for="platform in allPlatforms"
            :key="platform.id"
            type="button"
            :aria-label="platform.display_name"
            aria-controls="home-provider-details"
            :aria-pressed="selectedId === platform.id"
            class="group flex items-center gap-2.5 rounded-2xl border px-4 py-2.5 text-left transition-all"
            :class="
              selectedId === platform.id
                ? 'border-primary-500 bg-primary-50/90 shadow-md shadow-primary-500/15 dark:border-primary-400 dark:bg-primary-950/60'
                : 'border-gray-200/80 bg-white/85 hover:border-primary-300 dark:border-dark-700/80 dark:bg-dark-900/80 dark:hover:border-primary-500/40'
            "
            @click="selectedId = platform.id"
          >
            <span
              class="flex h-8 w-8 shrink-0 items-center justify-center rounded-xl text-xs font-bold text-white shadow-sm"
              :class="platformBrandStyle(platform.id)"
            >
              {{ platformMonogram(platform.display_name) }}
            </span>
            <span class="whitespace-nowrap text-sm font-semibold text-gray-900 dark:text-white">
              {{ platform.display_name }}
            </span>
            <span
              v-if="platform.cn_provider"
              class="rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-semibold text-amber-700 dark:text-amber-300"
            >
              CN
            </span>
          </button>
        </div>
      </div>

    </div>

    <!-- Interactive Route Inspector Card -->
    <div id="home-provider-details" class="mx-auto mt-8 max-w-5xl px-6">
      <div
        class="rounded-3xl border border-gray-200/80 bg-white/90 p-6 shadow-xl shadow-primary-950/5 backdrop-blur-xl sm:p-8 dark:border-dark-700/80 dark:bg-dark-900/85"
      >
        <div class="flex flex-col justify-between gap-6 lg:flex-row lg:items-center">
          <!-- Selected Platform Identity -->
          <div class="flex items-center gap-4">
            <div
              class="flex h-14 w-14 shrink-0 items-center justify-center rounded-2xl text-lg font-bold text-white shadow-lg"
              :class="platformBrandStyle(selectedPlatform.id)"
            >
              {{ platformMonogram(selectedPlatform.display_name) }}
            </div>
            <div>
              <div class="flex flex-wrap items-center gap-2">
                <h3 class="text-2xl font-bold text-gray-900 dark:text-white">
                  {{ selectedPlatform.display_name }}
                </h3>
                <span
                  class="inline-flex items-center gap-1 rounded-full bg-emerald-500/15 px-2.5 py-0.5 text-xs font-semibold text-emerald-700 dark:text-emerald-300"
                >
                  <span class="h-1.5 w-1.5 rounded-full bg-emerald-500"></span>
                  {{ t('home.providers.supported') }}
                </span>
              </div>
              <p class="mt-1 text-xs text-gray-500 dark:text-dark-400">
                {{ t('home.inspector.compositeSupport') }}
              </p>
            </div>
          </div>

          <router-link
            v-if="showModelPlazaEntry"
            to="/model-plaza"
            class="inline-flex shrink-0 items-center gap-2 rounded-xl bg-primary-600 px-4 py-2.5 text-xs font-semibold text-white shadow-sm transition-colors hover:bg-primary-500"
          >
            <span>{{ t('home.cta.plazaButton') }}</span>
            <Icon name="arrowRight" size="xs" />
          </router-link>
        </div>

        <!-- Inspector Details Grid -->
        <div class="mt-6 grid gap-4 border-t border-gray-100 pt-6 sm:grid-cols-3 dark:border-dark-800">
          <div class="rounded-2xl bg-gray-50/80 p-4 dark:bg-dark-800/60">
            <div class="text-xs font-medium text-gray-500 dark:text-dark-400">
              {{ t('home.inspector.gatewayFamily') }}
            </div>
            <div class="mt-1.5 font-mono text-sm font-bold text-gray-900 dark:text-white">
              {{ gatewayLabel(selectedPlatform.gateway) }}
            </div>
          </div>

          <div class="rounded-2xl bg-gray-50/80 p-4 dark:bg-dark-800/60">
            <div class="text-xs font-medium text-gray-500 dark:text-dark-400">
              {{ t('home.inspector.routingStrategy') }}
            </div>
            <div class="mt-1.5 text-sm font-bold text-primary-600 dark:text-primary-400">
              {{ routingLabel(selectedPlatform) }}
            </div>
          </div>

          <div class="rounded-2xl bg-gray-50/80 p-4 dark:bg-dark-800/60">
            <div class="text-xs font-medium text-gray-500 dark:text-dark-400">
              {{ t('home.inspector.supportedEndpoints') }}
            </div>
            <div class="mt-1.5 flex flex-wrap gap-1.5">
              <span
                v-for="ep in protocolEndpoints(selectedPlatform)"
                :key="ep"
                class="rounded-md bg-white px-2 py-0.5 font-mono text-[11px] font-semibold text-gray-700 shadow-sm ring-1 ring-gray-200 dark:bg-dark-900 dark:text-dark-200 dark:ring-dark-700"
              >
                {{ ep }}
              </span>
            </div>
          </div>
        </div>
      </div>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { listPlatforms, type PlatformGateway, type PlatformSpec } from '@/constants/platformCatalog'

defineProps<{
  showModelPlazaEntry?: boolean
}>()

const { t } = useI18n()

const allPlatforms = computed(() => listPlatforms())
const selectedId = ref<string>(allPlatforms.value[0]?.id || 'anthropic')

const selectedPlatform = computed(
  () => allPlatforms.value.find((p) => p.id === selectedId.value) ?? allPlatforms.value[0]
)

function gatewayLabel(gateway: PlatformGateway): string {
  switch (gateway) {
    case 'anthropic':
      return t('home.providers.gateways.anthropic')
    case 'gemini':
      return t('home.providers.gateways.gemini')
    case 'antigravity':
      return t('home.providers.gateways.antigravity')
    default:
      return t('home.providers.gateways.openai')
  }
}

function routingLabel(platform: PlatformSpec): string {
  if (!platform.multi_protocol) return t('home.inspector.routingStandard')
  return platform.multi_protocol.routing === 'by_model'
    ? t('home.inspector.routingModel')
    : t('home.inspector.routingInbound')
}

function protocolEndpoints(platform: PlatformSpec): string[] {
  const modes = platform.multi_protocol?.modes
  if (!modes || modes.length === 0) {
    if (platform.gateway === 'anthropic') return ['/v1/messages']
    if (platform.gateway === 'gemini') return ['/v1beta/models']
    if (platform.gateway === 'antigravity') return ['/antigravity/v1', '/antigravity/v1beta']
    return ['/v1/responses', '/v1/chat/completions']
  }
  const keys = new Set<string>()
  for (const mode of modes) {
    for (const proto of Object.keys(mode.base_urls || {})) {
      if (proto === 'anthropic') keys.add('/v1/messages')
      else if (proto === 'responses') keys.add('/v1/responses')
      else if (proto === 'chat_completions') keys.add('/v1/chat/completions')
      else keys.add(proto)
    }
  }
  return Array.from(keys)
}

function platformMonogram(name: string): string {
  const cleaned = name.trim()
  if (!cleaned) return 'AI'
  const words = cleaned.split(/\s+/).filter((w) => /^[a-zA-Z0-9]/.test(w))
  if (words.length >= 2) {
    return `${words[0][0]}${words[1][0]}`.toUpperCase()
  }
  return (words[0] || cleaned).slice(0, 2).toUpperCase()
}

function platformBrandStyle(id: string): string {
  const styles: Record<string, string> = {
    anthropic: 'bg-gradient-to-br from-orange-500 to-amber-600',
    openai: 'bg-gradient-to-br from-emerald-500 to-teal-600',
    gemini: 'bg-gradient-to-br from-blue-500 to-indigo-600',
    antigravity: 'bg-gradient-to-br from-rose-500 to-pink-600',
    grok: 'bg-gradient-to-br from-slate-700 to-slate-900',
    kimi: 'bg-gradient-to-br from-cyan-500 to-blue-600',
    zhipu: 'bg-gradient-to-br from-indigo-500 to-violet-600',
    deepseek: 'bg-gradient-to-br from-sky-500 to-blue-700',
    minimax: 'bg-gradient-to-br from-fuchsia-500 to-purple-600',
    opencode_go: 'bg-gradient-to-br from-teal-500 to-emerald-700',
    typesafe: 'bg-gradient-to-br from-amber-500 to-orange-600',
    command_code: 'bg-gradient-to-br from-violet-500 to-purple-700',
    cline: 'bg-gradient-to-br from-emerald-600 to-cyan-700',
    mistral: 'bg-gradient-to-br from-orange-500 to-red-600',
    qwen: 'bg-gradient-to-br from-violet-600 to-indigo-700'
  }
  return styles[id] || 'bg-gradient-to-br from-primary-500 to-primary-700'
}
</script>
