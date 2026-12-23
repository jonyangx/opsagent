# LLM Planner 选型调研（决策文档）

日期：2026-12-23 ｜ 方式：5 路并行调研（2 行内 + 3 外部 landscape）+ 架构约束过滤综合
关联：骨架设计 `2026-12-23-skeleton-design.md`（rca.Planner 接口位）；产品三原则见 README
状态：**待拍板 7 项（见 §7），拍板后可排 PoC 实现单**

---

## 0. 调研要回答的四个封闭问题

1. 模型从哪来（行内合规通道）
2. 接入路径（薄适配层 vs 框架）
3. 行内通路（A2A / WeHermes / overmind 复用）
4. 评测验收（LLM Planner 接入后 eval harness 怎么判绿）

## 1. 模型接入：通道排序（合规 > 协议 > 成本）

| 优先级 | 通道 | 证据 |
| --- | --- | --- |
| **1 主通道** | **EASE 网关**（行内统一 LLM 网关，内网域名不入仓——端点经 env `LLM_BASE_URL` 注入，hostAlias 由部署侧自动配） | 2026-10-26 起行内统一 LLM 唯一入口；**双协议面**（Anthropic Messages + OpenAI 兼容 /v1/chat/completions）均有 Go 生产实证（ai-sandbox 控制面、hermes 沙箱 agent）；模型已开通无需新申请：claude-sonnet-4-5、codeplan-bot/mix、anthropic/claude-sonnet-4；FALLBACK_MODELS 降级链机制现成；Bearer 鉴权、150s 客户端上限 |
| 2 备用 | AIEP 网关（Anthropic Messages 协议） | wehermes 部署文档明示可配；入口 URL/配额本机零痕迹——信息有限，EASE 故障时的协议同构备胎 |
| 3 | （其余通道本机无证据，不列） | — |

已知运维信号：共享配额下延迟分钟级（zhulong 日志多次 claude -p 120s 超时）→ llmplanner **必须**按步超时 + 最大轮数 + 降级设计。

## 2. 接入路径：框架决策矩阵（薄用闸过滤）

判据：能只当「模型客户端 + tool-call 解析」不接管主循环才可考虑。

| 方案 | 裁决 | 一句话理由 |
| --- | --- | --- |
| **openai-go**（官方） | **推荐（首选）** | 纯 API 客户端零主循环；Chat Completions 是行内最小公共协议集（EASE 兼容面 + vLLM/Qwen/DeepSeek 全绿双证）；官方滚动维护 |
| **anthropic-sdk-go**（官方，v2.27.0 实测） | **推荐（等价备选）** | manual tool loop 是官方文档承认形态；bedrock/vertex 子包留私有化余地；若 EASE Anthropic 面的 strict 工具 schema 实测更稳则换绑，成本一份适配文件 |
| cloudwego/eino | 可考虑（次选） | BaseChatModel 接口很薄，但 0.x API 有破坏性变更风险；仅当出现真多模型抽象需求再评 |
| langchaingo | 可考虑（末位观察） | 停更一年+、单点维护、自带 agents 层需刻意绕开；无增量价值 |
| genkit-go / adk-go / Claude Agent SDK / OpenAI Agents SDK / LangGraph / AG2 / AgentScope / CrewAI | **否决** | 各自撞闸：框架吃掉主循环（genkit ErrMaxTurnsExceeded 即证据）/ 无官方 Go / Runner 中心化 / Python-only。OpenAI 官方文档自划界线正面印证本选型："要自己拥有 loop 就直接用 API" |

## 3. 最终推荐

> 在 **`internal/llmplanner` 单个适配包**内实现既有 `rca.Planner` 单步接口（`Next(ctx, *Snapshot) → 恰好一个密封 Action`）；主循环与预算本就由引擎持有，模型无执行权。模型走 **EASE 网关 OpenAI 兼容面**打底（openai-go 薄客户端 `WithBaseURL` 指向网关），anthropic-sdk-go 作同窄接口下备选绑定。三个密封 Action 以 JSON Schema 声明为 tools；tool-call 经 schema 校验 + 防御性校验（防"工具调用吐成正文"）后映射 Action。**评测确定性完全不依赖线上模型**：判绿全走与真客户端同构的假模型桩（固定响应脚本），真模型只跑不设门禁的冒烟 tag。配置全 env 注入（LLM_BASE_URL/LLM_API_KEY/LLM_MODEL），禁硬编码端点。每步超时 ≤150s + 最大模型轮数 + 故障降级回 `runbook.AsPlanner`（保证 eval 绿路径在任何模型故障下不变）。每步请求/响应/Action/索料落追加式 JSONL 审计流（seq 递增 + 脱敏）。**零框架抽象进引擎与评测。**

## 4. 行内通路结论

- **overmind 复用 = 零**：agent/ 是 10 个 .gitkeep 空目录（Phase 3 未开工），全仓无模型客户端/SDK/网关代码——它是调度 `claude -p` CLI 子进程的分布式任务系统，与进程内模型 API 不同层。仅两小件可搬：`shared/logx` RedactEnv 脱敏（~30 行）与 seq 递增+本地 JSONL 先落盘审计模式。词汇陷阱：其 `capability` 包是 CLI 探测，与 opsagent 工具注册同名不同义。
- **A2A 三路径**：
  - **A（opsagent 作 client 调 hermes）**：摩擦最低，与 Planner 选型正交
  - **B（opsagent 作 A2A server 被编排）**：短期可行——自实现 agent-card.json + JSON-RPC（对齐 fork 方言：阻塞 ≤300s、(contextId,messageId) 幂等、单 contextId 5 轮上限），orchestrator 手配静态 a2a_agents 条目即接入，零平台改动；能力标签挂 `rca-*-query` 形态
  - **C（一等注册进平台注册表）**：**代码级堵死**（`hermes_a2a_enable.go:46` 模板类型闸门；a2a-platform 是 hermes 进程内插件 Pod 9900）——要开须改 ai-sandbox，跨团队工程诉求
- 鉴权三层（401 常量时间 Bearer / 403 per-caller 白名单 / 429 限流）+ 出站 fail-closed 钩子，适配层须区分 -32050/-32051/-32052 错误码

## 5. PoC 验收标准（全部机器判定）

1. **依赖边界**：新增 `internal/llmplanner` 实现 `rca.Planner`；go.mod 仅新增所选薄客户端一个直接依赖；`go list` 断言引擎包与评测不 import 任何模型 SDK
2. **假模型桩确定性**：桩与真客户端同构（同窄接口）；固定响应集覆盖正例 golden + 反例形状（正文吐 JSON、args 不合 schema、max_tokens/refusal、孤儿 tool_call id、空响应）；eval 全打桩零网络
3. **Action 映射断言**：每轮输出恰好一个密封 Action；args 先过 JSON Schema 再封 Action；畸形输入走确定性拒绝路径（有单测）
4. **审计留痕断言**：每步落 JSONL（复用 store.JSONLStore），seq 递增、脱敏、可逐字节 diff 回放
5. **预算与降级**：rca.Budget 语义不变；每步超时 ≤150s + 最大模型轮数；超时/错误/schema 拒绝 → 降级回 runbook.AsPlanner，测试证明降级轨迹与既有绿路径一致
6. **配置红线**：全 env 注入；grep 断言仓内无公网端点硬编码
7. **真模型冒烟（非门禁）**：`-tags=llmsmoke` 对 EASE 跑两三步只读会话，CI 默认跳过

## 6. 拍板后动作

1. 白天确认 §7 拍板项
2. 入夜间 PoC 单（桩驱动部分**不需要** api_key，可先行）；真模型冒烟等 key 就位
3. EASE api_key 申请走行内平台流程（线下）

## 7. 待人拍板（7 项）

| # | 决策点 | 影响 |
| --- | --- | --- |
| 1 | EASE 为 opsagent 申请应用级 api_key：主模型（claude-sonnet-4-5 vs codeplan-*）+ 降级链批哪几个 | PoC 冒烟与生产形态 |
| 2 | EASE 双协议面实测授权（temperature/seed 透传、tool_choice=required、两面对比） | PoC 绑哪个方言 + eval 策略表述 |
| 3 | 冒烟运行环境：CI runner 可达网关 + 密钥下发方式，还是只在开发机手动跑 | CI 拓扑与密管 |
| 4 | 部署拓扑：进集群（FQDN 直连）vs 集群外（IP+Host 头） | 网络配置与 A2A 形态 |
| 5 | A2A 路径 C 是否立项（向 ai-sandbox 团队提注册闸门泛化诉求） | 跨团队工程 |
| 6 | 合规口径：证据链持久化模型请求/响应原文的数据保留等级；EASE 模型族 ZDR 口径 | 审计字段设计 |
| 7 | AIEP 备胎是否现在投入确认成本 | 冗余度决策 |

## 8. 证据与置信度说明

- 行内事实（overmind/ai-sandbox/EASE 双协议）均来自本地代码与文档 file:line 实证，置信度高
- 外部框架信息来自官方仓库/文档（2025-12~2026-12 现状），CrewAI 主源抓取失败仅常识级对照（已标注低置信度，不影响结论方向）
- 完整调研逐条发现（含 file:line 引用）存于会话 workflow `wf_f430907b` 的 journal.jsonl
