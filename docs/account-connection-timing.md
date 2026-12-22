# 账号连接测试耗时

## 1. 范围与基线

账号管理的显式测试只展示真实可观察的时间和结果，不改变模型请求、凭据选择、请求次数、计费或普通路由。测试连接可能触发原有的错误态恢复，不是纯只读预览；查看回执不再发测试请求。

## 2. 真实调用链与采集边界

账号列表实际挂载 `components/admin/account/AccountTestModal.vue`；组件库导出的 `components/account/AccountTestModal.vue` 有不同的专用模式。两者均 POST `/api/v1/admin/accounts/:id/test`，
经过 `admin.AccountHandler.Test` → `AccountTestService.TestAccountConnection` → 实际平台分支。
handler 在解析参数前保存开始时间，service 建立独立 requesttiming collector；后台直接调用从 service 入口开始。
service 退出时先完成平台函数的 body close 和共用 keepalive 清理，再生成最终计时；不含 handler 后续限流恢复。
非法 account ID 的 HTTP 400 仍走原验证响应；UI 显示未收到服务端指标，不伪造测试时间。

| 实际分支 | 连接/响应头 | 首内容/流输出 |
| --- | --- | --- |
| OpenAI API-key Responses / Chat Completions、OAuth Codex Responses、compact | 测试适配器 → StartAttempt → repository StartTransport/httptrace | 四种真实流解析器之一；compact 的缓冲解析不冒充实时边界 |
| Claude API-key/OAuth/Vertex、Gemini API-key/OAuth/service-account、Grok text、聚合平台的实际 SSE 分支 | 同一测试适配器，保留原 TLS/profile/凭据/重试 | Responses / Chat / Claude / Gemini 的非空白可见文本解析点 |
| OpenAI API-key 图片、Bedrock、TypeSafe、Grok 图片/视频/搜索/语音等 HTTP 分支 | 能观察到时采集；多次请求不折算成单个网络阶段 | 非流不适用；诊断文字、上传提示、媒体 URL 不算文本 token |
| BPS/SIWC/Prism、OAuth 图片工具、Antigravity、插件、Grok Realtime 等委托/缓冲路径 | 仅呈现已有 collector 实际采集到的单次 HTTP 边界，否则缺失 | 未暴露实时文本解析时显示 unsupported_path；不从缓冲结果或通用 content 事件推算 |
| synthetic 标记账号、找不到账号、缺凭据、前置失败 | 都有生命周期事件；未发生的网络阶段缺失 | 未发生/未采集，不补 0 |

测试专用 HTTPUpstream 适配器只委托原调用。共享 service 不被复制或修改，不增加重试。
解析器通过 `ResponseContext` 绑定真实响应的 trace，复用 `Output`/`Stage`，不改普通 gateway 的路由行为。
v2.25.4 已退役业务逐请求耗时与连接诊断；本页的显式账号连接测试仍独立执行，仅在内存中汇总，不写退休的诊断表。

## 3. 测量口径与重叠

所有毫秒值来自同一个 collector 的单调时钟。开始/完成是带时区的 RFC3339 时间，
完成戳由开始时间加单调总时长得到，避免墙钟调整改变经过时间。UI 转为浏览器本地时间，并明确显示 IANA 时区与 UTC 偏移。

| 项目 | 起点 → 终点 | 与其他项目关系 / 缺失口径 |
| --- | --- | --- |
| 总耗时 | handler/service 开始 → service 完成清理、冻结 collector | 包含其余阶段；不含最终 timing 事件写出与 handler 后续状态恢复 |
| 获取连接 | HTTP GetConn → GotConn | 包含连接池、DNS、TCP、TLS 等待；复用连接显示 — + connection_reused，不声明新建连接耗时 |
| 等待响应头 | WroteRequest 成功 → Client.Do 返回完整响应头 | 在解压初始化之前标记，不能用首字节冒充；包括上游等待，不是纯网络传输 |
| 首内容 token | 单次上游调用开始 → 首个解析出的非空白可见文本 | 包含连接、头等待、读取/调度/解析；是内容观测，不是 tokenizer 或模型内部计时 |
| 流输出 | 首可见文本 → 解析器完成/错误/取消返回 | 包含后续读取、解析、调度、本地写出；不是客户端接收时间，可与本地处理重叠 |
| 本地处理（事件编码） | 每次 SSE JSON 编码的显式 Observe 起止 | 时长为不连续编码片段之和；start/end 是所有片段的外包区间，segments 表示数量。排除网络读、写出/背压、最终 timing 事件和其他未采集工作 |

首次语义内容不包括 SSE 注释、心跳、metadata、空字符串、纯空白或首 byte。
文本必须来自具体协议解析器，不根据 `sendEvent(content)` 盲目采集，避免把状态说明或上传提示当成 token。
非流的首内容与流输出显示 `—` + non_stream；成功但未提供实时解析边界的分支说明不可测。
网络阶段只有单次 egress 才呈现；有单次物理 HTTP trace 时优先使用，物理重试的连接/头等待不合成一段。
多次 egress 的首内容/流输出也不跨请求合成。采集上限触发后，省略不完整阶段并注明 collector_limit。

各项有重叠，不能相加；不得用“总耗时减网络”命名为模型计算或本地 CPU 时间。
缺失值不序列化数值，UI 显示 `—` 和原因；真实观测到的 0 保持有效。

## 4. 事件、结果与资源生命周期

增加可选 `timing` SSE 事件，既有 `test_start`/`content`/`status`/`image`/`test_complete`/`error` 保留。
开始事件 outcome=running，无 finished_at/total_ms；最终事件包含不可变白名单结果，outcome 为 success/error/timeout/canceled。
不暴露任意错误字符串。保持原业务错误事件；超时也通过 trace 的规范错误类型识别，避免字符串化后丢失分类。
Claude/Gemini 在没有协议终止标志的 EOF 现在返回明确错误，与 Responses/Chat 的不完整流口径一致。

keepalive 停止并等待协程退出后才发最终事件。上游 body 仍由原平台函数关闭，原 repository 负责 in-flight 释放。
取消时最终事件可能无法送达；UI 单独标注“此浏览器取消，未确认服务端完成”，不伪造服务端完成戳。
两处 UI 共用 reader，在中断时取消读取，退出时 releaseLock；新测试、换账号、关闭和卸载都会隔离旧请求事件。
旧服务端仅发旧事件时保留原业务结果并显示未提供计时；部分新流缺最终事件时显示不完整，避免当成旧协议成功。

## 5. UI 与兼容性

摘要显示开始/完成（明确本地时区）、总耗时、首内容和结果。
阶段详情用原生 details，默认折叠，包含边界、偏移、重叠说明和不可测原因。
支持英文/中文；小屏单列，长时区及说明可换行。
旧客户端忽略未知 timing 事件即可继续消费。无持久化或 DTO 数据库字段，不需要迁移或重新计费。

**账号测试回执与操作入口（U07/U18）。** 同一读取器处理已经存在的 `upstream_response`，仅展示服务端实际提供的 100–599 整数状态。只收原诊断限定的短标识，拒绝嵌套内容、原始头和正文。摘要先显示测试结果，再列最近一次上游响应；模型、请求编号、错误码留在折叠项，窄屏分行。两处使用同一套请求取消、输出和结果逻辑，各自保留请求头、模式、媒体和通知差异。只接收首个业务终态，允许其后的最终计时；测试进行中重复点击不再发请求。多次响应只看最后一次，不能据此证明模型真实、整轮成功、利润、计费或供货。失败、断流保留已收到的响应；重试、换号清空，迟到事件不覆盖新结果。后台计时与原有测试模式不变。

两处共用模型列表加载、优先级、授权提示和错误重试。只允许当前打开的账号更新选择；关闭或切换时清空旧选择，旧请求不改新账号的模型、模式或提示。模型列表重试只重读列表。管理弹窗的图片和音频测试不能同时使用，复用一份本地文件选择。换账号、切换模式、重新选择、取消、超限或关闭均撤下旧内容，读取未完成不发送。凭证运营入口服从站点设置，隐藏不取消失败解释与重试；不把账号或凭据放进链接。验证已打开/重新打开、异步换号、待授权、旧服务端与两处原协议的回归。无新依赖、日志、表、存储、后台任务或额外上游调用；回退前端即可。

## 6. 安全与范围审查

公开 DTO 是固定字段白名单：时间戳、范围/时长、片段数、模式、结果、稳定原因码。
禁止嵌入 Snapshot、Attempt、任意 event map、route、proxy/account ID、IP、URL、headers、credentials、请求/响应正文或原始错误。
测试包含敏感形状的虚构路由/ID，校验投影不含这些字段；不以真实生产配置或账号验证。
远端 fixture 的 adapter 只把虚构请求转向进程内 httptest HTTP，仍使用真实 repository transport；浏览器只重放这些 synthetic SSE。
截图/raw artifact 不提交到源码。未使用付费/生产账号，无 merge/release/deploy。

## 7. 本地隔离回归

在 `backend` 运行 `go test -race -tags=unit ./internal/integration/accountconnectiontiming -run '^TestAccountConnectionTiming' -count=1`，设置 `ACCOUNT_TIMING_FIXTURES_DIR` 为本次专用的空目录。把同一路径交给 `frontend` 的 `pnpm exec vitest run AccountConnectionTiming AccountTestModal localeKeyCompleteness`。无夹具时跳过的事件测试不算通过。只使用本机模拟响应，不访问生产或收费模型。

- `go test -race -tags=unit ./internal/service ./internal/handler/admin ./internal/integration/accountconnectiontiming -run ...`：真实 packages 编译与 synthetic 用例，保留 API-key/OAuth 管理边界回归，并运行既有账号、图片、compact、BPS、Grok 等定向回归。
- `go test -race ./internal/pkg/requesttiming`：全部 collector 测试；可控 clock 验证具体毫秒、首事件不覆盖、范围、分段累计和头时间不被正文准备覆盖。
- `go test ./internal/service ./internal/handler/admin -run '^$'`：无 unit tag 的普通 packages 编译；不使用 file-list 伪装集成。
- 真实 admin handler → service → repository HTTP transport → synthetic SSE：通道门控制 headers/content/terminal，无窄 sleep 范围断言；API-key/OAuth Responses、Chat、HTTP 拒绝、EOF、metadata-only、非流；可控取消/超时与真实客户端断开；同一服务实例的并发请求隔离。
- handler 捕获的 `.sse` artifact 由两处真实 Vue modal 通过 fetch/reader 消费，覆盖中英、旧协议、缺终态和取消清理；不是仅 mock timing 字段。另跑类型、定向 lint、locale 完整性。
- 使用 Chromium 内核浏览器挂载两处实际组件，重放同一份本地响应，核对中英、Asia/Seoul UTC+09:00、默认折叠、键盘重试与展开，并检查 320/390px 长编号不挤压标题或造成水平溢出。

隔离浏览器场景参考 `.github/scripts/account-connection-timing-browser.mjs`。界面夹具、截图和临时输出不进源码；发布、线上加载与真实上游联调另验。
