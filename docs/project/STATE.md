# 项目状态
## 恢复检查点
<!-- resume:start -->
D8.11 local_done/base035d42bfe; Go07097709/UI32509ebb.
Win394+age150/PG12/UI116/Edge64/Linux10/vet/build/lint0 pass.
Docker/WSL restored; no task processes/containers; no CI/PR/prod.
Delivery identity Git HEAD/origin; next D8 scope/fairness.
Supplier and D3.2.12 remain separate; original20done/8open.
<!-- resume:end -->
## 目标与入口
2026-12-02：倍率内多供应商调度，保护质量/缓存及上游同步。
- [唯一设计与任务定义](monitor-driven-scheduling-design.md)
- [追加式决策与验证历史](DECISIONS.md)
- 子项不增加28项；现金价延期。
## 任务进度
| 任务 | 状态 | 已验证范围 / 剩余验收 |
| --- | --- | --- |
| D1 | done | 配置/倍率口径/共享Key和补丁边界已记录 |
| D2 | in_progress | D2.1–D2.4/共享Key/多出站/区域视频账本已验；unknown待关联 |
| D2.1 | done | 同步新鲜度/峰值域与在线预演同源，30边界/完整回归/CLI已验 |
| D2.2 | done | New API同组/异组/多组、恢复与绑定保存；三轮/六包lint已验 |
| D2.3/D2.4 | done | 统一线路身份/证据失效、9平台终检及探测地址同源已验 |
| D3.1 | done | gpt-6.1-sol真实工具两轮/同账号/唯一用量已验；未改自动监测 |
| D3/D3.2 | in_progress | .11–.14线路围栏已验；v6选型/身份/资格/插件待核 |
| D4.1 | done | 双故障/账号消失拒绝、回源与未装门边界，专项和完整回归通过 |
| D4.2 | done | 配置故障/空/错组拒绝与恢复；HTTP/WS/免费及双平台已验 |
| M1 | done | 未引用辅助符号及死计数器已删，unused归零 |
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
| D5 | in_progress | D5.4.6–.9缓存/空闲/历史线路已验；实际组/域/存活待验 |
| D5.3.14 | done | 文本/函数独立观测；PG47.158s/双平台/UI已验 |
| D6 | in_progress | 会话保留/硬准入已验；软迁移待可信前缀、缓存域及净收益证据 |
| D7.1 | done | 中性对照状态、中英/UI与公网加载已验；单样本结论保留 |
| D7.2 | done | 同源API/PG、中英总览及故障恢复见DECISIONS |
| D7 | in_progress | 来源缓存历史联动已验；完整资格/路由/接管待验 |
| D7.4-A1 | done | 来源登记闭环已验，见设计12.1.11 |
| D7.4-C2.1/C2.2 | done | 五门及工作台.3已上线；scope审核/原子确认双平台已验，非auto |
| D7.4-C2.3 | done | scope持久/恢复及双平台已验；非auto |
| D7.4-C2.4 | done | 授权差量/PG/HTTP/UI/双平台已验；非auto |
| D7.4-A2 | in_progress | 组声明/回执/模型读模型已验；业务选组和产品消费待验 |
| D7.4-B2.1 | done | 同scope分项基准/精确对照、原解析/保存/失效及中英UI已验，不授予严格资格 |
| D7.4-B2.2 | done | 四分项/同快照/v5及峰谷/权限/PG/UI已验；不授予准入 |
| D7.4-B2.3 | done | 档位/区间/派生价源、双平台/PG只读恢复/中英UI已验；计费/准入不变 |
| D7.4-B2.4 | done | 全文本费用上限、双模板/CAS/PG/UI已验；不授予准入 |
| D7.4-B2.5/B2.6 | done | Free Fast及全文本售价下界已验，见DECISIONS |
| D7.4-B2.7/B2.8 | done | 请求倍率/用户分项预演、双平台/PG/UI已验；全协议门待接 |
| D7.4-B2.9 | done | HTTP/结算下界/异价隔离、双平台/PG/CAS/UI已验；默认关，父项开放 |
| D7.4-B2.10/B2.11 | done | WS同轮门/账单；HTTP零发送重选；双平台/PG/静态已验 |
| D7.4-B2.12 | done | 三链逐轮模型/文本成本；48变体、双平台/PG/静态/UI已验 |
| D7.4-B2.13/B2.14 | done | 父价/厂商卡/后台/额度/预留/展示；双平台/PG/静态已验 |
| D7.4-B2.15 | done | 函数scope v5/声明v4、HTTP/三WS/PG/UI/双平台已验 |
| D7.4-B2.16 | done | 搜索计量/稀疏终态/PG去重扣费、双平台/静态已验 |
| D7.4-B2.17 | done | 无ID线性计量；基准/18入口/PG/双平台/静态已验 |
| D7.4-B2.18 | done | 声明/缺价分开；35边界/PG/UI与双平台已验 |
| D7.4-B2.19 | done | 位置/补ID去重；26变体/PG三轮/双平台/基准及静态已验 |
| D8.1 | done | SIGTERM后台重启；Linux红→三轮绿/13项与vet/lint；生产同镜像重建已验 |
| D8.2 | done | .1/.2管理并发及旧.9丢配置拒绝已验；84工具回归通过，非完整混版 |
| D8.3 | done | 双版HTTP容量/取消/零计费拒绝/结算与清理见DECISIONS |
| D8.4 | done | .4/.5 CLI双向协议/容量/续接/结算/回退已验 |
| D8.5 | in_progress | .1/.2取消/恢复/未知usage与回退已验；旧.5/.6漏账禁止混流 |
| D8.8/D8.9/D8.10 | done | 计划/FIFO提交围栏及双发48/47门；PG/cron100/UI/Win/Linux/静态已验 |
| D8.11 | done | 同实例扫描/在途/停止恢复；Win/PG/UI/Edge/Linux/完整静态已验 |
| D8 | in_progress | 双版/周期/对称租约与持久完成已验；全预算/多节点/混版待验 |
| D9 | in_progress | .2用量/UI/更新及入口499进度/双ID已验；上游reset分开，520/旧长流待验 |
| D9.2 | done | 503空池/启用时间关联；线上UI/SSE与终态计时通过；不外推所有会话恢复 |
| D9.3 | done | 生产TCP reset/唯一终态/中英UI/SSE通过；不等于所有旧会话恢复 |
| D9.4 | done | 11427零记账；保留生产正负例，8离线/9工具/Go回归通过 |
| D9.5 | done | Gemini profile/终端入口配置；生产CLI两轮成功；不推广自动检测 |
| D9.6 | done | 双平台/回退及生产UI/SSE/结算见DECISIONS |
| R1/R1.1–R1.7 | done | PR7–14发行/回退/UI/唯一结算已验，版本与证据见DECISIONS |
| R2 | done | [PR17](https://github.com/a5116107/ransub2api/pull/17)已合并；.3精确源/镜像/UI/SSE181483唯一结算已验 |
| R2.cleanup | partial | 服务器已清；本地668006730B宿主拒删，路径见DECISIONS |
## 工作区与验证约定
- 唯一H盘工作树；不建副本，origin自有、upstream禁推。
- DECISIONS存证；并发1–2，夹具非生产。
- C盘effb8271非主线；不增实现/台账。
## 下一项：D8全scope/跨通道公平；供应证据及D3.2.12仍开放
## 外部等待与清理
- D2/D4/A2待接入方补选组回执/unknown关联/模型Fast及附加费报价；现金价延期。
- D9旧长流/520待客户端/Cloudflare请求关联；499与上游reset已分开。
- D3待用户选指纹引擎、可信身份基线及插件计量；原工具范围已验。
- D5/D6待供应商/接入方补可信前缀/缓存共享/存活；净收益实证后验D7/D8。
- `backend/tmp/availability-non5xx-regression`旧overlay拒删，根`go test ./...`误编译；正式153包已验。
- Windows符号链接权限待宿主开放；Linux同例已过。
- d93/gemini-codex 421MB拒删；路径详DECISIONS，宿主释放。
- 凭据待`.codex/secrets/hudy-chatgpt.json`，验证后入group2。
- 宿主拒删：`backend/internal/web/dist`、`build/home-experience`29182653B及渲染草稿3507654B；详DECISIONS，用户/宿主释放，不重试。
- 历史temp/空目录及7156B浏览器脚本拒删；见DECISIONS，宿主释放，不重试。
