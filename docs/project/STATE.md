# 项目状态
## 恢复检查点
<!-- resume:start -->
P0/12-9：公网200/单结算；余额SQL503+上游错；steal待云商。
F0/12-12：生产health/login 200；SSH/版本/DB未核。
12-13：20/28；E2路由权限测试1.447s/7665f274已推；PR18 OPEN draft/无审查或CI；health/login=200(0.484/0.377s)，hk2直连/SOCKS失败，版本/DB未核。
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
| M1/M15 | done | 死码清理；用量日志8份70列清单归一，聚焦回归通过 |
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
| D4 | in_progress | 文本/映射成本已验；账号/响应/WS/工具/媒体待核 |
| D5 | in_progress | D5.4.6–.13已验；工具往返/供货组/缓存域待验 |
| D5.3.14 | done | 文本/函数独立观测；PG47.158s/双平台/UI已验 |
| D6 | in_progress | 已验Responses/Chat/Messages/Gemini文本HTTP/WS；其他协议/软迁移待验 |
| D6.2.1/.3/.4/.6/.7 | done | HTTP文本接管/Key容量、Messages/Gemini CAS、race/vet已验；未发布 |
| D6.2.8 | done | WS接管10项/资格20项、加密历史12项、service/handler vet；未发布 |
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
| D7.4-E2 | partial | 生产23,528/8账号已关联；本地组≠供应组；上次SQL缺409/来源记录；HTTP双态与管理员/401/403路由过，hk2当前超时 |
| D7.4-A2 | in_progress | 固定组选路/组内切号/目录已验。供应商实证与产品消费待验 |
| D7.4-F0 | done | hk2 12/10：.3、6容器健康、HTTP200、来源表=0；详DECISIONS |
| D7.4-F1 | done | 配置线路非独立备用；PG/Redis/HTTP/前端合同已验 |
| D7.4-F2 | done | 三屏/窄屏/撤证恢复及测试/lint/Edge已验，非生产 |
| D7.4-F3 | done | 5179管理员工作台/深链/五视角及当前承诺版本记录已验 |
| L-T1–T3 | done | 线路/overview无迁移；故障/否决/粘性/缓存计费已验；灰度待授权 |
| L-T4 | done | 本地总览/只读复核及诊断折叠已验；4测/lint/typecheck过 |
| L-T5 | done | 三步、满额/撤回、自动确认与手动恢复已验 |
| D7.4-B2.1–B2.6 | done | 分项/峰谷/费用上限、Free Fast及售价下界PG/UI已验；不独立授准入 |
| D7.4-B2.7–B2.19 | done | HTTP/WS及精确渠道映射文本成本已验；账号/响应/WS映射、工具附加费开放 |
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
| R3 | in_progress | 生产入口有响应；PR18 OPEN draft/无审核；待维护者审后重建/发布；.4回退已演练 |
## 工作区与验证约定
- 单H树；origin自有、upstream禁推；C盘非主线，DECISIONS存证，夹具非生产。
## 父项剩余：映射/成本、全scope、其他协议、联合验收与生产（设计12.1.85）
## 外部等待与清理
- D2/D4/A2待上游组/模型/Fast/附加费；生产来源组空（上次SQL核验）。
- D9旧长流/520待客户端/Cloudflare请求关联；499与上游reset已分开。
- D3身份/插件计量待补；PR18待审核；hk2直连/SOCKS不可用，恢复SSH或登记已确认跳板后只读版本/DB。
- D5/D6待供应商/接入方补可信前缀/缓存共享/存活；净收益实证后验D7/D8。
- `backend/tmp/availability-non5xx-regression`拒删，根`go test ./...`误编译。
- Windows符号链接待宿主开放；Linux已过。
- d93/gemini-codex 421MB拒删；路径详DECISIONS，宿主释放。
- 凭据待`.codex/secrets/hudy-chatgpt.json`，验证后入group2。
- 本轮Testcontainers残留容器/匿名卷已清；`frontend/tmp/e2-user-usage`(3543726B)及Temp集成EXE仍待宿主释放，详DECISIONS。
