export default {
  batchImageGuide: {
    title: 'Batch Image Generation',
    description: 'Submit multiple prompts in one job and download the generated images when complete'
  },
  // Home Page
  home: {
    viewDocs: 'View Documentation',
    docs: 'Docs',
    switchToLight: 'Switch to Light Mode',
    switchToDark: 'Switch to Dark Mode',
    dashboard: 'Dashboard',
    login: 'Login',
    getStarted: 'Get Started',
    goToDashboard: 'Go to Dashboard',
    keyUsage: 'Key Usage',
    nav: {
      architecture: 'Architecture',
      providers: 'Providers',
      capabilities: 'Capabilities',
      comparison: 'Compare'
    },
    // Hero
    heroBadge: 'Enterprise Multi-Model AI API Gateway',
    heroSubtitle: 'One Key, All AI Models',
    heroDescription: 'No need to manage multiple subscriptions. Access Claude, GPT, Gemini and more with a single API key',
    heroMetrics: {
      platformsCount: '15+',
      platformsLabel: 'Upstream Platforms',
      protocolsCount: '4',
      protocolsLabel: 'Unified Protocols',
      billingPrecision: 'Live',
      billingLabel: 'Token-Level Billing'
    },
    simulator: {
      title: 'Routing Walkthrough',
      demoBadge: 'EXAMPLE',
      demoNotice: 'Illustrative data only. No request is sent; latency, cache rates, accounts and routes are not production measurements or availability guarantees.',
      runButton: 'Simulate',
      running: 'Routing...',
      copyBaseUrl: 'Copy Base URL',
      copiedBaseUrl: 'Copied',
      selectModel: 'Target Model',
      pipeline: {
        inbound: 'Inbound',
        guard: 'Gateway Guard',
        scheduler: 'Pool Scheduler',
        upstream: 'Upstream'
      },
      guardChecks: 'Auth ✓ · Allowlist ✓ · Conflict Guard ✓',
      schedulerNote: 'Sticky Session · Slot',
      outputLabel: 'Example Stream Output',
      metrics: {
        ttft: 'Example TTFT',
        tokens: 'Example Tokens',
        route: 'Example Route'
      }
    },
    inspector: {
      eyebrow: 'Interactive Route Inspector',
      title: '15+ Upstreams — Click to Inspect Protocols',
      subtitle: 'Explore supported protocol integrations. Available models and access depend on your configured product, not this reference list.',
      gatewayFamily: 'Gateway Family',
      routingStrategy: 'Routing Strategy',
      routingInbound: 'By Inbound Protocol',
      routingModel: 'By Model Name',
      routingStandard: 'Direct Gateway',
      supportedEndpoints: 'Supported Endpoints',
      modesLabel: 'Access Modes',
      compositeSupport: 'Included in Composite Group precedence'
    },
    bento: {
      poolTitle: 'Resilient Account Pool & Automatic Failover',
      poolDesc: 'Pool OAuth, Setup Tokens, and API Keys. Eligible retries can switch accounts before output; healthy sessions retain their affinity.',
      demoNotice: 'The following account states, prices, discounts and cache rates are interactive examples, not live supply, an offer or your usage.',
      nodeHealthy: 'Healthy',
      nodeRateLimited: '429 Bypass',
      nodeStandby: 'Standby',
      simulateFailover: 'Simulate 429 Failover',
      billingTitle: 'Billing & Multiplier Example',
      billingDesc: 'Cache read/write discounts, long-context tiers, and time-of-day multipliers tracked down to the token.',
      peakToggle: 'Off-Peak 0.5x',
      standardToggle: 'Standard 1.0x',
      cacheSave: 'Cache Savings'
    },
    // Architecture Flow
    architecture: {
      eyebrow: 'Request Pipeline',
      title: 'From Auth to Upstream Delivery',
      subtitle: 'Every request passes through policy checks, composite route resolution, and healthy account scheduling',
      steps: {
        client: {
          title: 'Any Client SDK',
          desc: 'Drop-in support for Claude Code, Codex CLI, OpenAI SDK, and Gemini clients'
        },
        gateway: {
          title: 'Unified Gateway',
          desc: 'API key auth, model allowlist admission, long-context policy, and route rewriting'
        },
        scheduler: {
          title: 'Smart Scheduler',
          desc: 'Concurrency slot control, sticky sessions, automatic failover, and health probing'
        },
        upstream: {
          title: '15+ Upstreams',
          desc: 'SSE/WebSocket streaming passthrough with real-time cache and peak-rate billing'
        }
      }
    },
    // Provider Matrix
    providers: {
      title: 'Full-Stack AI Platforms & Multi-Protocol Matrix',
      description: 'One unified gateway spanning global frontier models and leading Chinese AI providers with automatic routing',
      supported: 'Supported',
      soon: 'Soon',
      claude: 'Claude',
      gemini: 'Gemini',
      antigravity: 'Antigravity',
      more: 'More',
      filters: {
        all: 'All Platforms',
        global: 'Global Frontier',
        cn: 'CN Providers',
        coding: 'Coding & Agents'
      },
      badges: {
        cn: 'CN Direct',
        multiProtocol: 'Multi-Protocol',
        composite: 'Composite Ready'
      },
      gateways: {
        anthropic: 'Anthropic Gateway',
        openai: 'OpenAI Gateway',
        gemini: 'Gemini Gateway',
        antigravity: 'Antigravity Gateway'
      },
      compositeNote: 'Composite groups aggregate multiple platforms behind a single key, routing automatically by model prefix and priority.'
    },
    features: {
      eyebrow: 'Core Capabilities',
      title: 'Built for High Availability & Fine-Grained Control',
      subtitle: 'More than a reverse proxy—a complete AI gateway combining smart routing, security auditing, and exact billing',
      unifiedGateway: 'Multi-Protocol Unified Gateway',
      unifiedGatewayDesc: 'Native compatibility with /v1/messages, /v1/responses, /v1/chat/completions, and /v1beta under a single API key.',
      multiAccount: 'Resilient Account Pool',
      multiAccountDesc: 'Pool OAuth, Setup Tokens, and API Keys with sticky sessions, rate-limit avoidance, and automatic failover.',
      balanceQuota: 'Precision Billing & Quotas',
      balanceQuotaDesc: 'Supports cache read/write pricing, long-context tiers, peak-hour multipliers, and real-time usage ledgers.',
      compositeRouting: 'Composite Group Routing',
      compositeRoutingDesc: 'Aggregate multiple upstream platforms behind one key with model-based protocol resolution and rewriting.',
      securityGuard: 'Enterprise Security & Risk Control',
      securityGuardDesc: 'Built-in model allowlists, IP auditing, client policy checks, and conflicting-field request validation.',
      observability: 'Live Monitor & Model Plaza',
      observabilityDesc: 'Real-time channel health monitoring, public Model Plaza pricing, and key-based usage lookup.'
    },
    // Comparison section
    comparison: {
      eyebrow: 'Comparison',
      title: 'Why Choose Us?',
      subtitle: 'Replace fragmented subscriptions and single-account limits with a unified engineering gateway',
      headers: {
        feature: 'Comparison',
        official: 'Official Subscriptions',
        us: 'Unified AI Gateway'
      },
      items: {
        pricing: {
          feature: 'Pricing',
          official: 'Fixed monthly fee, pay even if unused',
          us: 'Pay only for what you use'
        },
        models: {
          feature: 'Model Selection',
          official: 'Single provider with high switching cost',
          us: 'Switch freely across 15+ platforms'
        },
        management: {
          feature: 'Account Management',
          official: 'Manage each service separately',
          us: 'Unified key, one dashboard'
        },
        stability: {
          feature: 'Stability',
          official: 'Single account rate limits',
          us: 'Multi-account pool with sticky failover'
        },
        control: {
          feature: 'Usage Control',
          official: 'No team quotas or granular ledgers',
          us: 'Quotas, peak multipliers & detailed audits'
        }
      }
    },
    // CTA section
    cta: {
      title: 'Ready to Connect Your Unified AI Gateway?',
      description: 'Sign in to create your API key, or explore live model pricing and key usage tools right away',
      button: 'Get Started Now',
      plazaButton: 'Explore Model Plaza',
      usageButton: 'Check Key Usage'
    },
    footer: {
      allRightsReserved: 'All rights reserved.',
      quickLinks: 'Quick Links',
      modelPlaza: 'Model Plaza',
      keyUsage: 'Key Usage'
    }
  },

  // Key Usage Query Page
  keyUsage: {
    title: 'API Key Usage',
    subtitle: 'Enter your API Key to view real-time spending and usage status',
    placeholder: 'sk-ant-mirror-xxxxxxxxxxxx',
    query: 'Query',
    querying: 'Querying...',
    privacyNote: 'Your Key is processed locally in the browser and will not be stored',
    dateRange: 'Date Range:',
    dateRangeToday: 'Today',
    dateRange7d: '7 Days',
    dateRange30d: '30 Days',
    dateRange90d: '90 Days',
    dateRangeCustom: 'Custom',
    apply: 'Apply',
    used: 'Used',
    detailInfo: 'Detail Information',
    tokenStats: 'Token Statistics',
    dailyDetail: 'Daily Detail',
    modelStats: 'Model Usage Statistics',
    // Table headers
    date: 'Date',
    model: 'Model',
    requests: 'Requests',
    inputTokens: 'Input Tokens',
    outputTokens: 'Output Tokens',
    cacheCreationTokens: 'Cache Creation',
    cacheReadTokens: 'Cache Read',
    cacheWriteTokens: 'Cache Write',
    totalTokens: 'Total Tokens',
    cost: 'Cost',
    // Status
    quotaMode: 'Key Quota Mode',
    walletBalance: 'Wallet Balance',
    // Ring card titles
    totalQuota: 'Total Quota',
    limit5h: '5-Hour Limit',
    limitDaily: 'Daily Limit',
    limit7d: '7-Day Limit',
    limitWeekly: 'Weekly Limit',
    limitMonthly: 'Monthly Limit',
    // Detail rows
    remainingQuota: 'Remaining Quota',
    expiresAt: 'Expires At',
    todayExpires: '(expires today)',
    daysLeft: '({days} days)',
    usedQuota: 'Used Quota',
    resetNow: 'Resetting soon',
    subscriptionType: 'Subscription Type',
    billingType: 'Billing Type',
    subscriptionExpires: 'Subscription Expires',
    // Usage stat cells
    todayRequests: 'Today Requests',
    todayInputTokens: 'Today Input',
    todayOutputTokens: 'Today Output',
    todayTokens: 'Today Tokens',
    todayCacheCreation: 'Today Cache Creation',
    todayCacheRead: 'Today Cache Read',
    todayCost: 'Today Cost',
    rpmTpm: 'RPM / TPM',
    totalRequests: 'Total Requests',
    totalInputTokens: 'Total Input',
    totalOutputTokens: 'Total Output',
    totalTokensLabel: 'Total Tokens',
    totalCacheCreation: 'Total Cache Creation',
    totalCacheRead: 'Total Cache Read',
    totalCost: 'Total Cost',
    avgDuration: 'Avg Duration',
    // Messages
    enterApiKey: 'Please enter an API Key',
    querySuccess: 'Query successful',
    queryFailed: 'Query failed',
    queryFailedRetry: 'Query failed, please try again later',
    noDailyUsage: 'No daily usage data',
  },

  // Setup Wizard
  setup: {
    title: 'Sub2API Setup',
    description: 'Configure your Sub2API instance',
    database: {
      title: 'Database Configuration',
      description: 'Connect to your PostgreSQL database',
      host: 'Host',
      port: 'Port',
      username: 'Username',
      password: 'Password',
      databaseName: 'Database Name',
      sslMode: 'SSL Mode',
      passwordPlaceholder: 'Password',
      ssl: {
        disable: 'Disable',
        require: 'Require',
        verifyCa: 'Verify CA',
        verifyFull: 'Verify Full'
      }
    },
    redis: {
      title: 'Redis Configuration',
      description: 'Connect to your Redis server',
      host: 'Host',
      port: 'Port',
      username: 'Username (optional)',
      password: 'Password (optional)',
      database: 'Database',
      usernamePlaceholder: 'Leave empty for default user',
      passwordPlaceholder: 'Password',
      enableTls: 'Enable TLS',
      enableTlsHint: 'Use TLS when connecting to Redis (public CA certs)'
    },
    admin: {
      title: 'Admin Account',
      description: 'Create your administrator account',
      email: 'Email',
      password: 'Password',
      confirmPassword: 'Confirm Password',
      passwordPlaceholder: 'Min 8 characters',
      confirmPasswordPlaceholder: 'Confirm password',
      passwordMismatch: 'Passwords do not match'
    },
    ready: {
      title: 'Ready to Install',
      description: 'Review your configuration and complete setup',
      database: 'Database',
      redis: 'Redis',
      adminEmail: 'Admin Email'
    },
    status: {
      testing: 'Testing...',
      success: 'Connection Successful',
      testConnection: 'Test Connection',
      installing: 'Installing...',
      completeInstallation: 'Complete Installation',
      completed: 'Installation completed!',
      redirecting: 'Redirecting to login page...',
      restarting: 'Service is restarting, please wait...',
      timeout: 'Service restart is taking longer than expected. Please refresh the page manually.'
    }
  },

  // Common
}
