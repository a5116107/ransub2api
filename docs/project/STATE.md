# 项目状态
## 恢复检查点
<!-- resume:start -->
P0/12-9当前业务实测恢复：公网2次200完整/单结算/同号11，管理API200。
余额SQL超时503/上游错误并存；系统更新降优先级，无重启/计费变更。
宿主CPU steal65%风险待云商；未外推长期稳定。
R3/PR18待审核，生产仍.3；28=20/8。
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
| D4.1 | done | 双故障/账号消失拒绝、回源与未装门边界，专项和完整回归通过 |
| D4.2 | done | 配置故障/空/错组拒绝与恢复；HTTP/WS/免费及双平台已验 |
| M1 | done | 死码/unused已清 |
| M2 | done | 历史断言/错误处理/静态修复已验 |
| M2.1 | done | 全仓/race/静态与PR10生产验收见DECISIONS |
| M3 | done | WinSock持久故障识别与5轮真实备用链通过，超时/重置不误判 |
| M4 | done | 三处原子持久化/22项Win修复；双平台已验 |
| M5 | done | 生产依赖及兼容测试边界已验；lint/负例通过 |
| M6/M7/M10/M13 | done | 四个无调用假成功/重复入口已删；引用0、回归/vet见DECISIONS |
| M2.2/M2.3 | done | 原378条/160包静态归零；WS/线路/双平台/PG/Redis及夹具边界已验 |
| M8 | done | Key真实分页和用量/成本聚合；race/vet已验 |
| M9 | done | 兑换码状态/类型/面值统计；回归/vet通过 |
| M11 | done | 用户周期用量聚合；校验/缺依赖拒绝及回归/vet通过 |
| M12 | done | 代理/realtime假零值与假成功已删；未支持路由501，回归/vet通过 |
| M14 | done | 9旧镜像回收+8.04GiB；.7/.6/容器/回滚/数据不变，健康200 |
| D4 | in_progress | 文本/客户端函数HTTP/WS及父价已验；收费工具/媒体/映射待核 |
| D5 | in_progress | D5.4.6–.13缓存/WS/函数定义已验；工具往返/实际组/域/存活待验 |
| D5.3.14 | done | 文本/函数独立观测；PG47.158s/双平台/UI已验 |
| D6 | in_progress | Responses/Chat/Messages/Gemini文本HTTP接管已验；WS等其余协议/可证软迁移待验 |
| D6.2.1/.3/.4/.6/.7 | done | 文本接管/Key容量、Messages/Gemini HTTP/CAS、race/vet/默认编译已验；未发布 |
| D6.2.2 | done | 后端原生顺序/观察角色、重算隔离/并发/截断与管理HTTP已验；非持续席位/前端界面 |
| D6.2.5/E1/E1.1 | done | 同scope供给/跨产品分页归并、原产品复核及UI/API/PG/Redis已验；非生产 |
| D7.1 | done | 中性对照状态、中英/UI与公网加载已验；单样本结论保留 |
| D7.2 | done | 同源API/PG、中英总览及故障恢复见DECISIONS |
| D7 | in_progress | 资格/auto/供给/跨产品分页问题已验；全scope/三步启用及组合待验 |
| D7.4-A1 | done | 来源登记闭环已验，见设计12.1.11 |
| D7.4-C2.1/C2.2 | done | 五门及工作台.3已上线；scope审核/原子确认双平台已验，非auto |
| D7.4-C2.3/C2.4 | done | scope持久/恢复及只读差量双平台已验；非auto |
| D7.4-C1.1 | done | 原定时v6/预算/私有线路/来源与UI已验，非身份认证 |
| D7.4-C1.2.1–C1.2.11 | done | 行为/倍率/缓存/成本、三速度及WS指纹/缓存已验；函数待核 |
| D7.4-C1.3 | done | 九门资格/PG/API/UI与期限恢复已验；非auto |
| D7.4-C2.5 | done | 原子确认/回滚/Redis/HTTP/UI双平台已验；非auto |
| D7.4-C2.6–C2.9 | done | 精确/来源auto、按模型保留、1000上限/分页、双产品及PG/API/回退已验；未发布 |
| D7.4-A2 | in_progress | 组声明/回执/模型读模型已验；业务选组和产品消费待验 |
| D7.4-F0 | blocked | 待只读通道；例为示意 |
| D7.4-F1 | done | 配置线路非独立备用；PG/Redis/HTTP/前端合同已验 |
| D7.4-F2 | done | 三屏/窄屏/撤证恢复及测试/lint/Edge已验，非生产 |
| D7.4-F3 | in_progress | F3.1/F3.2代码已验；真实登录中英/窄屏/键盘/失败待R3 |
| L-T1–T3 | done | 线路/五状态overview无迁移；调度故障/否决/粘性/缓存计费已验；灰度部署待授权 |
| L-T4 | partial | 总览抽屉已交；lint浏览器待 |
| L-T5 | partial | 表单合并/拆分及来源登记3步向导(目录选组/入组回读/混合风险确认)已验:spec54/全量8925/tsc/lint；浏览器走通至可售待 |
| D7.4-B2.1–B2.6 | done | 分项/峰谷/费用上限/Free Fast/售价下界及PG/UI已验；不独立授予准入，详DECISIONS |
| D7.4-B2.7–B2.19 | done | HTTP/WS分项/售价/工具计费边界已验；映射/附加费开放 |
| D8.1 | done | SIGTERM后台重启；Linux红→三轮绿/13项与vet/lint；生产同镜像重建已验 |
| D8.2 | done | .1/.2管理并发及旧.9丢配置拒绝已验；84工具回归通过，非完整混版 |
| D8.3 | done | 双版HTTP容量/取消/零计费拒绝/结算与清理见DECISIONS |
| D8.4 | done | .4/.5 CLI双向协议/容量/续接/结算/回退已验 |
| D8.5 | in_progress | .1/.2取消/恢复/未知usage与回退已验；旧.5/.6漏账禁止混流 |
| D8.8–D8.11 | done | 领取/FIFO围栏、双发覆盖及用量运行观察；PG/UI/双平台/静态已验 |
| D8.12–D8.33 | done | 容量/scope/排队、CN增长及官方额度归属；双平台/PG/静态0 |
| D8 | in_progress | 双版/周期/对称租约与持久完成已验；全预算/多节点/混版待验 |
| D9 | in_progress | .2用量/UI/更新及入口499进度/双ID已验；上游reset分开，520/旧长流待验 |
| D9.2 | done | 503空池/启用时间关联；线上UI/SSE与终态计时通过；不外推所有会话恢复 |
| D9.3 | done | 生产TCP reset/唯一终态/中英UI/SSE通过；不等于所有旧会话恢复 |
| D9.4 | done | 11427零记账；保留生产正负例，8离线/9工具/Go回归通过 |
| D9.5 | done | Gemini profile/终端入口配置；生产CLI两轮成功；不推广自动检测 |
| D9.6 | done | 双平台/回退及生产UI/SSE/结算见DECISIONS |
| R1/R1.1–R1.7 | done | PR7–14发行/回退/UI/唯一结算已验，版本与证据见DECISIONS |
| R2 | done | [PR17](https://github.com/a5116107/ransub2api/pull/17)已合并；.3精确源/镜像/UI/SSE181483唯一结算已验 |
| R2.cleanup | partial | 12/9远端增1.25GB，容器健康；历史H盘拒删待释放；详DECISIONS |
| R3 | in_progress | 候选四阶段/回退已验；待18179本人确认及PR18维护者合并，再发行部署 |
## 工作区与验证约定
- 单H树；origin自有、upstream禁推；C盘非主线，DECISIONS存证，夹具非生产。
## 父项剩余：映射/成本、全scope、其他协议、三步启用/组合（设计12.1.85）
## 外部等待与清理
- D2/D4/A2待接入方补选组回执/unknown关联及真实模型/Fast/附加费报价。
- D9旧长流/520待客户端/Cloudflare请求关联；499与上游reset已分开。
- D3独立身份/插件计量待补，非全局阻塞。
- D5/D6待供应商/接入方补可信前缀/缓存共享/存活；净收益实证后验D7/D8。
- `backend/tmp/availability-non5xx-regression`拒删，根`go test ./...`误编译。
- Windows符号链接待宿主开放；Linux已过。
- d93/gemini-codex 421MB拒删；路径详DECISIONS，宿主释放。
- 凭据待`.codex/secrets/hudy-chatgpt.json`，验证后入group2。
- 宿主拒删旧dist/构建/草稿/temp/脚本/C2.6/7日志/C1.2.10图；详DECISIONS，不重试。
- handler真实Redis测试需≥6，本机3.0.504，HEAD同败，待宿主升级。
