<template>
  <section id="architecture" class="relative py-20">
    <div class="mx-auto max-w-6xl px-6">
      <div class="mx-auto mb-14 max-w-2xl text-center">
        <span
          class="mb-3 inline-flex items-center gap-1.5 rounded-full border border-primary-500/20 bg-primary-500/10 px-3 py-1 text-xs font-semibold tracking-wide text-primary-700 dark:text-primary-300"
        >
          <Icon name="bolt" size="xs" />
          <span>{{ t('home.architecture.eyebrow') }}</span>
        </span>
        <h2 class="text-3xl font-bold tracking-tight text-gray-900 dark:text-white sm:text-4xl">
          {{ t('home.architecture.title') }}
        </h2>
        <p class="mt-3 text-base text-gray-600 dark:text-dark-300">
          {{ t('home.architecture.subtitle') }}
        </p>
      </div>

      <!-- 4-Step Pipeline -->
      <div class="relative grid gap-6 md:grid-cols-2 lg:grid-cols-4">
        <!-- Connecting line on desktop -->
        <div
          class="pointer-events-none absolute left-12 right-12 top-12 hidden h-px bg-gradient-to-r from-primary-500/20 via-primary-500/60 to-primary-500/20 lg:block"
        ></div>

        <div
          v-for="(step, idx) in steps"
          :key="step.key"
          class="group relative rounded-2xl border border-gray-200/80 bg-white/85 p-6 shadow-sm backdrop-blur-sm transition-all duration-300 hover:-translate-y-1 hover:border-primary-300 hover:shadow-xl hover:shadow-primary-500/10 dark:border-dark-700/80 dark:bg-dark-900/75 dark:hover:border-primary-500/40"
        >
          <div class="mb-5 flex items-center justify-between">
            <div
              class="relative z-10 flex h-12 w-12 items-center justify-center rounded-xl text-white shadow-lg transition-transform duration-300 group-hover:scale-105"
              :class="step.iconBg"
            >
              <Icon :name="step.icon" size="lg" />
            </div>
            <span
              class="font-mono text-xs font-semibold text-gray-400 dark:text-dark-500"
            >
              0{{ idx + 1 }}
            </span>
          </div>

          <h3 class="mb-2 text-lg font-semibold text-gray-900 dark:text-white">
            {{ t(`home.architecture.steps.${step.key}.title`) }}
          </h3>
          <p class="text-sm leading-relaxed text-gray-600 dark:text-dark-400">
            {{ t(`home.architecture.steps.${step.key}.desc`) }}
          </p>
        </div>
      </div>
    </div>
  </section>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'

const { t } = useI18n()

const steps = [
  {
    key: 'client',
    icon: 'terminal' as const,
    iconBg: 'bg-gradient-to-br from-slate-700 to-slate-900 shadow-slate-500/20'
  },
  {
    key: 'gateway',
    icon: 'server' as const,
    iconBg: 'bg-gradient-to-br from-primary-500 to-teal-600 shadow-primary-500/30'
  },
  {
    key: 'scheduler',
    icon: 'swap' as const,
    iconBg: 'bg-gradient-to-br from-cyan-500 to-blue-600 shadow-cyan-500/30'
  },
  {
    key: 'upstream',
    icon: 'sparkles' as const,
    iconBg: 'bg-gradient-to-br from-emerald-500 to-teal-600 shadow-emerald-500/30'
  }
] as const
</script>
