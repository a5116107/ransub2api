# 项目状态
## 恢复检查点
<!-- resume:start -->
任务：12-24 单模型看板；28项20完/8进，R3另列。
授权：本地改码/验证/提交；不发版/生产。
进度：U08/U11本地完成；U12/U14/U18部分。历史绑账号/映射/线路/用法且读取零外呼；检测复用原表单/预算、暂停并读回。
回归：Go/PG/Redis5/vet；repo/service 88.448s/299.131s、WS×5；FE 14/1054，本轮4/453，类型/lint/模拟三屏；service单测1.866s；Astra只读审查无问题。系统Redis3.0.504专项。
下一步：六个临时文件清理被宿主策略拦截，保留原路径；外部验收按供应商/运营/发布证据与授权推进。
外等：身份/实扣/缓存共享、公网角色旅程及发布仍待证据；临时路径见DECISIONS。
<!-- resume:end -->
## 目标与入口
[方案](monitor-driven-scheduling-design.md#supply-plan) · [清单](monitor-driven-scheduling-design.md#supply-tasks) · [图册](production-observation-flow.html) · [历史](DECISIONS.md)
固定售价、多源调度、质量与缓存；现金价延期。U01–20见§13.4。
## 任务进度（原28项，子项与R3不另计）
| 任务 | 状态 | 已验证范围 / 剩余验收 |
| --- | --- | --- |
| D1 | done | 配置/倍率/共享Key/补丁边界 |
| D2 | in_progress | D2.1–D2.4/共享Key/多出站/区域视频账本已验；unknown待关联 |
| D2.1–D2.4 | done | 峰值/新鲜度、New API多组、线路变更、9平台终检已验 |
| D3.1 | done | gpt-6.1-sol工具往返/唯一用量已验；非自动监测 |
| D3/D3.2 | in_progress | 线路围栏/v6/资格已验；身份、插件及其他scope待核 |
| D4.1/D4.2 | done | 账号消失、配置异常拒绝与恢复；HTTP/WS/免费及双平台已验 |
| M1–M15 | done | 含M2.1–.3与M14回收 |
| D4 | in_progress | 三平台HTTP、Gemini撤价拒发及OpenAI原生WS过；响应价/WS/工具价待核 |
| D5 | in_progress | D5.4.6–.13、本地函数续接过；真实工具/组/缓存域待证 |
| D5.3.14 | done | 文本/函数独立观测；PG47.158s/双平台/UI已验 |
| D6 | in_progress | Responses/Chat/Messages/Gemini文本HTTP/WS过；其他协议/软迁移待验 |
| D6.2.1/.3/.4/.6/.7 | done | HTTP文本接管/Key容量、Messages/Gemini CAS、race/vet已验 |
| D6.2.8 | done | WS接管10项/资格20项、加密历史12项、service/handler vet |
| D6.2.2 | done | 调度/观察/隔离/并发/截断及管理HTTP已验；非席位/UI |
| D6.2.5/E1/E1.1 | done | 同scope供给/跨产品分页/原产品复核；API/PG/Redis/UI过 |
| D7.1 | done | 中性对照状态、中英/UI与公网加载已验；单样本结论保留 |
| D7.2 | done | 同源API/PG、中英总览及故障恢复见DECISIONS |
| D7 | in_progress | U01–05、产品本地联调过；运营实走待验 |
| U06 | partial | 本轮完成本地报价刷新、异常报价保护、余额独立、排序和组内恢复；备用/固定组的真实供应商证实、产品消费待证 |
| U07 | partial | 旧移组只读、定时/质量/首次准入、性能与产品过；守护仅提示，防重开待定 |
| U08 | done | 百站/分页/认领/报价；模型切换隔离与单行表现过 |
| U09 | partial | 登记/并发/重查/撤证及双版互拒过；待U06，混版禁加组 |
| U11 | done | 查漏/空档/判题/移组复测/排队告警/重启、单模型暂停保存与读回过 |
| U12 | partial | 17规则/恢复及三类历史线路隔离过；身份、工具待供应商证实 |
| U13 | partial | 超时/桥接、响应价30/严格分项31及Gemini撤价拒发过；改模、工具价/实支待证 |
| U14 | partial | 文字/函数12场、毛利/模型流量指标过；共享域及冷热待证 |
| U15 | partial | 三步核对/同站选组/核价、空池、付费与共享计划互斥、写后读回过；待真实供货组合 |
| U16 | partial | 限域、涨价/过期、移出恢复、人工关、双产品并发及在途结算过；真实组待验 |
| U10/U20 | pending | 供应商新回执；运营试用待授权 |
| U17 | partial | 五传输及流转普通、共享额度、断流、取消、涨价、可读函数历史过；其他历史及实支待证 |
| U18 | partial | 模拟API下中英三屏、模型计划保存读回过；公网角色旅程待验 |
| U19 | partial | 900组/1800账号/7200报价/45产品、100 Key多进程/判题重启过；全通道/混版待验 |
| D7.4-A1 | done | 来源登记闭环已验，见设计12.1.11 |
| D7.4-C2.1/C2.2 | done | 五门/工作台.3已上线；scope审核/原子确认双平台已验，非auto |
| D7.4-C2.3/C2.4 | done | scope持久/恢复及只读差量双平台已验；非auto |
| D7.4-C1.1 | done | 原定时v6/预算/私有线路/来源与UI已验，非身份认证 |
| D7.4-C1.2.1–C1.2.11 | in_progress | 文本/倍率/缓存/成本/速度/WS过；函数/工具往返待证 |
| D7.4-C1.3 | done | 九门资格/PG/API/UI与期限恢复已验；非auto |
| D7.4-C2.5 | done | 原子确认/回滚/Redis/HTTP/UI双平台已验；非auto |
| D7.4-C2.6–C2.9 | done | 来源auto、分页、回退；v5期限/队列推进已验 |
| D7.4-E2 | partial | 12-21观察：三张来源表空；7天未见供应商费用，实际组待核 |
| D7.4-A2 | in_progress | 固定组选路/组内切号与U17本地接替已验；供应商实证、产品消费待验 |
| D7.4-F0–F3 | done | 12/10 hk2基线；本地非独立备用、三屏、撤证恢复与工作台已验 |
| L-T1–T3 | done | 线路/overview无迁移；故障/否决/粘性/缓存计费已验；灰度待授权 |
| L-T4–T6 | done | 总览/诊断/向导/恢复/术语(1bad502/9616dc2)过；原向导待容器复核 |
| D7.4-B2.1–B2.6 | done | 分项/峰谷/费用上限、Free Fast及售价下界PG/UI已验；不独立授准入 |
| D7.4-B2.7–B2.19 | done | HTTP/WS文本及Key/渠道映射已验；响应价/WS账号桥接/工具费开放 |
| D8.1 | done | SIGTERM后台重启；Linux红→绿/13项/vet/lint及生产镜像重建过 |
| D8.2 | done | .1/.2管理并发及旧.9丢配置拒绝已验；84工具回归通过，非完整混版 |
| D8.3 | done | 双版HTTP容量/取消/零计费拒绝/结算与清理见DECISIONS |
| D8.4 | done | .4/.5 CLI双向协议/容量/续接/结算/回退已验 |
| D8.5 | in_progress | .1/.2取消/恢复/未知usage与回退已验；旧.5/.6漏账禁止混流 |
| D8.8–D8.11 | done | FIFO围栏/双发覆盖/用量观察；PG/UI/双平台/静态已验 |
| D8.12–D8.33 | done | 容量/scope/排队/CN增长/官方额度；双平台/PG/静态过 |
| D8 | in_progress | 报价切档/双版/周期/租约已验；全预算/多节点/混版待验 |
| D9 | in_progress | .2用量/UI及499归因已验；520/旧长流待证 |
| D9.2–D9.6 | done | 空池503、TCP reset、11427零记账、Gemini CLI、双平台与回退；详DECISIONS |
| R1/R1.1–R1.7 | done | PR7–14发行/回退/UI/结算已验，证据见DECISIONS |
| R2 | done | PR17已合并；生产.3精确源/镜像/UI/SSE单结算已验 |
| R2.cleanup | done | 12/10远端13.30GB，6容器健康 |
| R3 | in_progress | .9 已上线，原窗4919条缓存5.38s/尝试超10s，滚动1.22s/4.80s（SQL）。两窗需7/7，公网管理流程与来源7桶待核 |

- 唯一 production 树，禁推上游；[使用说明](../smart-ops-sidebar.md)。
## 外部等待与清理
- 自有分支推送及每15分钟检查均可能发行，待发布负责人授权或确认无发行同步路径；PR#19 DIRTY、719文件、无check/review，待冲突与验证。
- 12-9 公网200/单结算；余额SQL503+上游错，CPU待云商。
- D2/D4/A2待接入方证实组/模型/Fast；计费方核响应价、工具费及逐次实支。
- D9旧长流/520待客户端/Cloudflare请求关联；499与上游reset已分开。
- D3身份/插件待供应商补；U07防重开待运营定规则；公网登录待验。
- D5/D6待供应商/接入方补可信前缀/缓存共享/存活；净收益实证后验D7/D8。
- Windows符号链接待宿主开放（Linux过）；d93/gemini-codex 421MB待宿主释放，见DECISIONS。
- 凭据待`.codex/secrets/hudy-chatgpt.json`，验证后入group2。
- 历史临时EXE及U09临时目录待宿主清理，详DECISIONS。
