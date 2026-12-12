# 内置 ModelTrace v6 指纹

来源：[xqy2006/ModelTrace](https://github.com/xqy2006/ModelTrace/tree/09a0ae5009d943aa6cb5dd3c914b83b7e70826ac)，固定提交 `09a0ae5009d943aa6cb5dd3c914b83b7e70826ac`；MIT 原许可证见 `LICENSE`。

- `data/unified_bank.json` 是该提交的原始 `absolute-dominance-v6-bank`，SHA256 `77e3a4b469ffdd8de4a546cc790cf71b72caf6e3de777ccb82e2ce9d39b697f7`。首次加载时校验精确字节、schema、模型顺序和关键维度，内置 22 个标签；不接受管理员上传或在线替换评分库。
- 原位移植 `v6_portable.py`（SHA256 `cf2369603747d69a8b838468bf0d812b9d5e3b4f7b17ad23f366ce863883b3bd`）的 Float32/Float64/Int32、逐行 Int8/Int16 张量、15 类数值特征、PV/VMF/KRR/PL、多区块近亲修正与 K=1/2/3 标定。旧 Hellinger/ordered-block 评分实现和旧 bank 已移除；分文件仅按张量、特征、评分职责组织，所有入口仍在原包。
- `Analyze` 的候选 `probability` 是 Known+Unknown 联合分布中的绝对概率；`conditional_probability` 是假定库内后的相对概率。已知候选概率之和加 `unknown_probability` 等于 1，不能把高条件概率误作库内证据。家族汇总仅包含已收录标签，不含 Unknown。
- 固定默认门槛为绝对概率 ≥0.46、领先近亲 ≥1.65 倍、领先 Unknown ≥1.40 倍。未达标 `decision=reject` 且 `prediction` 为空；`top_candidate` 仍可供诊断，但不替代归因。返回结构携带算法/阈值/原因，旧浏览器历史不回填或重算。
- `testdata/v6-reference.json` 是原固定 Python 推理的 31 组精确输入/输出（7 组原参考/控制、全字母表、长窗口及 22 标签公开计数的固定种子合成输入）；`v6-features.json` 是公开参考、固定随机、常数、递增四输入的完整特征与参数，用于逐元素数值差分。原 `astra-reference.json` 仍保留旧提交 `6cd4a8f` 公开训练回答的真实出处，不假称它来自新提交。公开训练样本仅证明实现一致，不能证明独立准确率或实际供应商模型。
- 线上只运行 Go 和嵌入数据，无 Python/NumPy、在线更新器或新 SDK 请求路径。原三题采样入口与物理预算、取消与同轮线路围栏保持；题目取值数量同步官方 v6 的 308–342，五组措辞各轮无重复。

数值差分：`go test -race ./internal/pkg/modeltrace -count=2`（从 backend 运行）。新库/算法更新须同时修改固定来源、hash、数值向量与全部结论边界，不单换 JSON。

指纹相似度、答题能力、独立可信身份和产品资格是不同证据。v6 的 Unknown 是当前参考/环境下的统计拒判，不是对供应商造假或实际模型身份的认证；不据此自动隔离、恢复或入池。
