# 项目状态
## 恢复检查点
<!-- resume:start -->
P0/12-9：公网200/单结算；余额SQL503+上游错；steal待云商。
12-15：20/28，生产 .9。原窗 4919 条归账号，全账号尝试超 10s。七段/管理流程/供货组待验。
优先整合 v2.29.5，integration/upstream-stable 基于 dab52f50e，仅集成分支验证。
<!-- resume:end -->
## 目标与入口
倍率内多供应商调度；保护质量/缓存与上游同步。
- [唯一设计与任务定义](monitor-driven-scheduling-design.md)
- [追加式决策与验证历史](DECISIONS.md)
- 原28项20done/8进行中；现金价延期。
## 任务进度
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
| M1/M15 | done | 死码/用量日志70列归一；回归见DECISIONS |
| M2 | done | 历史断言/错误处理/静态修复已验 |
| M2.1 | done | 全仓/race/静态与PR10生产验收见DECISIONS |
| M3 | done | WinSock备用链5轮通过；超时/重置不误判 |
| M4 | done | 三处原子持久化/22项Win修复；双平台已验 |
| M5 | done | 生产依赖及兼容测试边界已验；lint/负例通过 |
| M6/M7/M10/M13 | done | 4个假成功/重复入口删；引用0，回归/vet见DECISIONS |
| M2.2/M2.3 | done | 静态清理归零；WS/线路/双平台/PG/Redis回归过 |
| M8 | done | Key真实分页和用量/成本聚合；race/vet已验 |
| M9 | done | 兑换码状态/类型/面值统计；回归/vet通过 |
| M11 | done | 用户周期用量聚合；校验/缺依赖拒绝及回归/vet通过 |
| M12 | done | 代理/realtime假零值与假成功已删；未支持路由501，回归/vet通过 |
| M14 | done | 旧镜像回收8.04GiB；数据未变，回滚/健康见DECISIONS |
| D4 | in_progress | 三平台HTTP、OpenAI原生WS Key/渠道成本已验；响应价/WS账号桥接/工具媒体待核 |
| D5 | in_progress | D5.4.6–.13已验；工具往返/供货组/缓存域待验 |
| D5.3.14 | done | 文本/函数独立观测；PG47.158s/双平台/UI已验 |
| D6 | in_progress | 已验Responses/Chat/Messages/Gemini文本HTTP/WS；其他协议/软迁移待验 |
| D6.2.1/.3/.4/.6/.7 | done | HTTP文本接管/Key容量、Messages/Gemini CAS、race/vet已验 |
| D6.2.8 | done | WS接管10项/资格20项、加密历史12项、service/handler vet |
| D6.2.2 | done | 调度/观察/隔离/并发/截断及管理HTTP已验；非席位/UI |
| D6.2.5/E1/E1.1 | done | 同scope供给/跨产品分页/原产品复核；API/PG/Redis/UI过 |
| D7.1 | done | 中性对照状态、中英/UI与公网加载已验；单样本结论保留 |
| D7.2 | done | 同源API/PG、中英总览及故障恢复见DECISIONS |
| D7 | in_progress | 资格/auto/供给分页部分已验；DTO隔离过；全scope/启用组合待验 |
| D7.4-A1 | done | 来源登记闭环已验，见设计12.1.11 |
| D7.4-C2.1/C2.2 | done | 五门/工作台.3已上线；scope审核/原子确认双平台已验，非auto |
| D7.4-C2.3/C2.4 | done | scope持久/恢复及只读差量双平台已验；非auto |
| D7.4-C1.1 | done | 原定时v6/预算/私有线路/来源与UI已验，非身份认证 |
| D7.4-C1.2.1–C1.2.11 | in_progress | 文本/倍率/缓存/成本/速度/WS过；函数/工具往返待证 |
| D7.4-C1.3 | done | 九门资格/PG/API/UI与期限恢复已验；非auto |
| D7.4-C2.5 | done | 原子确认/回滚/Redis/HTTP/UI双平台已验；非auto |
| D7.4-C2.6–C2.9 | done | 来源auto、分页、回退；v5期限/队列推进已验 |
| D7.4-E2 | partial | 12-15 04:45 +08 近24h用量1158，3账号/1销售组，上游请求号、供应商站点/组和费用均0 |
| D7.4-A2 | in_progress | 固定组选路/组内切号/目录已验。供应商实证与产品消费待验 |
| D7.4-F0 | done | hk2 12/10：.3、6容器健康、HTTP200、来源表=0；详DECISIONS |
| D7.4-F1 | done | 配置线路非独立备用；PG/Redis/HTTP/前端合同已验 |
| D7.4-F2 | done | 三屏/窄屏/撤证恢复及测试/lint/Edge已验，非生产 |
| D7.4-F3 | done | 本地工作台/深链/五视角与合规已验；非生产 |
| L-T1–T3 | done | 线路/overview无迁移；故障/否决/粘性/缓存计费已验；灰度待授权 |
| L-T4–T6 | done | 总览/诊断折叠、三步向导/恢复、术语值(1bad502/9616dc2)；typecheck/36测/lint过；浏览器复核待容器 |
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
| R2.cleanup | done | 12/10远端可用13.30GB(12.39GiB)，6容器健康；详DECISIONS |
| R3 | in_progress | .9 已上线，原窗缓存5.38s/尝试超时，滚动1.22s/4.80s（SQL）。两窗需7/7，公网管理流程与来源7桶待核 |
| U1–6/U11 | partial | 跟踪6289ae57a，PR16；PG18 .9→547及旧迁移重开过。待应用回退、冲突处理和审核。|
| U7–10 | partial | 自有更新源/并发保护/状态恢复已验。待发行工具、调度计费及其余模块。|
## 工作区与验证约定
- 唯一树 workspaces/ransub2api，production 跟踪自有 origin，禁推上游。
## 父项剩余：映射/成本、全scope、其他协议、联合验收与生产（设计12.1.85）
## 外部等待与清理
- D2/D4/A2待真实组/模型/Fast、响应价及工具费。运营需核准来源，供应商需提供可对账记录。
- D9旧长流/520待客户端/Cloudflare请求关联；499与上游reset已分开。
- D3身份/插件待补。已核协议，公网登录流程待验。线上CPU争用待云商复核。
- D5/D6待供应商/接入方补可信前缀/缓存共享/存活；净收益实证后验D7/D8。
- Windows符号链接待宿主开放；Linux已过。
- d93/gemini-codex 421MB拒删；路径详DECISIONS，宿主释放。
- 凭据待`.codex/secrets/hudy-chatgpt.json`，验证后入group2。
- 历史临时集成EXE待宿主释放，详DECISIONS。
