# 项目状态
## 恢复检查点
<!-- resume:start -->
任务：12-22 U13费用；原28项20完成、8进行中，R3单列。
授权：本地验证、同步自有origin/production，不发布或操作生产。
验证命令：go test -race、go vet、Edge。
验证结果：重试/响应价24场、改价及零发送过。
验证来源：25edc677f后，详DECISIONS；生产.9。
下一步：U13利润预览与桥接；U06回执；R3两窗。
尝试：修复旧结算测试入口、记账异常漏检。
阻塞：回执、付费与上线待接入方或授权。
<!-- resume:end -->
## 目标与入口
[方案](monitor-driven-scheduling-design.md#supply-plan) · [清单](monitor-driven-scheduling-design.md#supply-tasks) · [图册](production-observation-flow.html) · [历史](DECISIONS.md)
固定售价、多源调度、质量与缓存；现金价延期。U01–20见§13.4。
## 任务进度（原28项，子项与R3不另计）
| 任务 | 状态 | 已验证范围 / 剩余验收 |
| --- | --- | --- |
| D1 | done | 配置/倍率口径/共享Key和补丁边界已记录 |
| D2 | in_progress | D2.1–D2.4/共享Key/多出站/区域视频账本已验；unknown待关联 |
| D2.1 | done | 同步新鲜度/峰值域与在线预演同源，30边界/完整回归/CLI已验 |
| D2.2 | done | New API同组/异组/多组、恢复与绑定保存；三轮/六包lint已验 |
| D2.3/D2.4 | done | 线路身份/证据失效、9平台终检、探测同源已验 |
| D3.1 | done | gpt-6.1-sol工具往返/唯一用量已验；非自动监测 |
| D3/D3.2 | in_progress | 线路围栏/v6/资格已验；身份、插件及其他scope待核 |
| D4.1 | done | 双故障/账号消失拒绝、回源与未装门边界回归过 |
| D4.2 | done | 配置故障/空/错组拒绝与恢复；HTTP/WS/免费及双平台已验 |
| M1–M15 | done | 含M2.1–.3与M14回收 |
| D4 | in_progress | 三平台HTTP、OpenAI原生WS Key/渠道已验；其他响应价/WS账号桥接/工具媒体待核 |
| D5 | in_progress | D5.4.6–.13已验；工具往返/供货组/缓存域待验 |
| D5.3.14 | done | 文本/函数独立观测；PG47.158s/双平台/UI已验 |
| D6 | in_progress | 已验Responses/Chat/Messages/Gemini文本HTTP/WS；其他协议/软迁移待验 |
| D6.2.1/.3/.4/.6/.7 | done | HTTP文本接管/Key容量、Messages/Gemini CAS、race/vet已验 |
| D6.2.8 | done | WS接管10项/资格20项、加密历史12项、service/handler vet |
| D6.2.2 | done | 调度/观察/隔离/并发/截断及管理HTTP已验；非席位/UI |
| D6.2.5/E1/E1.1 | done | 同scope供给/跨产品分页/原产品复核；API/PG/Redis/UI过 |
| D7.1 | done | 中性对照状态、中英/UI与公网加载已验；单样本结论保留 |
| D7.2 | done | 同源API/PG、中英总览及故障恢复见DECISIONS |
| D7 | in_progress | U01–05清单、风险、待处理、导航、往返过；组合待验 |
| U06 | partial | 产品/计划/移组/限制/开关/性能/模型损失/单站/同密钥过；独立备用、固定组待证 |
| U07 | partial | 旧移组只读、定时/质量/首次准入、性能与产品过；守护仅提示，防重开待定 |
| U08 | done | 百站/双层分页/导入认领/跨页/报价过 |
| U09 | partial | 登记/并发/重查/撤证及双版互拒过；待U06，混版禁加组 |
| U11 | done | 查漏/空档/判题/移组复测、排队/页内告警、取消与重启本地过 |
| U12 | partial | 17规则同组/归因/恢复过；身份、工具待证 |
| U13 | partial | 超时/响应价实扣与估算过；逐次支出待证 |
| U14 | partial | 缓存/耗时/本人过；工具、共享域与冷热待证 |
| U10/U15–17/U20 | pending | 见§13.4；U20待授权 |
| U18 | partial | 账号双入口/Edge中英三屏键盘过；公网/组合待验 |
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
| D7.4-A2 | in_progress | 固定组选路/组内切号/目录已验。供应商实证与产品消费待验 |
| D7.4-F0 | done | hk2 12/10：.3、6容器健康、HTTP200、来源表=0；详DECISIONS |
| D7.4-F1 | done | 配置线路非独立备用；PG/Redis/HTTP/前端合同已验 |
| D7.4-F2 | done | 三屏/窄屏/撤证恢复及测试/lint/Edge已验，非生产 |
| D7.4-F3 | done | 本地工作台/深链/五视角与合规已验；非生产 |
| L-T1–T3 | done | 线路/overview无迁移；故障/否决/粘性/缓存计费已验；灰度待授权 |
| L-T4–T6 | done | 总览/诊断折叠、三步向导/恢复、术语值(1bad502/9616dc2)；typecheck/36测/lint过；原向导待容器复核 |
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
| D9.2 | done | 503空池/启用关联；线上UI/SSE/终态计时过，不外推会话恢复 |
| D9.3 | done | 生产TCP reset/唯一终态/中英UI/SSE通过；不等于所有旧会话恢复 |
| D9.4 | done | 11427零记账；保留生产正负例，8离线/9工具/Go回归通过 |
| D9.5 | done | Gemini profile/终端入口配置；生产CLI两轮成功；不推广自动检测 |
| D9.6 | done | 双平台/回退及生产UI/SSE/结算见DECISIONS |
| R1/R1.1–R1.7 | done | PR7–14发行/回退/UI/结算已验，证据见DECISIONS |
| R2 | done | PR17已合并；生产.3精确源/镜像/UI/SSE单结算已验 |
| R2.cleanup | done | 12/10远端13.30GB，6容器健康 |
| R3 | in_progress | .9 已上线，原窗4919条缓存5.38s/尝试超10s，滚动1.22s/4.80s（SQL）。两窗需7/7，公网管理流程与来源7桶待核 |

- 唯一 production 树，禁推上游；[使用说明](../smart-ops-sidebar.md)。
## 外部等待与清理
- 12-9 公网200/单结算；余额SQL503+上游错，CPU待云商。
- D2/D4/A2待真实组/模型/Fast、响应价及工具费。运营核准来源，供应商提供可对账记录。
- D9旧长流/520待客户端/Cloudflare请求关联；499与上游reset已分开。
- D3身份/插件待补。已核协议，公网登录流程待验。
- D5/D6待供应商/接入方补可信前缀/缓存共享/存活；净收益实证后验D7/D8。
- Windows符号链接待宿主开放（Linux过）；d93/gemini-codex 421MB待宿主释放，见DECISIONS。
- 凭据待`.codex/secrets/hudy-chatgpt.json`，验证后入group2。
- 历史临时EXE及U09临时目录待宿主清理，详DECISIONS。
