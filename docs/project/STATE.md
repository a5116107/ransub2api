# 项目状态
## 恢复检查点
<!-- resume:start -->
D7.4-B2.16/M2.3 done | Goade879bf; single H worktree, local only.
Hosted search: client-free, aliases/sparse streams deduped; old helpers removed.
Win/PG/Linux/default/vet/build pass; lint160=0; all fixture cleanup passed.
Original28/20/8; no CI/push/PR/deploy; prior evidence in DECISIONS.
<!-- resume:end -->
## 目标与入口
更新：2026-12-02。倍率内多供应商调度，保护质量与缓存，便于同步上游。
- [唯一设计与任务定义](monitor-driven-scheduling-design.md)
- [追加式决策与验证历史](DECISIONS.md)
- 子项不增加原28项；现金价延期。

## 任务进度

| 任务 | 状态 | 已验证范围 / 剩余验收 |
| --- | --- | --- |
| D1 | done | 配置/倍率口径/共享Key和补丁边界已记录 |
| D2 | in_progress | D2.1–D2.4、共享Key/多出站/区域额度与视频账本已验；unknown待请求关联契约 |
| D2.1 | done | 同步新鲜度/峰值域与在线预演同源，30边界/完整回归/CLI已验 |
| D2.2 | done | New API声明组与唯一路由同组；异组/多组拒绝及恢复、绑定保存、三轮和六包lint通过 |
| D2.3 | done | 统一线路身份/旧证据失效及9平台实际发送前终检已验 |
| D2.4 | done | 探测/New API生效地址一致；6红及修复/三轮见DECISIONS |
| D3.1 | done | gpt-6.1-sol真实工具两轮/同账号/唯一用量已验；未改自动监测 |
| D3.2 | done | 工具/预算/历史线路与可选时效UI/PG已验；默认历史，不启用或授予资格 |
| D3 | in_progress | 原准入/工具、来源监测关联/原因/恢复已验；其他能力/插件计量待核 |
| D4.1 | done | 双故障/账号消失拒绝、回源与未装门边界，专项和完整回归通过 |
| D4.2 | done | 配置失败/空/错组拒绝及恢复；HTTP/WS/免费、默认标签/静态/Linux通过 |
| M1 | done | 未引用辅助符号及死计数器已删，unused归零 |
| M2 | done | 历史断言/错误处理/静态修复已验 |
| M2.1 | done | 全仓/race/静态与PR10生产验收见DECISIONS |
| M3 | done | WinSock持久故障识别与5轮真实备用链通过，超时/重置不误判 |
| M4 | done | 三处原子持久化收敛、22项Win修复；双平台/静态通过 |
| M5 | done | 生产依赖边界保留，兼容测试例外明确；lint及生产负向检查通过 |
| M6/M7/M10/M13 | done | 四个无调用假成功/重复入口已删；引用0、回归/vet见DECISIONS |
| M2.2 | done | 原规则378→0；WS/线路、PG288根例分批/双平台已验 |
| M2.3 | done | 全160包lint归零；重复测试/旧夹具竞态与真实PG/Redis恢复已验 |
| M8 | done | Key真实分页和用量/成本聚合；race/vet已验 |
| M9 | done | 兑换码状态/类型/面值统计；回归/vet通过 |
| M11 | done | 用户周期用量聚合；校验/缺依赖拒绝及回归/vet通过 |
| M12 | done | 代理/realtime假零值与假成功已删；未支持路由501，回归/vet通过 |
| M14 | done | 9旧镜像回收+8.04GiB；.7/.6/容器/回滚/数据不变，健康200 |
| D4 | in_progress | 文本/客户端函数HTTP/WS及父价已验；收费工具/媒体/映射待核 |
| D5 | in_progress | D5.3.14文本/函数观测及原统计已验；实际组、缓存域与估计待证据 |
| D5.3.14 | done | 文本/函数独立观测；最终PG47.158s/双平台/原UI已验 |
| D6 | in_progress | 会话保留/硬准入已验；软迁移待可信前缀、缓存域及净收益证据 |
| D7.1 | done | 中性对照状态、中英/UI与公网加载已验；单样本结论保留 |
| D7.2 | done | 同源API/PG、中英总览及故障恢复见DECISIONS |
| D7 | in_progress | 来源/报价/监测/工具时效与请求面板已验；完整资格/路由/接管待验 |
| D7.4-A1 | done | 来源登记闭环已验，见设计12.1.11 |
| D7.4-A2 | in_progress | 组声明/报价回执/模型档读模型已验；业务选组及产品消费待验 |
| D7.4-B2.1 | done | 同scope分项基准/精确对照、原解析/保存/失效及中英UI已验，不授予严格资格 |
| D7.4-B2.2 | done | 四分项/同快照/v5及峰谷/权限/PG/UI已验；不授予准入 |
| D7.4-B2.3 | done | 档位/区间/派生价源、双平台/PG只读恢复/中英UI已验；计费/准入不变 |
| D7.4-B2.4 | done | 全文本费用上限、双模板/CAS/PG/UI已验；不授予准入 |
| D7.4-B2.5/B2.6 | done | Free Fast及全文本售价下界已验，详DECISIONS |
| D7.4-B2.7/B2.8 | done | 请求倍率/用户分项预演、双平台/PG/UI已验；全协议门待接 |
| D7.4-B2.9 | done | HTTP/结算下界/异价隔离、双平台/PG/CAS/UI已验；默认关，父项开放 |
| D7.4-B2.10/B2.11 | done | WS同轮门/账单；HTTP零发送重选；双平台/PG/静态已验 |
| D7.4-B2.12 | done | 三链逐轮模型/文本成本；48变体、双平台/PG/静态/UI已验 |
| D7.4-B2.13/B2.14 | done | 父价/厂商卡/后台/额度/预留/展示；双平台/PG/静态已验 |
| D7.4-B2.15 | done | 函数scope v5/声明v4、HTTP/三WS/PG/UI与双平台已验 |
| D7.4-B2.16 | done | 搜索计量隔离/稀疏终态/实际PG去重扣费、双平台/静态已验 |
| D8.1 | done | SIGTERM后台重启；Linux红→三轮绿/13项与vet/lint；生产同镜像重建已验 |
| D8.2 | done | .1/.2管理并发及旧.9丢配置拒绝已验；84工具回归通过，非完整混版 |
| D8.3 | done | 双版HTTP容量/取消/零计费拒绝/结算与清理见DECISIONS |
| D8.4 | done | .4/.5 CLI双向协议/容量/续接/结算/回退已验 |
| D8.5 | in_progress | .1/.2取消/恢复/未知usage与回退已验；旧.5/.6漏账禁止混流 |
| D8 | in_progress | 双版容量/取消及周期时效预演已验；完整预算/旧版/区域/后台混版待验 |
| D9 | in_progress | .2用量/UI/更新及入口499进度/双ID已验；上游reset分开，520/旧长流待验 |
| D9.2 | done | 503空池/启用时间关联；线上UI/SSE与终态计时通过；不外推所有会话恢复 |
| D9.3 | done | 生产TCP reset/唯一终态/中英UI/SSE通过；不等于所有旧会话恢复 |
| D9.4 | done | 11427零记账；保留生产正负例，8离线/9工具/Go回归通过 |
| D9.5 | done | Gemini profile/终端入口配置；生产CLI两轮成功；不推广自动检测 |
| D9.6 | done | 双平台/回退及生产UI/SSE/结算见DECISIONS |
| R1 | done | 2.25.5-ransub.2/86a1db655上线，程序/镜像/UI/SSE145188唯一结算一致，开发线保留 |
| R1.1–R1.7 | done | PR7–14发行/迁移回退/UI/唯一结算；版本见DECISIONS |

## 工作区与验证约定
- 唯一H盘工作树；不建副本，origin自有、upstream禁推。
- DECISIONS存证；并发1–2，夹具非生产。
- C盘effb8271非主线；不增实现/台账。

## 下一项工作
收费工具/媒体同范围合同→C2资格/成员；真实组/缓存域待接入方证据。

## 外部等待与清理

- D2/D4/A2待接入方补选组回执/unknown关联/模型Fast报价；现金价延期。
- D9旧长流/520待客户端/Cloudflare请求关联；499与上游reset已分开。
- D3待生产期限/其他能力/插件计量；原工具范围/来源/可选时效已验。
- D5/D6待供应商/接入方补可信前缀/缓存共享/存活；净收益实证后验D7/D8。
- `backend/tmp/availability-non5xx-regression`旧overlay拒删，根`go test ./...`误编译；正式153包已验。
- Windows完整repository缺符号链接权限；Linux同例已过，待宿主开放权限，不改skip。
- d93/gemini-codex 421MB拒删产物待宿主释放，完整路径见DECISIONS，不绕行。
- 新凭据待本机`.codex/secrets/hudy-chatgpt.json`，此前不存在；验过再入group2。
- 宿主拒删：`backend/internal/web/dist`、`build/home-experience`29182653B及渲染草稿3507654B；详DECISIONS，用户/宿主释放，不重试。
- 拒删：`H:/Root/DevCache/tmp/sub2api-tool-monitor`旧52文件/9415331B无活进程，待宿主/用户清理。
- 拒删：`H:/Root/DevCache/tmp/sub2api-d7.4-source-map/dist`，266文件/9731109B；预览已停，待宿主/用户手动回收。
