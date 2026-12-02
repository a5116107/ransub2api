<template>
  <!-- Custom Home Content: Full Page Mode -->
  <div v-if="hasHomeContent" class="min-h-screen">
    <!-- iframe mode -->
    <iframe
      v-if="isHomeContentUrl"
      :src="homeContent.trim()"
      class="h-screen w-full border-0"
      allowfullscreen
    ></iframe>
    <!-- HTML mode - SECURITY: homeContent is admin-only setting, XSS risk is acceptable -->
    <div v-else v-html="homeContent"></div>
  </div>

  <!-- Compact Home Page -->
  <div
    v-else-if="compactHomeEnabled"
    data-testid="compact-home"
    class="flex min-h-screen flex-col bg-gray-50 text-gray-900 dark:bg-dark-950 dark:text-white"
  >
    <header class="border-b border-gray-200 px-4 py-4 sm:px-6 dark:border-dark-800">
      <nav class="mx-auto flex max-w-5xl flex-wrap items-center justify-between gap-3 sm:gap-4">
        <div class="flex min-w-0 flex-1 items-center gap-3">
          <img
            :src="siteLogo || '/logo.svg'"
            alt="Logo"
            class="h-9 w-9 shrink-0 rounded-lg object-contain"
          />
          <span class="min-w-0 truncate text-base font-semibold">{{ siteName }}</span>
        </div>
        <div class="flex max-w-full shrink-0 flex-wrap items-center justify-end gap-2">
          <LocaleSwitcher />
          <a
            v-if="docUrl"
            :href="docUrl"
            target="_blank"
            rel="noopener noreferrer"
            class="flex h-10 w-10 shrink-0 items-center justify-center rounded-lg text-gray-500 hover:bg-gray-100 dark:text-dark-400 dark:hover:bg-dark-800"
            :title="t('home.viewDocs')"
          >
            <Icon name="book" size="md" />
          </a>
          <router-link
            v-if="showModelPlazaEntry"
            to="/model-plaza"
            class="flex h-10 shrink-0 items-center gap-1.5 rounded-lg px-2.5 text-sm font-medium text-gray-500 hover:bg-gray-100 hover:text-gray-700 dark:text-dark-400 dark:hover:bg-dark-800 dark:hover:text-white"
            :title="t('nav.modelPlaza')"
          >
            <Icon name="grid" size="md" />
            <span class="hidden sm:inline">{{ t('nav.modelPlaza') }}</span>
          </router-link>
          <button
            class="flex h-10 w-10 shrink-0 items-center justify-center rounded-lg text-gray-500 hover:bg-gray-100 dark:text-dark-400 dark:hover:bg-dark-800"
            :title="isDark ? t('home.switchToLight') : t('home.switchToDark')"
            @click="toggleTheme"
          >
            <Icon v-if="isDark" name="sun" size="md" />
            <Icon v-else name="moon" size="md" />
          </button>
          <router-link
            :to="isAuthenticated ? dashboardPath : '/login'"
            class="inline-flex min-h-10 shrink-0 items-center justify-center rounded-lg bg-gray-900 px-4 py-2 text-sm font-medium text-white hover:bg-gray-800 dark:bg-white dark:text-gray-900 dark:hover:bg-gray-200"
          >
            {{ isAuthenticated ? t('home.dashboard') : t('home.login') }}
          </router-link>
        </div>
      </nav>
    </header>

    <main class="flex min-w-0 flex-1 items-center justify-center px-4 py-16 sm:px-6">
      <div class="min-w-0 max-w-2xl text-center">
        <img
          :src="siteLogo || '/logo.svg'"
          alt="Logo"
          class="mx-auto mb-6 h-20 w-20 rounded-2xl object-contain"
        />
        <h1 class="[overflow-wrap:anywhere] text-3xl font-bold md:text-4xl">{{ siteName }}</h1>
        <p class="mt-4 whitespace-pre-wrap [overflow-wrap:anywhere] text-base text-gray-600 dark:text-dark-300">{{ siteSubtitle }}</p>
        <router-link
          :to="isAuthenticated ? dashboardPath : '/login'"
          class="mt-8 inline-flex min-h-10 items-center justify-center rounded-lg bg-primary-600 px-5 py-2.5 text-sm font-medium text-white hover:bg-primary-700"
        >
          {{ isAuthenticated ? t('home.goToDashboard') : t('home.login') }}
        </router-link>
      </div>
    </main>

    <footer class="min-w-0 border-t border-gray-200 px-4 py-5 text-center text-sm text-gray-500 [overflow-wrap:anywhere] sm:px-6 dark:border-dark-800 dark:text-dark-400">
      &copy; {{ currentYear }} {{ siteName }}
    </footer>
  </div>

  <!-- Default Home Page -->
  <div
    v-else
    class="home-landing relative flex min-h-screen flex-col overflow-x-clip bg-slate-50 text-gray-900 dark:bg-dark-950 dark:text-white"
  >
    <!-- Ambient Background Layer -->
    <div class="pointer-events-none fixed inset-0 overflow-hidden">
      <div
        class="absolute -right-32 -top-32 h-[28rem] w-[28rem] rounded-full bg-primary-400/20 blur-3xl dark:bg-primary-500/15"
      ></div>
      <div
        class="absolute -left-32 top-1/3 h-[24rem] w-[24rem] rounded-full bg-cyan-400/15 blur-3xl dark:bg-cyan-500/10"
      ></div>
      <div
        class="absolute bottom-0 right-1/4 h-[22rem] w-[22rem] rounded-full bg-emerald-400/10 blur-3xl dark:bg-primary-400/10"
      ></div>
      <div
        class="absolute inset-0 bg-[linear-gradient(rgba(20,184,166,0.035)_1px,transparent_1px),linear-gradient(90deg,rgba(20,184,166,0.035)_1px,transparent_1px)] bg-[size:56px_56px]"
      ></div>
    </div>

    <!-- Sticky Glass Header -->
    <header
      class="sticky top-0 z-30 border-b border-gray-200/60 bg-white/75 backdrop-blur-xl transition-colors dark:border-dark-800/70 dark:bg-dark-950/75"
    >
      <nav class="mx-auto flex max-w-6xl items-center justify-between gap-4 px-6 py-3.5">
        <!-- Brand -->
        <div class="flex min-w-0 items-center gap-3">
          <div class="h-9 w-9 shrink-0 overflow-hidden rounded-xl shadow-md ring-1 ring-black/5 dark:ring-white/10">
            <img :src="siteLogo || '/logo.svg'" alt="Logo" class="h-full w-full object-contain" />
          </div>
          <span class="truncate text-base font-bold tracking-tight text-gray-900 dark:text-white">
            {{ siteName }}
          </span>
        </div>

        <!-- Anchor Navigation (Desktop) -->
        <div class="hidden items-center gap-6 text-sm font-medium text-gray-600 lg:flex dark:text-dark-300">
          <a href="#architecture" class="transition-colors hover:text-primary-600 dark:hover:text-primary-400">
            {{ t('home.nav.architecture') }}
          </a>
          <a href="#providers" class="transition-colors hover:text-primary-600 dark:hover:text-primary-400">
            {{ t('home.nav.providers') }}
          </a>
          <a href="#capabilities" class="transition-colors hover:text-primary-600 dark:hover:text-primary-400">
            {{ t('home.nav.capabilities') }}
          </a>
          <a href="#comparison" class="transition-colors hover:text-primary-600 dark:hover:text-primary-400">
            {{ t('home.nav.comparison') }}
          </a>
        </div>

        <!-- Nav Actions -->
        <div class="flex shrink-0 items-center gap-2 sm:gap-3">
          <LocaleSwitcher />

          <a
            v-if="docUrl"
            :href="docUrl"
            target="_blank"
            rel="noopener noreferrer"
            class="rounded-lg p-2 text-gray-500 transition-colors hover:bg-gray-100 hover:text-gray-700 dark:text-dark-400 dark:hover:bg-dark-800 dark:hover:text-white"
            :title="t('home.viewDocs')"
          >
            <Icon name="book" size="md" />
          </a>

          <router-link
            v-if="showModelPlazaEntry"
            to="/model-plaza"
            class="inline-flex items-center gap-1.5 rounded-lg px-2.5 py-2 text-sm font-medium text-gray-600 transition-colors hover:bg-gray-100 hover:text-gray-900 dark:text-dark-300 dark:hover:bg-dark-800 dark:hover:text-white"
            :title="t('nav.modelPlaza')"
          >
            <Icon name="grid" size="md" />
            <span class="hidden sm:inline">{{ t('nav.modelPlaza') }}</span>
          </router-link>

          <router-link
            to="/key-usage"
            class="hidden items-center gap-1.5 rounded-lg px-2.5 py-2 text-sm font-medium text-gray-600 transition-colors hover:bg-gray-100 hover:text-gray-900 sm:inline-flex dark:text-dark-300 dark:hover:bg-dark-800 dark:hover:text-white"
          >
            <Icon name="key" size="sm" />
            <span>{{ t('home.keyUsage') }}</span>
          </router-link>

          <button
            @click="toggleTheme"
            class="rounded-lg p-2 text-gray-500 transition-colors hover:bg-gray-100 hover:text-gray-700 dark:text-dark-400 dark:hover:bg-dark-800 dark:hover:text-white"
            :title="isDark ? t('home.switchToLight') : t('home.switchToDark')"
          >
            <Icon v-if="isDark" name="sun" size="md" />
            <Icon v-else name="moon" size="md" />
          </button>

          <router-link
            v-if="isAuthenticated"
            :to="dashboardPath"
            class="inline-flex items-center gap-1.5 rounded-full bg-gray-900 py-1.5 pl-1.5 pr-3 text-xs font-medium text-white shadow-sm transition-colors hover:bg-gray-800 dark:bg-white dark:text-gray-900 dark:hover:bg-gray-200"
          >
            <span
              class="flex h-5 w-5 items-center justify-center rounded-full bg-gradient-to-br from-primary-400 to-primary-600 text-[10px] font-semibold text-white"
            >
              {{ userInitial }}
            </span>
            <span>{{ t('home.dashboard') }}</span>
          </router-link>
          <router-link
            v-else
            to="/login"
            class="inline-flex items-center rounded-full bg-gray-900 px-4 py-1.5 text-xs font-semibold text-white shadow-sm transition-colors hover:bg-gray-800 dark:bg-white dark:text-gray-900 dark:hover:bg-gray-200"
          >
            {{ t('home.login') }}
          </router-link>
        </div>
      </nav>
    </header>

    <!-- Main Content -->
    <main class="relative z-10 flex-1">
      <!-- Hero Section -->
      <section class="mx-auto max-w-6xl px-6 pb-16 pt-14 lg:pb-24 lg:pt-20">
        <div class="flex flex-col items-center justify-between gap-12 lg:flex-row lg:gap-14">
          <!-- Left: Value Proposition -->
          <div class="flex-1 text-center lg:text-left">
            <div
              class="mb-5 inline-flex items-center gap-2 rounded-full border border-primary-500/25 bg-primary-500/10 px-3.5 py-1.5 text-xs font-semibold text-primary-700 dark:text-primary-300"
            >
              <span class="relative flex h-2 w-2">
                <span
                  class="absolute inline-flex h-full w-full animate-ping rounded-full bg-primary-400 opacity-75"
                ></span>
                <span class="relative inline-flex h-2 w-2 rounded-full bg-primary-500"></span>
              </span>
              <span>{{ t('home.heroBadge') }}</span>
            </div>

            <h1
              class="text-4xl font-extrabold tracking-tight text-gray-900 dark:text-white sm:text-5xl lg:text-6xl"
            >
              {{ siteName }}
            </h1>
            <p
              class="mt-3 bg-gradient-to-r from-primary-600 via-teal-500 to-cyan-600 bg-clip-text text-xl font-bold text-transparent dark:from-primary-300 dark:via-teal-300 dark:to-cyan-300 sm:text-2xl"
            >
              {{ t('home.heroSubtitle') }}
            </p>
            <p class="mt-4 max-w-xl text-base leading-relaxed text-gray-600 dark:text-dark-300 lg:mx-0 mx-auto sm:text-lg">
              {{ siteSubtitle || t('home.heroDescription') }}
            </p>

            <!-- Primary & Secondary Actions -->
            <div class="mt-8 flex flex-wrap items-center justify-center gap-3.5 lg:justify-start">
              <router-link
                :to="isAuthenticated ? dashboardPath : '/login'"
                class="btn btn-primary px-7 py-3 text-base shadow-lg shadow-primary-500/30"
              >
                <span>{{ isAuthenticated ? t('home.goToDashboard') : t('home.getStarted') }}</span>
                <Icon name="arrowRight" size="md" :stroke-width="2" />
              </router-link>

              <router-link
                v-if="showModelPlazaEntry"
                to="/model-plaza"
                class="inline-flex items-center gap-2 rounded-xl border border-gray-200 bg-white/90 px-5 py-3 text-sm font-semibold text-gray-700 shadow-sm transition-all hover:border-primary-300 hover:text-primary-700 dark:border-dark-700 dark:bg-dark-900/80 dark:text-dark-200 dark:hover:border-primary-500/40 dark:hover:text-primary-300"
              >
                <Icon name="grid" size="sm" />
                <span>{{ t('home.cta.plazaButton') }}</span>
              </router-link>

              <router-link
                to="/key-usage"
                class="inline-flex items-center gap-2 rounded-xl border border-gray-200 bg-white/90 px-5 py-3 text-sm font-semibold text-gray-700 shadow-sm transition-all hover:border-primary-300 hover:text-primary-700 dark:border-dark-700 dark:bg-dark-900/80 dark:text-dark-200 dark:hover:border-primary-500/40 dark:hover:text-primary-300"
              >
                <Icon name="key" size="sm" />
                <span>{{ t('home.cta.usageButton') }}</span>
              </router-link>
            </div>

            <!-- Key Gateway Metrics -->
            <div
              class="mt-10 grid grid-cols-3 gap-4 border-t border-gray-200/80 pt-7 dark:border-dark-800/80"
            >
              <div>
                <div class="text-2xl font-extrabold text-gray-900 dark:text-white">
                  {{ t('home.heroMetrics.platformsCount') }}
                </div>
                <div class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
                  {{ t('home.heroMetrics.platformsLabel') }}
                </div>
              </div>
              <div>
                <div class="text-2xl font-extrabold text-gray-900 dark:text-white">
                  {{ t('home.heroMetrics.protocolsCount') }}
                </div>
                <div class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
                  {{ t('home.heroMetrics.protocolsLabel') }}
                </div>
              </div>
              <div>
                <div class="text-2xl font-extrabold text-primary-600 dark:text-primary-400">
                  {{ t('home.heroMetrics.billingPrecision') }}
                </div>
                <div class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
                  {{ t('home.heroMetrics.billingLabel') }}
                </div>
              </div>
            </div>
          </div>

          <!-- Right: Interactive Protocol Terminal -->
          <div class="flex w-full flex-1 justify-center lg:justify-end">
            <InteractiveTerminal :api-base-url="apiBaseUrl" />
          </div>
        </div>
      </section>

      <!-- Architecture Pipeline -->
      <ArchitectureFlow />

      <!-- 15+ Providers & Multi-Protocol Matrix -->
      <ProviderMatrix :show-model-plaza-entry="showModelPlazaEntry" />

      <!-- Capabilities Bento Grid & Comparison Table -->
      <CapabilitiesSection />

      <!-- Bottom CTA Banner -->
      <section class="mx-auto max-w-6xl px-6 pb-20">
        <div
          class="relative overflow-hidden rounded-3xl border border-primary-500/20 bg-gradient-to-br from-slate-900 via-slate-900 to-teal-950 p-8 text-white shadow-2xl sm:p-12"
        >
          <div
            class="pointer-events-none absolute -right-20 -top-20 h-64 w-64 rounded-full bg-primary-500/20 blur-3xl"
          ></div>
          <div class="relative z-10 flex flex-col items-start justify-between gap-8 lg:flex-row lg:items-center">
            <div class="max-w-2xl">
              <h2 class="text-2xl font-bold tracking-tight sm:text-3xl">
                {{ t('home.cta.title') }}
              </h2>
              <p class="mt-3 text-sm leading-relaxed text-slate-300 sm:text-base">
                {{ t('home.cta.description') }}
              </p>
            </div>
            <div class="flex flex-wrap items-center gap-3">
              <router-link
                :to="isAuthenticated ? dashboardPath : '/login'"
                class="inline-flex items-center gap-2 rounded-xl bg-primary-500 px-6 py-3 text-sm font-semibold text-white shadow-lg shadow-primary-500/30 transition-all hover:bg-primary-400"
              >
                <span>{{ isAuthenticated ? t('home.goToDashboard') : t('home.cta.button') }}</span>
                <Icon name="arrowRight" size="sm" />
              </router-link>
              <router-link
                v-if="showModelPlazaEntry"
                to="/model-plaza"
                class="inline-flex items-center gap-2 rounded-xl border border-white/15 bg-white/10 px-5 py-3 text-sm font-semibold text-white backdrop-blur-sm transition-colors hover:bg-white/20"
              >
                <span>{{ t('home.cta.plazaButton') }}</span>
              </router-link>
            </div>
          </div>
        </div>
      </section>
    </main>

    <!-- Footer -->
    <footer class="relative z-10 border-t border-gray-200/70 bg-white/60 px-6 py-8 backdrop-blur-sm dark:border-dark-800/70 dark:bg-dark-950/60">
      <div
        class="mx-auto flex max-w-6xl flex-col items-center justify-between gap-4 text-center sm:flex-row sm:text-left"
      >
        <p class="text-sm text-gray-500 dark:text-dark-400">
          &copy; {{ currentYear }} {{ siteName }}. {{ t('home.footer.allRightsReserved') }}
        </p>
        <div class="flex flex-wrap items-center justify-center gap-5 text-sm">
          <router-link
            v-if="showModelPlazaEntry"
            to="/model-plaza"
            class="text-gray-500 transition-colors hover:text-gray-900 dark:text-dark-400 dark:hover:text-white"
          >
            {{ t('home.footer.modelPlaza') }}
          </router-link>
          <router-link
            to="/key-usage"
            class="text-gray-500 transition-colors hover:text-gray-900 dark:text-dark-400 dark:hover:text-white"
          >
            {{ t('home.footer.keyUsage') }}
          </router-link>
          <a
            v-if="docUrl"
            :href="docUrl"
            target="_blank"
            rel="noopener noreferrer"
            class="text-gray-500 transition-colors hover:text-gray-900 dark:text-dark-400 dark:hover:text-white"
          >
            {{ t('home.docs') }}
          </a>
          <a
            :href="githubUrl"
            target="_blank"
            rel="noopener noreferrer"
            class="text-gray-500 transition-colors hover:text-gray-900 dark:text-dark-400 dark:hover:text-white"
          >
            GitHub
          </a>
        </div>
      </div>
    </footer>
  </div>
</template>

<script setup lang="ts">
import { ref, computed, onMounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAuthStore, useAppStore } from '@/stores'
import LocaleSwitcher from '@/components/common/LocaleSwitcher.vue'
import Icon from '@/components/icons/Icon.vue'
import InteractiveTerminal from '@/components/home/InteractiveTerminal.vue'
import ArchitectureFlow from '@/components/home/ArchitectureFlow.vue'
import ProviderMatrix from '@/components/home/ProviderMatrix.vue'
import CapabilitiesSection from '@/components/home/CapabilitiesSection.vue'
import { sanitizeUrl } from '@/utils/url'
import { FeatureFlags, isFeatureFlagEnabled } from '@/utils/featureFlags'

const { t } = useI18n()

const authStore = useAuthStore()
const appStore = useAppStore()

// Site settings - directly from appStore (already initialized from injected config)
const siteName = computed(() => appStore.cachedPublicSettings?.site_name || appStore.siteName || 'Sub2API')
const siteLogo = computed(() => sanitizeUrl(appStore.cachedPublicSettings?.site_logo || appStore.siteLogo || '', { allowRelative: true, allowDataUrl: true }))
const siteSubtitle = computed(() => appStore.cachedPublicSettings?.site_subtitle || 'AI API Gateway Platform')
const apiBaseUrl = computed(() => appStore.cachedPublicSettings?.api_base_url || appStore.apiBaseUrl || '')
const docUrl = computed(() => sanitizeUrl(appStore.cachedPublicSettings?.doc_url || appStore.docUrl || ''))
const homeContent = computed(() => appStore.cachedPublicSettings?.home_content || '')
const hasHomeContent = computed(() => homeContent.value.trim().length > 0)
const compactHomeEnabled = computed(() => appStore.cachedPublicSettings?.compact_home_enabled === true)
const modelPlazaEnabled = computed(() => isFeatureFlagEnabled(FeatureFlags.modelPlaza))

// Check if homeContent is a URL (for iframe display)
const isHomeContentUrl = computed(() => {
  const content = homeContent.value.trim()
  return content.startsWith('http://') || content.startsWith('https://')
})

// Theme
const isDark = ref(document.documentElement.classList.contains('dark'))

// GitHub URL
const githubUrl = 'https://github.com/a5116107/ransub2api'

// Auth state
const isAuthenticated = computed(() => authStore.isAuthenticated)
const modelPlazaRequiresAuth = computed(
  () => appStore.cachedPublicSettings?.model_plaza_require_auth === true,
)
const showModelPlazaEntry = computed(
  () => modelPlazaEnabled.value && (isAuthenticated.value || !modelPlazaRequiresAuth.value),
)
const isAdmin = computed(() => authStore.isAdmin)
const dashboardPath = computed(() => isAdmin.value ? '/admin/dashboard' : '/dashboard')
const userInitial = computed(() => {
  const user = authStore.user
  if (!user || !user.email) return ''
  return user.email.charAt(0).toUpperCase()
})

// Current year for footer
const currentYear = computed(() => new Date().getFullYear())

// Toggle theme
function toggleTheme() {
  isDark.value = !isDark.value
  document.documentElement.classList.toggle('dark', isDark.value)
  localStorage.setItem('theme', isDark.value ? 'dark' : 'light')
}

// Initialize theme
function initTheme() {
  const savedTheme = localStorage.getItem('theme')
  if (
    savedTheme === 'dark' ||
    (!savedTheme && window.matchMedia('(prefers-color-scheme: dark)').matches)
  ) {
    isDark.value = true
    document.documentElement.classList.add('dark')
  }
}

onMounted(() => {
  initTheme()

  // Check auth state
  authStore.checkAuth()

  // Ensure public settings are loaded (will use cache if already loaded from injected config)
  if (!appStore.publicSettingsLoaded) {
    appStore.fetchPublicSettings()
  }
})
</script>

<style scoped>
@media (prefers-reduced-motion: reduce) {
  .home-landing :deep(*) {
    animation: none !important;
    transition: none !important;
  }
}
</style>
