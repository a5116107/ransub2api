import type { GroupI18n, GroupPlatform, SubscriptionType } from "@/types";
import {
  createDefaultTimePricingForm,
  type PricingFormEntry,
} from "@/components/admin/channel/types";
import {
  createDefaultMessagesDispatchFormState,
  type MessagesDispatchMappingRow,
} from "./groupsMessagesDispatch";
import {
  reasoningEffortOverLimitDowngrade,
  type ReasoningEffortMappingRow,
} from "./groupsReasoningEffort";
import { createVideoModelPricesForm } from "./groupsVideoModelPricing";

// 简单账号类型（用于模型路由选择）
export interface SimpleAccount {
  id: number;
  name: string;
}

// 模型路由规则类型
export interface ModelRoutingRule {
  pattern: string;
  accounts: SimpleAccount[];
}

export const supportsLivePlatform = (platform: string): boolean =>
  platform === "openai" || platform === "composite";

export const emptyGroupPricing = (): PricingFormEntry => ({
  models: [],
  billing_mode: "token",
  input_price: null,
  output_price: null,
  cache_write_price: null,
  cache_write_1h_price: null,
  cache_write_12h_price: null,
  cache_read_price: null,
  reasoning_effort_multipliers: null,
  image_input_price: null,
  image_output_price: null,
  per_request_price: null,
  intervals: [],
  time_pricing: createDefaultTimePricingForm(),
});

export const addGroupPricing = (entries: PricingFormEntry[]) =>
  entries.push(emptyGroupPricing());

// 创建与编辑共用的分组表单初始值
export const createGroupFormState = () => {
  const dispatch = createDefaultMessagesDispatchFormState();
  return {
    name: "",
    description: "",
    i18n: {} as GroupI18n,
    platform: "anthropic" as GroupPlatform,
    rate_multiplier: 1.0,
    is_exclusive: false,
    subscription_type: "standard" as SubscriptionType,
    daily_limit_usd: null as number | null,
    weekly_limit_usd: null as number | null,
    monthly_limit_usd: null as number | null,
    long_context_pricing_enabled: true,
    force_openai_fast: false,
    force_openai_ultrafast: false,
    free_openai_fast: false,
    free_openai_ultrafast: false,
    model_pricing: [] as PricingFormEntry[],
    // 图片生成计费配置
    allow_image_generation: false,
    allow_batch_image_generation: false,
    image_count_billing: false,
    image_rate_independent: false,
    image_rate_multiplier: 1,
    batch_image_discount_multiplier: 0.5,
    batch_image_hold_multiplier: 0.6,
    image_price_1k: null as number | null,
    image_price_2k: null as number | null,
    image_price_4k: null as number | null,
    // 视频生成计费配置（仅 Grok 平台）
    video_rate_independent: false,
    video_rate_multiplier: 1,
    video_price_480p: null as number | null,
    video_price_720p: null as number | null,
    video_price_1080p: null as number | null,
    video_model_prices: createVideoModelPricesForm(),
    // Codex 网页搜索按次计费（仅 openai 平台）；null = 使用默认价 0.01
    web_search_price_per_call: null as number | null,
    search_price_per_1k: null as number | null,
    audio_realtime_price_per_min: null as number | null,
    audio_tts_price_per_million_chars: null as number | null,
    audio_stt_price_per_hour: null as number | null,
    // 高峰时段倍率配置
    peak_rate_enabled: false,
    peak_start: "",
    peak_end: "",
    peak_rate_multiplier: 1.0,
    // 分组利润控制；界面按百分比输入，提交时转小数
    profit_control_enabled: false,
    profit_min_margin_percent: 0,
    profit_safety_buffer_percent: 0,
    // Claude Code 客户端限制（仅 anthropic 平台）
    claude_code_only: false,
    fallback_group_id: null as number | null,
    fallback_group_id_on_invalid_request: null as number | null,
    // OpenAI Messages 调度配置（仅 openai 平台）
    allow_messages_dispatch: false,
    allow_live: false,
    opus_mapped_model: dispatch.opus_mapped_model,
    sonnet_mapped_model: dispatch.sonnet_mapped_model,
    haiku_mapped_model: dispatch.haiku_mapped_model,
    exact_model_mappings: [] as MessagesDispatchMappingRow[],
    // 账号过滤控制（OpenAI/Antigravity 平台）
    require_oauth_only: false,
    require_privacy_set: false,
    stream_only: false,
    codex_cli_only: false,
    block_subagents: false,
    model_routing_enabled: false,
    // 支持的模型系列（仅 antigravity 平台）
    supported_model_scopes: ["claude", "gemini_text", "gemini_image"] as string[],
    mcp_xml_inject: true,
    copy_accounts_from_group_ids: [] as number[],
    // 分组级 RPM 限制（0 = 不限制）
    rpm_limit: 0 as number,
    max_reasoning_effort: "",
    max_reasoning_effort_over_limit: reasoningEffortOverLimitDowngrade,
    reasoning_effort_mappings: [] as ReasoningEffortMappingRow[],
  };
};

export type GroupFormState = ReturnType<typeof createGroupFormState>;
