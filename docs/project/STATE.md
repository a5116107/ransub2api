# 项目状态

## 恢复检查点

<!-- resume:start -->
C1-source-traffic | H:/Root/jiaoben/01_AI接口与网关/sub2api | feat/automated-upstream-supply base=4435fd724.
Verified12.1.23: PG/race37.443s+HTTP15.965s; Linux0.050s; UI150/type/lint0; browser224/8hash matched.
Native metadata/CTE reused; v3 fixture repaired. Next: B2 price-contract and C2 qualification dependencies.
28/20/8; local commit only, no CI/push/PR/deploy. Real-group/cache-domain/full qualification remain open.
<!-- resume:end -->

## 目标与入口

更新日期：2026-11-29。倍率范围内多供应商自动调度，保护质量、完整响应体验与会话缓存，便于同步原仓库。
- [唯一设计与任务定义](monitor-driven-scheduling-design.md)
- [追加式决策与验证历史](DECISIONS.md)
- 原28项：20done/8partial，不重复累计子项。工具时效及周期预演本地已验；仅本地提交，现金价延期。

## 任务进度

| 任务 | 状态 | 已验证范围 / 剩余验收 |
| --- | --- | --- |
| D1 | done | 原配置、倍率口径、共享Key缺口和补丁边界已记录 |
| D2 | in_progress | D2.1–D2.4、共享Key/多出站/区域额度与视频账本已验；unknown待请求关联契约 |
| D2.1 | done | 同步新鲜度/峰值域与在线预演同源，30边界/完整回归/CLI已验 |
| D2.2 | done | New API声明组与唯一完整路由同组；异组/多组拒绝和恢复、绑定保存、三轮回归及六包lint通过 |
| D2.3 | done | 统一线路身份/旧证据失效及9平台实际发送前终检已验 |
| D2.4 | done | 探测与New API授权/列表/绑定/事务使用生效地址；旧源码6例失败、修复四包三轮通过 |
| D3.1 | done | gpt-6.1-sol真实工具两轮/同账号/每轮唯一用量已验；未改自动监测规则，文本不证明工具能力 |
| D3.2 | done | 工具/预算/历史线路与可选时效UI/PG已验；默认历史，不启用或授予资格 |
| D3 | in_progress | 原准入/工具、来源监测关联/原因/恢复已验；其他能力/插件计量待核 |
| D4.1 | done | 双故障/账号消失拒绝、回源与未装门边界，专项和完整回归通过 |
| D4.2 | done | 配置失败/空对象/错组拒绝，HTTP/WS/免费及恢复；原断言、默认标签、vet及Linux完整通过 |
| M1 | done | 未引用辅助符号及死计数器已删，unused归零 |
| M2 | done | 历史断言/错误处理/静态诊断已修，原回归及lint通过 |
| M2.1 | done | 7368pass/2原skip；race/静态、PR10/.4生产/UI/结算已验 |
| M3 | done | WinSock持久故障识别与5轮真实备用链通过，超时/重置不误判 |
| M4 | done | 三处私有原子持久化收敛；22项Windows失败修复，双平台回归/vet/lint通过 |
| M5 | done | 生产依赖边界保留，兼容测试例外明确；lint及生产负向检查通过 |
| M6 | done | ProxyService.TestConnection假成功已删；引用0，编译/vet通过 |
| M7 | done | AccountService.TestCredentials假成功已删；引用0，编译/vet通过 |
| M8 | done | 分组Key分页与历史用量/成本统计；handler race/vet通过 |
| M9 | done | 兑换码状态/类型/面值统计；回归/vet通过 |
| M10 | done | RefreshAccountCredentials假成功已删；引用0/回归/vet通过 |
| M11 | done | 用户周期用量聚合；校验/缺依赖拒绝及回归/vet通过 |
| M12 | done | 代理/realtime假零值与假成功已删；未支持路由501，回归/vet通过 |
| M13 | done | 重复GroupService.GetStats已删；引用0，race/vet通过 |
| M14 | done | 9旧镜像回收+8.04GiB；.7/.6/容器/回滚/数据不变，健康200 |
| D4 | in_progress | 原倍率门/终检及分项目录价测算已验；严格分项合同/准入待核 |
| D5 | in_progress | 来源同Key/线路/模型的缓存、等待与真实尝试关联已验；实际组、缓存域与估计待证据 |
| D6 | in_progress | 会话保留/硬准入已验；软迁移待可信前缀、缓存域及净收益证据 |
| D7.1 | done | 中性对照状态、中英/UI与公网加载已验；单样本结论保留 |
| D7.2 | done | .2同源API/PG、中英双宽总览交互/沙箱/失败恢复已验，详见DECISIONS |
| D7 | in_progress | 来源/报价/监测/工具时效与近期请求面板已验；完整资格/路由/接管待验 |
| D7.4-A1 | done | 来源身份/登记闭环已验，见设计12.1.11 |
| D7.4-A2 | in_progress | 组声明/报价回执/模型档读模型已验；业务选组及产品消费待验 |
| D8.1 | done | SIGTERM后台重启；Linux红→三轮绿/13项与vet/lint；生产同镜像重建已验 |
| D8.2 | done | .1/.2管理并发及旧.9丢配置拒绝已验；84工具回归通过，非完整混版 |
| D8.3 | done | 双版HTTP容量/取消排空/拒绝零计费/唯一结算与清理已验，详见DECISIONS |
| D8.4 | done | .4/.5 CLI双向WS/HTTP容量、续接/拒绝/唯一结算和回退已验 |
| D8.5 | in_progress | .1/.2取消/恢复/未知usage与回退已验；旧.5/.6漏账禁止混流 |
| D8 | in_progress | 双版容量/取消及周期时效预演已验；完整预算/旧版/区域/后台混版待验 |
| D9 | in_progress | .2用量/UI/更新及入口499进度/双ID已验；上游reset分开，520/旧长流待验 |
| D9.2 | done | 503空池/启用时间关联；线上UI/SSE与终态计时通过；不外推所有会话恢复 |
| D9.3 | done | 生产TCP reset/唯一终态/中英UI/SSE通过；不等于所有旧会话恢复 |
| D9.4 | done | 11427零记账；保留生产正负例，8离线/9工具/Go回归通过 |
| D9.5 | done | Gemini profile/终端入口配置；生产CLI两轮成功；不推广自动检测 |
| D9.6 | done | Win/Linux HTTP1/2及race/vet/lint；副本/回退/生产UI、SSE双ID与唯一结算通过 |
| R1 | done | 2.25.5-ransub.2/86a1db655上线，程序/镜像/UI/SSE145188唯一结算一致，开发线保留 |
| R1.1 | done | PR7/2.25.3/.2发布、迁移回退/UI已验 |
| R1.2 | done | PR8/2.25.4诊断/499迁移回退及.2生产已验 |
| R1.3 | done | PR9/70abfd1c5混合复核、PG race/UI及.3生产已验 |
| R1.4 | done | PR11/becb95d40/.5四阶段回退及生产UI/唯一结算已验 |
| R1.5 | done | PR12/204fe3a93/.6副本回退/生产/UI/唯一结算已验，无迁移 |
| R1.6 | done | PR13/.7发行/副本/在线更新/UI及SSE143809唯一结算已验 |
| R1.7 | done | PR14/.1/337c92a62迁移/回退/更新/UI及SSE144699已验 |

## 工作区与验证约定

- 唯一工作树；不建clone/worktree/副本，origin自有、upstream禁推。
- 验证见DECISIONS；并发1–2，夹具不等于供应商验收。
- 不增平行实现/台账；C盘effb8271不计主线，开发统一H盘。

## 下一项工作

D7.4-B2/C2：沿原价格门核对模型/档位共同价目及分项合同，再接统一资格与原成员归属；C1近期请求关联已验。缓存域/混版/长流仍开放。

## 外部等待与清理

- D2/D4/A2：供应商/接入方补业务选组回执、unknown关联及模型/fast分项报价范围；真实现金价延期。
- D9旧长流/520待客户端或Cloudflare请求关联；入口499与上游reset已分开，不以单例推广。
- D3：工具范围/来源/可选时效已验；生产期限、其他能力/插件计量待确认，不改业务。
- D5/D6待供应商/接入方补可信前缀、候选缓存共享/存活证据；验证迁移净收益后恢复D7/D8依赖验收。
- `backend/tmp/availability-non5xx-regression`旧overlay拒删，根`go test ./...`误编译；正式153包已验。
- Windows完整repository缺符号链接权限；Linux同例已过，待宿主开放权限，不改skip。
- d93/gemini-codex 421MB拒删产物待宿主释放，完整路径见DECISIONS，不绕行。
- 新凭据待本机`.codex/secrets/hudy-chatgpt.json`，此前不存在；验过再入group2。
- 宿主拒删：`backend/internal/web/dist`、`build/home-experience`29182653B及渲染草稿3507654B；详DECISIONS，用户/宿主释放，不重试。
- 拒删：`H:/Root/DevCache/tmp/sub2api-tool-monitor`旧52文件/9415331B；新夹具原位复用，无活进程，待宿主/用户清理。
