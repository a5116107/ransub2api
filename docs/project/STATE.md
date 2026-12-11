# 项目状态
## 恢复检查点
<!-- resume:start -->
P0/12-9公网两轮200/单结算；余额SQL超时503与上游错并存；steal65%待云商。
F0/12-10 hk2只读：.3/6健康/HTTP200；源0；账号14活4错/组3。
F3/12-10 本地管理台/合规/诊断交互已验；6f镜像健康/API200。
R3/12-11 PR18仍OPEN草稿；生产.3；E2 usage账号ID/错误详情隔离已验；28=20/8。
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
| D2.3/D2.4 | done | 统一线路身份/证据失效、9平台终检及探测地址同源已验 |
| D3.1 | done | gpt-6.1-sol真实工具两轮/同账号/唯一用量已验；未改自动监测 |
| D3/D3.2 | in_progress | 线路围栏/v6/资格已验；身份、插件及其他scope待核 |
| D4.1 | done | 双故障/账号消失拒绝、回源与未装门边界回归过 |
| D4.2 | done | 配置故障/空/错组拒绝与恢复；HTTP/WS/免费及双平台已验 |
| M1 | done | 死码/unused已清 |
| M2 | done | 历史断言/错误处理/静态修复已验 |
| M2.1 | done | 全仓/race/静态与PR10生产验收见DECISIONS |
| M3 | done | WinSock持久故障识别与5轮真实备用链通过，超时/重置不误判 |
| M4 | done | 三处原子持久化/22项Win修复；双平台已验 |
| M5 | done | 生产依赖及兼容测试边界已验；lint/负例通过 |
| M6/M7/M10/M13 | done | 4个假成功/重复入口删；引用0，回归/vet见DECISIONS |
| M2.2/M2.3 | done | 原378条/160包静态归零；WS/线路/双平台/PG/Redis及夹具边界已验 |
| M8 | done | Key真实分页和用量/成本聚合；race/vet已验 |
| M9 | done | 兑换码状态/类型/面值统计；回归/vet通过 |
| M11 | done | 用户周期用量聚合；校验/缺依赖拒绝及回归/vet通过 |
| M12 | done | 代理/realtime假零值与假成功已删；未支持路由501，回归/vet通过 |
| M14 | done | 9旧镜像回收+8.04GiB；.7/.6/容器/回滚/数据不变，健康200 |
| D4 | in_progress | 文本/函数HTTP/WS父价已验；工具/媒体/映射待核 |
| D5 | in_progress | D5.4.6–.13缓存/WS/函数定义已验；工具往返/实际组/域/存活待验 |
| D5.3.14 | done | 文本/函数独立观测；PG47.158s/双平台/UI已验 |
| D6 | in_progress | 已验Responses/Chat/Messages/Gemini文本HTTP/WS；其他协议/软迁移待验 |
| D6.2.1/.3/.4/.6/.7 | done | HTTP文本接管/Key容量、Messages/Gemini CAS、race/vet已验；未发布 |
| D6.2.8 | done | WS接管10项/资格20项、加密历史12项、service/handler vet；未发布 |
| D6.2.2 | done | 调度/观察/隔离/并发/截断及管理HTTP已验；非席位/UI |
| D6.2.5/E1/E1.1 | done | 同scope供给/跨产品分页/原产品复核及UI/API/PG/Redis已验；非生产 |
| D7.1 | done | 中性对照状态、中英/UI与公网加载已验；单样本结论保留 |
| D7.2 | done | 同源API/PG、中英总览及故障恢复见DECISIONS |
| D7 | in_progress | 资格/auto/供给/分页已验部分场景；DTO隔离回归过；全scope/启用组合待验 |
| D7.4-A1 | done | 来源登记闭环已验，见设计12.1.11 |
| D7.4-C2.1/C2.2 | done | 五门/工作台.3已上线；scope审核/原子确认双平台已验，非auto |
| D7.4-C2.3/C2.4 | done | scope持久/恢复及只读差量双平台已验；非auto |
| D7.4-C1.1 | done | 原定时v6/预算/私有线路/来源与UI已验，非身份认证 |
| D7.4-C1.2.1–C1.2.11 | done | 行为/倍率/缓存/成本、速度及WS指纹已验；函数待核 |
| D7.4-C1.3 | done | 九门资格/PG/API/UI与期限恢复已验；非auto |
| D7.4-C2.5 | done | 原子确认/回滚/Redis/HTTP/UI双平台已验；非auto |
| D7.4-C2.6–C2.9 | done | 来源auto/按模型保留、上限分页、双产品PG/API/回退已验 |
| D7.4-E2 | partial | usage账号ID/用户错误详情隔离已验；供应usage面板与三步流程待验 |
| D7.4-A2 | in_progress | 组声明/回执/模型读模型已验；业务选组和产品消费待验 |
| D7.4-F0 | done | hk2 12/10：.3、6容器健康、HTTP200、来源表=0；详DECISIONS |
| D7.4-F1 | done | 配置线路非独立备用；PG/Redis/HTTP/前端合同已验 |
| D7.4-F2 | done | 三屏/窄屏/撤证恢复及测试/lint/Edge已验，非生产 |
| D7.4-F3 | done | 5179管理员工作台/深链/五视角及当前承诺版本记录已验 |
| L-T1–T3 | done | 线路/overview无迁移；故障/否决/粘性/缓存计费已验；灰度待授权 |
| L-T4 | done | 本地总览/只读复核及诊断折叠已验；4测/lint/typecheck过 |
| L-T5 | partial | 来源登记三步向导已验；浏览器走到可售待验，详DECISIONS |
| D7.4-B2.1–B2.6 | done | 分项/峰谷/费用上限、Free Fast及售价下界PG/UI已验；不独立授准入 |
| D7.4-B2.7–B2.19 | done | HTTP/WS分项/售价/工具计费边界已验；映射/附加费开放 |
| D8.1 | done | SIGTERM后台重启；Linux红→绿/13项/vet/lint及生产镜像重建过 |
| D8.2 | done | .1/.2管理并发及旧.9丢配置拒绝已验；84工具回归通过，非完整混版 |
| D8.3 | done | 双版HTTP容量/取消/零计费拒绝/结算与清理见DECISIONS |
| D8.4 | done | .4/.5 CLI双向协议/容量/续接/结算/回退已验 |
| D8.5 | in_progress | .1/.2取消/恢复/未知usage与回退已验；旧.5/.6漏账禁止混流 |
| D8.8–D8.11 | done | FIFO围栏/双发覆盖/用量观察；PG/UI/双平台/静态已验 |
| D8.12–D8.33 | done | 容量/scope/排队/CN增长/官方额度；双平台/PG/静态过 |
| D8 | in_progress | 双版/周期/对称租约与持久完成已验；全预算/多节点/混版待验 |
| D9 | in_progress | .2用量/UI及499归因已验；520/旧长流待证 |
| D9.2 | done | 503空池/启用关联；线上UI/SSE/终态计时过，不外推会话恢复 |
| D9.3 | done | 生产TCP reset/唯一终态/中英UI/SSE通过；不等于所有旧会话恢复 |
| D9.4 | done | 11427零记账；保留生产正负例，8离线/9工具/Go回归通过 |
| D9.5 | done | Gemini profile/终端入口配置；生产CLI两轮成功；不推广自动检测 |
| D9.6 | done | 双平台/回退及生产UI/SSE/结算见DECISIONS |
| R1/R1.1–R1.7 | done | PR7–14发行/回退/UI/结算已验，证据见DECISIONS |
| R2 | done | PR17已合并；生产.3精确源/镜像/UI/SSE单结算已验 |
| R2.cleanup | done | 12/10远端可用13.30GB(12.39GiB)，6容器健康；详DECISIONS |
| R3 | in_progress | 候选/回退已验；待PR18维护者审核合并后发行 |
## 工作区与验证约定
- 单H树；origin自有、upstream禁推；C盘非主线，DECISIONS存证，夹具非生产。
## 父项剩余：映射/成本、全scope、其他协议、三步启用/组合（设计12.1.85）
## 外部等待与清理
- D2/D4/A2待上游补组选组、模型/Fast/附加费证据；生产来源未登记。
- D9旧长流/520待客户端/Cloudflare请求关联；499与上游reset已分开。
- D3身份/插件计量待补；PR18仍待维护者审核，生产保持`.3`。
- D5/D6待供应商/接入方补可信前缀/缓存共享/存活；净收益实证后验D7/D8。
- `backend/tmp/availability-non5xx-regression`拒删，根`go test ./...`误编译。
- Windows符号链接待宿主开放；Linux已过。
- d93/gemini-codex 421MB拒删；路径详DECISIONS，宿主释放。
- 凭据待`.codex/secrets/hudy-chatgpt.json`，验证后入group2。
- 宿主拒删旧dist/build/temp/脚本/日志/C2.6/7/C1.2.10及image-context(176980156B)；详DECISIONS，不重试。
- D6.2.8隔离Redis 5.0.14.1 handler回归通过；系统默认3.0.504不适配该夹具。
