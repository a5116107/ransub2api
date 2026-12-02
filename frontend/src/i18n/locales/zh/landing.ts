export default {
  batchImageGuide: {
    title: '图片批量生成',
    description: '一次提交多条提示词，任务完成后可统一下载图片结果'
  },
  // Home Page
  home: {
    viewDocs: '查看文档',
    docs: '文档',
    switchToLight: '切换到浅色模式',
    switchToDark: '切换到深色模式',
    dashboard: '控制台',
    login: '登录',
    getStarted: '立即开始',
    goToDashboard: '进入控制台',
    keyUsage: '用量查询',
    nav: {
      architecture: '架构',
      providers: '平台矩阵',
      capabilities: '核心能力',
      comparison: '方案对比'
    },
    // Hero
    heroBadge: '企业级多模型 AI API 网关',
    heroSubtitle: '一个密钥，畅用多个 AI 模型',
    heroDescription: '无需管理多个订阅账号，一站式接入 Claude、GPT、Gemini 等主流 AI 服务',
    heroMetrics: {
      platformsCount: '15+',
      platformsLabel: '上游平台原生支持',
      protocolsCount: '4',
      protocolsLabel: '主流协议统一兼容',
      billingPrecision: '实时',
      billingLabel: 'Token 级精准计费'
    },
    simulator: {
      title: '路由过程演示',
      demoBadge: '交互示例',
      demoNotice: '仅演示流程，不发送请求。延迟、缓存率、账号和线路均为示例，不代表生产实测或当前可用性。',
      runButton: '模拟请求',
      running: '路由中...',
      copyBaseUrl: '复制 Base URL',
      copiedBaseUrl: '已复制',
      selectModel: '选择目标模型',
      pipeline: {
        inbound: '入站协议',
        guard: '网关准入',
        scheduler: '账号池调度',
        upstream: '上游交付'
      },
      guardChecks: '鉴权 ✓ · 白名单 ✓ · 冲突校验 ✓',
      schedulerNote: '会话粘性锁定 · 并发槽位',
      outputLabel: '流式输出示例',
      metrics: {
        ttft: '示例首 Token',
        tokens: '示例 Token',
        route: '示例策略'
      }
    },
    inspector: {
      eyebrow: '交互式路由探测器',
      title: '15+ 上游平台，点击即查协议与端点',
      subtitle: '查看已支持的协议接入方式；实际可用模型和权限以你的产品配置为准，不代表此刻所有平台均可用。',
      gatewayFamily: '所属网关族',
      routingStrategy: '分流策略',
      routingInbound: '按入站协议透传',
      routingModel: '按模型名自动分流',
      routingStandard: '标准网关直连',
      supportedEndpoints: '支持协议端点',
      modesLabel: '接入模式',
      compositeSupport: '已加入组合分组 (Composite) 优先级队列'
    },
    bento: {
      poolTitle: '智能账号池与无感故障转移',
      poolDesc: 'OAuth / Setup Token / API Key 混合池化，在输出前且符合重试条件时自动切换；健康会话保持粘性。',
      demoNotice: '以下账号状态、价格、折扣和缓存率均为交互示例，不代表实时供给、销售报价或你的用量。',
      nodeHealthy: '健康',
      nodeRateLimited: '429 避让中',
      nodeStandby: '就绪',
      simulateFailover: '模拟限流切换',
      billingTitle: '计费与倍率示例',
      billingDesc: '支持缓存读写折扣、长上下文阶梯定价与分时倍率，每一分钱清晰可溯。',
      peakToggle: '分时低谷 0.5x',
      standardToggle: '标准时段 1.0x',
      cacheSave: '缓存命中节省'
    },
    // Architecture Flow
    architecture: {
      eyebrow: '请求调度全链路',
      title: '从密钥鉴权到上游交付的请求流程',
      subtitle: '每一次请求都经过精细化的策略校验、组合路由解析与健康账号池调度',
      steps: {
        client: {
          title: '任意客户端接入',
          desc: 'Claude Code、Codex CLI、OpenAI SDK 或 Gemini 客户端零改动直连'
        },
        gateway: {
          title: '统一网关解析',
          desc: 'API Key 鉴权、模型白名单准入、长上下文策略与组合路由改写'
        },
        scheduler: {
          title: '智能账号调度',
          desc: '并发槽位控制、会话粘性锁定、故障自动切换与区域健康探测'
        },
        upstream: {
          title: '15+ 上游交付',
          desc: 'SSE/WebSocket 实时流式透传，同步完成 Token 缓存与分时倍率计费'
        }
      }
    },
    // Provider Matrix
    providers: {
      title: '全栈 AI 平台与多协议矩阵',
      description: '一个统一网关，覆盖国际前沿大模型与国内主流 AI 平台，支持按入站协议或模型名自动分流',
      supported: '已支持',
      soon: '即将推出',
      claude: 'Claude',
      gemini: 'Gemini',
      antigravity: 'Antigravity',
      more: '更多',
      filters: {
        all: '全部平台',
        global: '国际前沿',
        cn: '国产大模型',
        coding: '编程与智能体'
      },
      badges: {
        cn: '国产直连',
        multiProtocol: '多协议',
        composite: '支持组合路由'
      },
      gateways: {
        anthropic: 'Anthropic 网关',
        openai: 'OpenAI 网关',
        gemini: 'Gemini 网关',
        antigravity: 'Antigravity 网关'
      },
      compositeNote: '组合分组 (Composite) 可将多个平台聚合为单一密钥，按模型前缀与优先级自动路由。'
    },
    features: {
      eyebrow: '核心能力',
      title: '为高可用与精细化运营而生',
      subtitle: '不仅是一个反向代理，更是集路由调度、风控审计与精确计费于一体的完整 AI 网关基础设施',
      unifiedGateway: '多协议统一网关',
      unifiedGatewayDesc: '同时兼容 /v1/messages、/v1/responses、/v1/chat/completions 与 /v1beta，一个密钥畅通全生态。',
      multiAccount: '高可用账号池调度',
      multiAccountDesc: '支持 OAuth、Setup Token 与 API Key 混合池化，具备会话粘性、限流避让与自动故障转移。',
      balanceQuota: '精细化计费与配额',
      balanceQuotaDesc: '支持缓存读写计费、长上下文阶梯价、分时倍率与分组独立倍率，消费明细实时可查。',
      compositeRouting: '组合分组路由',
      compositeRoutingDesc: '将多个上游平台聚合为单一 API Key，依据模型名与端点协议自动改写并精准分发。',
      securityGuard: '企业级安全与风控',
      securityGuardDesc: '内置模型白名单、IP 访问审计、客户端识别与请求体冲突校验，严守网关安全边界。',
      observability: '实时监控与模型广场',
      observabilityDesc: '开箱即用的渠道健康度监控、公开模型价目广场与免登录 API Key 用量实时查询。'
    },
    // 优势对比
    comparison: {
      eyebrow: '方案对比',
      title: '为什么选择我们？',
      subtitle: '告别分散订阅与单点限流，用统一的工程化网关释放团队生产力',
      headers: {
        feature: '对比维度',
        official: '传统官方订阅',
        us: '本平台统一网关'
      },
      items: {
        pricing: {
          feature: '付费方式',
          official: '固定月费，用不完也付',
          us: '按量付费，用多少付多少'
        },
        models: {
          feature: '模型选择',
          official: '单一服务商，切换成本高',
          us: '15+ 平台模型随意切换'
        },
        management: {
          feature: '账号管理',
          official: '每个服务单独申请与维护',
          us: '统一密钥，一站式管理'
        },
        stability: {
          feature: '服务稳定性',
          official: '单账号易触发频率限制',
          us: '多账号池，会话粘性与自动切换'
        },
        control: {
          feature: '用量控制',
          official: '缺乏团队配额与细粒度账单',
          us: '支持配额上限、分时倍率与明细审计'
        }
      }
    },
    // CTA 区块
    cta: {
      title: '准备好接入统一 AI 网关了吗？',
      description: '立即登录控制台创建你的专属 API Key，或前往模型广场与用量查询体验完整能力',
      button: '立即开始使用',
      plazaButton: '浏览模型广场',
      usageButton: '查询 Key 用量'
    },
    footer: {
      allRightsReserved: '保留所有权利。',
      quickLinks: '快速入口',
      modelPlaza: '模型广场',
      keyUsage: 'Key 用量查询'
    }
  },

  // Key Usage Query Page
  keyUsage: {
    title: 'API Key 用量查询',
    subtitle: '输入您的 API Key 以查看实时消费金额与使用状态',
    placeholder: 'sk-ant-mirror-xxxxxxxxxxxx',
    query: '查询',
    querying: '查询中...',
    privacyNote: '您的 Key 仅在浏览器本地处理，不会被存储',
    dateRange: '统计范围:',
    dateRangeToday: '今日',
    dateRange7d: '7 天',
    dateRange30d: '30 天',
    dateRange90d: '90 天',
    dateRangeCustom: '自定义',
    apply: '应用',
    used: '已使用',
    detailInfo: '详细信息',
    tokenStats: 'Token 统计',
    dailyDetail: '按日明细',
    modelStats: '模型用量统计',
    // Table headers
    date: '日期',
    model: '模型',
    requests: '请求数',
    inputTokens: '输入 Tokens',
    outputTokens: '输出 Tokens',
    cacheCreationTokens: '缓存创建',
    cacheReadTokens: '缓存读取',
    cacheWriteTokens: '缓存写入',
    totalTokens: '总 Tokens',
    cost: '费用',
    // Status
    quotaMode: 'Key 限额模式',
    walletBalance: '钱包余额',
    // Ring card titles
    totalQuota: '总额度',
    limit5h: '5 小时限额',
    limitDaily: '日限额',
    limit7d: '7 天限额',
    limitWeekly: '周限额',
    limitMonthly: '月限额',
    // Detail rows
    remainingQuota: '剩余额度',
    expiresAt: '过期时间',
    todayExpires: '(今日到期)',
    daysLeft: '({days} 天)',
    usedQuota: '已用额度',
    resetNow: '即将重置',
    subscriptionType: '订阅类型',
    billingType: '计费方式',
    subscriptionExpires: '订阅到期',
    // Usage stat cells
    todayRequests: '今日请求',
    todayInputTokens: '今日输入',
    todayOutputTokens: '今日输出',
    todayTokens: '今日 Tokens',
    todayCacheCreation: '今日缓存创建',
    todayCacheRead: '今日缓存读取',
    todayCost: '今日费用',
    rpmTpm: 'RPM / TPM',
    totalRequests: '累计请求',
    totalInputTokens: '累计输入',
    totalOutputTokens: '累计输出',
    totalTokensLabel: '累计 Tokens',
    totalCacheCreation: '累计缓存创建',
    totalCacheRead: '累计缓存读取',
    totalCost: '累计费用',
    avgDuration: '平均耗时',
    // Messages
    enterApiKey: '请输入 API Key',
    querySuccess: '查询成功',
    queryFailed: '查询失败',
    queryFailedRetry: '查询失败，请稍后重试',
    noDailyUsage: '暂无按日用量数据',
  },

  // Setup Wizard
  setup: {
    title: 'Sub2API 安装向导',
    description: '配置您的 Sub2API 实例',
    database: {
      title: '数据库配置',
      description: '连接到您的 PostgreSQL 数据库',
      host: '主机',
      port: '端口',
      username: '用户名',
      password: '密码',
      databaseName: '数据库名称',
      sslMode: 'SSL 模式',
      passwordPlaceholder: '密码',
      ssl: {
        disable: '禁用',
        require: '要求',
        verifyCa: '验证 CA',
        verifyFull: '完全验证'
      }
    },
    redis: {
      title: 'Redis 配置',
      description: '连接到您的 Redis 服务器',
      host: '主机',
      port: '端口',
      username: '用户名（可选）',
      password: '密码（可选）',
      database: '数据库',
      usernamePlaceholder: '默认用户留空',
      passwordPlaceholder: '密码',
      enableTls: '启用 TLS',
      enableTlsHint: '连接 Redis 时使用 TLS（公共 CA 证书）'
    },
    admin: {
      title: '管理员账户',
      description: '创建您的管理员账户',
      email: '邮箱',
      password: '密码',
      confirmPassword: '确认密码',
      passwordPlaceholder: '至少 8 个字符',
      confirmPasswordPlaceholder: '确认密码',
      passwordMismatch: '密码不匹配'
    },
    ready: {
      title: '准备安装',
      description: '检查您的配置并完成安装',
      database: '数据库',
      redis: 'Redis',
      adminEmail: '管理员邮箱'
    },
    status: {
      testing: '测试中...',
      success: '连接成功',
      testConnection: '测试连接',
      installing: '安装中...',
      completeInstallation: '完成安装',
      completed: '安装完成！',
      redirecting: '正在跳转到登录页面...',
      restarting: '服务正在重启，请稍候...',
      timeout: '服务重启时间超出预期，请手动刷新页面。'
    }
  },

  // Common
}
