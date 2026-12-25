# opsagent

## 愿景（Vision）

让运维从“人工救火、翻日志、跑脚本”走向“自主感知、精准定位、可控闭环”，并让 Agent 本身在真实生产反馈中持续自我迭代。

`opsagent` 是一个面向生产环境的智能运维 Agent。它以**证据驱动的只读排查与根因诊断**为核心能力，在真实生产反馈中沉淀可回放的评测与确定性检查，越用越准、越用越稳；在能力与证据充分的前提下，逐步开启安全边界内的恢复与变更能力。

## 三条产品原则

1. **最小化，默认全关**：只默认开启核心能力（证据驱动 RCA，只读）；其余能力一律 feature-gate（配置开关）管理，默认关闭。没有开关、没有评测用例伴随的能力不允许进主干。
2. **自我演进，人工辅助**：每一次排障、误报与人工修正都必须沉淀为可回放的评测用例或确定性检查（脚本/类型守卫/测试），同一个错出现第二次就写成检查器；改进提案先过回放评测门禁、人工裁决后才合入。回放评测门禁默认开启；自动改进触发器默认关闭。
3. **决策自治，执行收敛**：Agent 主动发起感知与分析，不等待人工提供上下文；资料不足时向人工主动索取（说明要什么、为什么、将支撑哪条证据链）；需要人拍板的动作（写操作、高危变更）一律收敛到审批与审计通道。

## 核心能力（默认开启）

- **证据驱动 RCA（只读）**：打通指标、日志、链路、事件与近期变更记录，在分钟级缩小故障面，输出带完整证据链的诊断结论。无证据不成诊断——引用未入账证据的结论在引擎层被拒绝，而不是靠提示词约束。

## Feature-gate 能力（默认关闭，接口位预留）

| 能力 | 开关 | 说明 |
| --- | --- | --- |
| 审批执行 | `execution.approval` | 写操作 Dry-run → 人工审批 → Apply，全程审计、可回滚 |
| 自动自愈 | `execution.autopilot` | 低风险白名单场景的自动执行；高危操作任何档位都不可自动执行 |
| 知识沉淀 | `knowledge.runbook` | 排障 SOP / 复盘 → 可执行 Runbook（必须伴随评测用例） |
| 改进自迭代 | `iteration.autopr` | 真实反馈 → 案例回放 → 自动提改进 PR（评测门禁常开，触发器默认关） |
| 团队协作 | `collab.im-ticket` | IM / 工单 / 值班流程集成 |
| 主机观测 | `tools.host` | eBPF 主机探针（cpu/memory/io/process/thread）+ 火焰图分析，只读、离线经合成 fixtures；真实采集待 T2 受控验证（[spec](docs/specs/2026-12-25-tool-plugin-architecture.md)） |

## 设计原则

1. **安全优先**：默认最小权限；权限级别（只读 / 需审批写 / 自动执行）在工具注册期强制声明，写操作有护栏（Dry-run、回滚），高危操作强制人工二次确认。
2. **事实优先**：所有判断基于真实遥测与已入账证据；诊断必须引用可验证的证据链，“编译通过”不算完成，验收只认评测报告与证据链轨迹。
3. **决策自治、执行收敛**：分析与资料索取自治，执行与变更收敛审批。
4. **评测驱动迭代**：每次改动（含 Agent 自迭代）以回放评测与量化指标为依据，确保能力正向演进而不引入回归。

## 方法论锚点

骨架遵循「设计 Agent 的工作环境，而不是写提示词」的 agent 工程方法论——信任倒金字塔：**Codebase 架构 > 静态分析 > 验证 > 散文规则 > 人工审查**；人工纠正的教训沉淀为确定性检查而非规则文档；散文规则最小化且自身受机器审计。落地细节见 `docs/specs/2026-12-23-skeleton-design.md`。

## 开发共建规则

### 1. 人机协同、统一流程
- 开发者与 Coding Agent 共同参与本项目建设；无论是人工改动还是 Agent 发起的自我迭代，都必须遵循统一的 **Issue → 分支 → Pull Request → Review → Merge** 流程。
- 禁止直接向主分支（`main`）推送代码或强推覆盖历史。

### 2. 分支与提交规范
- 分支按类型命名：`feat/<name>`（新功能）、`fix/<name>`（缺陷修复）、`runbook/<name>`（排障经验与 SOP）、`eval/<name>`（评测集与回放用例）、`docs/<name>`（文档）。
- 提交信息与 PR 描述保持清晰，PR 需说明：**变更背景、核心改动、验证方式、潜在风险与回滚方案**；由 Agent 生成的 PR 需明确标注触发原因与验证结果。

### 3. 能力、文档与评测同步交付
- 新增工具（Tool）、技能或自愈动作时，需同步明确其**权限级别（只读 / 需审批写 / 自动执行）**与失败回退策略。
- 关键排障逻辑、Prompt 调整或 Runbook 变更，需附带对应的**脱敏回放用例或单元测试**，用可验证结果证明改进有效且未引入回归。

### 4. 安全与合规红线
- 严禁将任何生产密钥、Token、内网敏感拓扑、真实客户数据或未脱敏生产日志提交到仓库（**本仓库为公开仓库，红线按最严格口径执行**；含代码、配置、Prompt 与测试样例）。
- 所有涉及生产状态变更的能力，必须默认开启安全护栏（最小权限、变更预览/Dry-run、审批门禁与审计日志）。

### 5. 评审与合入标准
- PR 需通过 CI 基础检查（代码规范、单元测试、评测回放）并至少获得一名维护者 Review 批准后方可合并。
- 小步快跑、职责单一：每个 PR 只聚焦一个明确目标，方便评审、追溯与快速回滚。

## 下载与验证

从 [Releases](https://github.com/wbkunlun/opsagent/releases) 下载系统对应的压缩包和 `SHA256SUMS`。Apple Silicon 选 darwin_arm64，Intel Mac 选 darwin_amd64。Linux 和 Windows 按 CPU 选择 amd64 或 arm64。用 `shasum -a 256 文件名` 或 PowerShell 的 `Get-FileHash 文件名` 与清单核对。

解压后进入 opsagent 目录，用随包的合成数据运行。Windows 将 `./opsagent` 换成 `.\opsagent.exe`。

```sh
./opsagent version
./opsagent runbook-validate --runbook runbooks/checkout-latency.yaml
./opsagent diagnose eval/fixtures/checkout-deploy --runbook runbooks/checkout-latency.yaml
./opsagent replay --root . eval/cases
./opsagent audit verify eval/out/checkout-deploy-latency/checkout-deploy-latency.events.jsonl
```

## 端到端测试与发布

- 本地需要 Go（见 go.mod）、Python 3.9+、Git 和 Make。`make e2e` 在临时目录运行 CLI，检查证据引用、篡改拒绝和回放报告。`make check` 包含该测试。
- `make release` 先执行全部检查，再生成 `dist/<版本>/` 下的六个压缩包与 SHA256SUMS，并在本机验证解压后的 CLI。PR 工作流还会在对应平台逐包测试，供下载试用。
- 维护者通过 PR 更新 `VERSION`（格式为 v主版本.次版本.修订号）。确认该 PR 合并且主分支 CI 通过后，从已验证的 main 提交创建并推送同名标签。工作流校验标签和提交归属，重新构建并通过各平台测试后才会创建 GitHub Release。普通 PR 不会发布。
- 已发布版本如有问题，先撤下有问题的 Release，修复后用新版本号发布，保留原标签以便追溯。
- Apple Silicon 运行器排队时，可在原生 arm64 Mac 上用 Python 3.12+ 对可信构建运行 `python3 scripts/arm64_evidence.py dist/*/*darwin_arm64.tar.gz --record`，提交生成的测试摘要。CI 仅在版本、E2E 脚本、包内全部文件名、内容及执行位相符时复用该次真机结果，其他情况仍在 macOS 上运行。

### 提交隐私检查

在 GitHub 邮箱设置中选择隐私邮箱，使用 GitHub 用户名提交。作者、提交者和共同作者均应使用 GitHub 提供的 noreply 邮箱。网页合并时也请检查作者邮箱。新提交不得包含私人联系方式、证件号码、实名标注或本机用户目录。

`make privacy` 扫描已跟踪文件和相对 origin/main 的新增提交，包括后来删除的内容。请先获取完整的 origin/main 历史。CI 还会检查 PR 标题、正文与来源分支名。可将 `OPSAGENT_PRIVATE_TERMS` 指向仓库外的本地文件，每行一个额外禁用词。不要把该文件提交到仓库。自动检测无法识别所有自然语言中的姓名、图片或压缩包内的信息，提交前请人工核对。
