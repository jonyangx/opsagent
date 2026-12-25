# 内置工具插件架构与首批固化工具（eBPF 主机观测 / 火焰图）

2026-12-25 · 提案待评审 · 基线 `main@fcf04d2`（develop 同源）
需求来源：口头需求整理澄清——「构建内置工具插件架构，内置一些固化工具；第一个工具 eBPF 工具（定位网络/os/cpu/内存/io/进程线程协程），第二个火焰图工具」
关联：[骨架设计](2026-12-23-skeleton-design.md) §3/§4（tool 包契约）、[能力规划](2026-12-23-capability-roadmap.md) §2 能力地图「主机」列（当前全 0）、§3 S4

---

## 1. 需求澄清（原文模糊点 → 澄清后口径）

| 原文表述 | 澄清后口径 | 依据 |
| --- | --- | --- |
| 「插件架构」 | 指**进程内、编译期注册**的模块化工具框架：每个工具是自包含包，实现统一接口，注册期声明权限/回退/运行要求，经 `tool.NewRegistry` 校验入册。**不是** `.so` 动态加载 | 单二进制、六平台交叉发布（README）、供应链红线；动态加载见 §10「明确不做」 |
| 「固化工具」 | 编译进二进制、随版本发布的内置工具；新增工具走 PR + 伴随评测用例，不允许运行期注入 | 产品原则 1「最小化默认全关」；AGENTS.md「Runbook/Prompt 变更伴随 eval/cases」 |
| 「eBPF 工具定位网络/os/cpu/内存/io/进程线程/协程」 | 六个观测域 = 一个主机观测工具的六类探针（§5 域映射表）。**协程是例外**：goroutine 是 Go runtime 用户态调度，内核不感知其边界，纯 eBPF 无法按 goroutine 维度观测——协程域改由 Go runtime pprof 供给、火焰图工具承接（§6） | 技术诚实边界，对标骨架「诚实失败，不装假数据」注记 |
| 「火焰图工具」 | profile 分析工具：折叠栈（folded stacks）解析 + 聚合 + 结构化火焰图数据。输入为 eBPF on/off-CPU 采样栈或 pprof profile。**结构化数据进证据账本**（如「该栈占比 62%」可被诊断引用），SVG/HTML 渲染物只是本地展示产物、不入账本 | 证据链契约：诊断只引用已入账 Observation |
| 「内置一些固化工具」 | 首批两个（eBPF、火焰图）；插件架构是能力面，后续工具按同一接口追加，本文不预设第三个 | 最小化原则：接口在首个真实实现时扩（骨架红线 #9） |

## 2. 定位与范围

- **目标**：在现有 `internal/tool` 契约层上新增「主机级观测」这一工具类别，补齐能力地图的「主机」空列；建立工具模块化的注册/预检框架，使 eBPF、火焰图作为首批两个固化工具落地。
- **与 S 轨道的关系**：S4 讲的是遥测系统接入（Prometheus/Loki/工单），本需求是**新维度**（主机/进程域），建议独立小单，不并入 S4 需求；火焰图与插件框架可先行离线 PoC，eBPF 真实采集对标 S4 的受控验证模式（§8）。
- **Out of scope（首期）**：远端常驻 agent 与跨机采集（首期 CLI 同机采集，D24）、动态插件加载、内核态内存分配追踪（uprobes malloc，代价高，列为后期）、火焰图服务端托管展示、非 Linux 平台的真实 eBPF 采集、生产注入/写路径（本需求全是只读观测）。

## 3. 与现有架构的对接（全部复用，不建平行机制）

现有契约（`internal/tool/spec.go`，骨架 §4 落地版）是硬边界，本需求不新增第二套工具体系：

- `Spec{Name, Desc, Perm, Fallback}` + `Spec.Validate()`：新工具注册期必过；工具清单仍以 `Spec()` 自描述，不进文档。
- `Reader` 接口（`Read(ctx, Query) → json.RawMessage`）：eBPF 与火焰图都是 Reader，进只读 Registry、只读循环；不触碰 `Mutator`。
- `Gate.Allow` × Autonomy 矩阵、`PermDangerous` 恒拒：不变。
- `evidence.Ledger.Append`（观察 ID、ProofHash 只能由账本分配）、`Resolve` 幻觉拒绝、时钟注入、canonical JSON：不变。
- `Registry` 重名 / Validate 失败拒注册：不变。

**契约缺口（本需求要补的两处扩展，均为评审项）**：

1. `Query.Kind` 枚举锁死 `metric|log|trace|event|topology|change` 六种。主机观测需新增 `host`（eBPF 域观测）与 `profile`（火焰图/剖析数据）两类（D21）。扩展枚举即触碰红线 #9「接口只在首个真实实现时扩」——本次正是首个真实实现。
2. `Spec` 缺「运行要求」声明。eBPF 的特权与平台约束不是权限级别问题（见 §7），是**运行能力要求**：拟为 `Spec` 增加可选 `Requirements`（平台、内核版本、Linux capabilities、资源上限），注册期校验、运行前预检，预检不过 → Gate 拒绝并产生 `gate_deny` 审计事件（D20）。

## 4. 插件框架设计提案

新增 `internal/tool/hostprobe`（框架）+ 两个工具包 `internal/tool/ebpf`、`internal/tool/flamegraph`：

```go
// hostprobe：主机工具框架。固化=编译期注册，不引入动态加载。
type Probe interface {
    Spec() tool.Spec                 // 含 Requirements 声明
    Check(ctx context.Context) error // 运行能力预检：平台/内核/capability/依赖，失败返回显式错误
}

func NewRegistry(ps ...Probe) (*hostprobe.Registry, error)
// 重名、Spec.Validate 失败、Requirements 非法 → 拒绝注册（对齐 tool.NewRegistry 语义）

// 适配进现有只读循环：Probe + Collector 组合出 tool.Reader。
// Reader.Read 时序：Gate.Allow → Registry.Get → Probe.Check（首次调用，结果缓存并落审计）
//   → 预检失败按 Fallback 处理（显式错误，不产假数据）
```

框架不变量（进包 doc.go + 单测）：

1. 预检未过的 Probe 物理上产不出 Observation（Check 错误短路在 Ledger.Append 之前）。
2. Requirements 声明与实际运行环境不符 = Gate 拒绝事件，可复核（对齐「拒绝行为与证据结论同等可复核」§8 审计流）。
3. 工具间不互相 import（eBPF 数据经账本/文件交接给火焰图，不直连），防耦合上帝包。

## 5. 工具一：eBPF 主机观测（`internal/tool/ebpf`）

**域映射表**（Query.Target 按域取值；每域一个探针子模块，可独立启用/禁用）：

| 观测域 | eBPF 采集点（拟） | 典型定位问题 | 首批 |
| --- | --- | --- | --- |
| cpu | perf_event + sched 事件：on/off-CPU 时长、runqueue 延迟 | CPU 打满、调度延迟、软中断占比 | ✅ |
| process/thread | sched_switch、task 生命周期、进程表快照 | 哪个进程/线程吃资源、僵尸/异常退出 | ✅ |
| memory | 页错误、OOM kill 事件、内存水位 | OOM 归因、内存泄漏的进程定位 | ✅ |
| io | 块设备/文件系统延迟探针 | IO 打满、慢盘、fs 延迟尖刺 | ✅ |
| network | TCP 重传、连接建立延迟、丢包计数 | 网络抖动归因（应用慢 vs 网络慢） | 二批 |
| os（系统面） | syscall 耗时/频次Top、负载采样 | 异常 syscall 风暴、系统调用卡点 | 二批 |

首批范围建议 cpu/memory/io/process+thread 四域先行（D26），network/os 二批——先证明管道与护栏，再横向扩域。

**技术选型建议（D22）**：[cilium/ebpf](https://github.com/cilium/ebpf)（纯 Go、Apache-2.0、CO-RE/BTF）。**硬要求：不引入 cgo**——cgo 会破坏六平台交叉编译发布链（README 发布流程），且 Linux-only 代码用 build tag `//go:build linux` 隔离，其他平台注册期返回显式「平台不支持」。

**平台与内核边界（诚实声明，D23）**：

- 真实采集：Linux ≥ 拟定基线（建议 5.8+，BTF 可用优先）；内核过旧或无 BTF → `Check` 显式失败，**不静默降级、不装数据**。
- 开发机（macOS）与公开 CI：跑不了真实采集，全走 fixture 路径（§8）。两条路径由同一 `tool.Reader` 接口承载，fixtures 冻结 eBPF 输出快照。

**资源护栏（安全优先，注册期声明进 Requirements）**：ring buffer 上限、采样频率上限、探针加载超时——防止拖垮生产主机；超限即拒绝注册或预检失败，不接受运行期无上限。

## 6. 工具二：火焰图（`internal/tool/flamegraph`）

**数据流**：输入（eBPF on/off-CPU 折叠栈 / Go 服务 pprof profile——协程域由此承接）→ 折叠栈解析 → 按栈聚合（自身/总计样本数、占比）→ 结构化火焰图 JSON。

- **输出进账本**：火焰图数据是 `profile` kind 的 Observation，可被诊断引用（「top1 栈占 CPU 62%，栈帧 X→Y」正是 RCA 证据）；`Resolve`、ProofHash、引用校验全部复用。
- **渲染物不入账本**：SVG/HTML 火焰图是诊断报告的本地展示产物，写 `eval/out/` 或运行产物目录，不进证据链（视觉物不可做证据引用）。
- **确定性**：折叠栈解析与聚合是纯数据操作（排序+累加），注入时钟后可字节级回放——**火焰图工具可以全绿进公开 CI**，与 eBPF 真实采集（非确定）分离。
- **协程域澄清**：goroutine profile 来自 `runtime/pprof`，opsagent 对目标 Go 服务取 pprof 快照（只读 HTTP endpoint 或落盘 profile 文件），交给火焰图工具聚合呈现。eBPF 不承诺 goroutine 维度（§1 澄清）。

## 7. 权限与安全裁决

**eBPF 的权限级别裁决（D20，本需求最关键的口径）**：

- 语义上：eBPF 探针只观测、不改业务系统状态 → 属 `PermReadOnly`，只读循环可调用，Autonomy=investigate 即可用。
- 操作上：加载/卸载 BPF 程序需特权（`CAP_BPF`/`CAP_PERFMON`，旧内核 `CAP_SYS_ADMIN`），且预检/加载确有内核态副作用。
- **建议裁决**：维持骨架四档**不新增档位**，Perm 判 `PermReadOnly`；特权与平台约束全部进 `Requirements`（注册期声明）+ `Probe.Check`（运行前预检）+ 预检失败进 `gate_deny` 审计。理由：权限级别回答「观察是否可信可入账本」，Requirements 回答「这个进程有没有资格跑」——两个问题不该混在一个枚举里；新增第五档会污染 Gate 矩阵语义。
- 反方口径（记录在案）：若评审认为「需特权才能跑」就必须在权限面上显形，则新增 `PermHostProbe` 档并同步改 Gate 矩阵与负向样例——代价是矩阵从 3×4 变 3×5，全量回归。两案择一，不允许「运行时偷偷提权过 Gate」的第三状态。

**其他红线**：

- 新开关拟 `tools.host`（默认关）+ 每探针独立子开关，符合产品原则 1；关闭时 CLI 不加载 BPF、零内核态动作。
- `check_deps` 门禁新增 cilium/ebpf 依赖需过审（许可证、体积、传递依赖清单）。
- 采集数据可能含主机敏感信息（进程名、路径、拓扑）：**公开仓库与 CI 只收合成 fixtures**；真实数据留授权环境，对标 roadmap「禁止将生产样本、拓扑、原始日志带入公开仓库」。

## 8. 确定性与评测策略

- **golden 只认 fixtures**：eBPF Reader 首批交付就带 `FixtureSource`（对标 `telemetry.FileSource`），冻结六域输出快照 + 合成 incident/用例（`synthetic: true` 强制标记）。`make check` 全绿不依赖真实内核与特权。
- **真实采集验证**对标 S4 受控模式：授权环境单跑、关联 Report 与轨迹摘要、缺记录不得宣称采集能力达标；公开 CI 不跑真实采集。
- **火焰图全确定**：纯数据操作 + 注入时钟 → 字节级回放 golden，作为框架的首个完整参考实现（正例 + 反例：引用未入账 profile 观察的结论必须被 `Resolve` 拒绝）。
- **门禁增量**：新包（hostprobe/ebpf/flamegraph）纳入 `coverage` 目标（≥85%）；新增运行期负测「预检未过 → gate_deny 事件、零 Observation」；架构不变量测试扩展三条（§4 三个不变量）。现有四条编译期负测不动。

## 9. 路线图定位与交付拆分建议

| 里程碑 | 内容 | 门禁 | DPMS 建议 |
| --- | --- | --- | --- |
| T0 插件框架 + 火焰图 | hostprobe 框架、Requirements/Check、火焰图全离线实现（pprof 输入 + fixture eBPF 输入） | `make check` 全绿（火焰图 golden + 框架不变量测试） | 新建「内置工具插件架构」单 |
| T1 eBPF 四域离线管道 | cpu/memory/io/process+thread 探针骨架 + FixtureSource + 合成用例 | 同上，fixtures 回放 | 同单拆任务 |
| T2 eBPF 真实采集受控验证 | 授权环境真机采集、资源护栏实测、内核基线确认 | 受控验收记录 + Report + 轨迹摘要 | 新建「eBPF 主机观测受控验证」单 |
| T3 二批域（network/os） | 每域：探针 + fixture + 用例成对交付 | 伴随用例门禁 | 后续拆单 |

T0/T1 不依赖 S 轨道任何阶段（纯离线），T2 建议排在 S4 试点环境可用之后。

## 10. 风险红线与明确不做的事

**风险红线**：

1. eBPF 加载失败/内核不支持/预检不过 → 显式错误或 Gate 拒绝，**不静默降级、不装假数据**（骨架诚实失败原则）。
2. 资源护栏（buffer/频率/超时）注册期声明，超限拒绝；不接受运行期无上限采样。
3. 真实主机数据不入公开仓库/CI；golden 全部 synthetic。
4. 权限裁决两案择一落地（D20），禁止第三状态（不声明就提权）。
5. 不引入 cgo，不破坏六平台交叉编译。

**明确不做**：动态 `.so`/外部进程插件加载（供应链红线）；通用脚本执行通道；eBPF 写内核状态（如降速/杀进程——那是 S5/S6 Mutator 轨道的事，本需求纯 Reader）；火焰图托管服务；跨机采集与常驻 agent（首期，见 D24）；在公开 CI 跑真实 BPF。

## 11. 待拍板事项（续 roadmap D 编号）

| 编号 | 需要决定的问题 | 影响 |
| --- | --- | --- |
| D20 | eBPF 权限裁决：PermReadOnly + Requirements/Check（建议），还是新增 PermHostProbe 档并扩 Gate 矩阵？ | §7，两案择一 |
| D21 | `Query.Kind` 新增 `host`、`profile` 两枚举值是否获批？ | §3 缺口 1，红线 #9 评审 |
| D22 | eBPF 库选型 cilium/ebpf（纯 Go，建议）还是 libbpf/bcc（cgo，破坏交叉编译）？ | §5 |
| D23 | 内核版本基线（建议 5.8+）与无 BTF 环境的回退口径（显式拒绝 vs 受限探针子集）？ | §5，建议前者 |
| D24 | 首期部署形态：CLI 同机采集（建议）还是常驻 agent 远端采集？后者另立需求 | §2 out of scope |
| D25 | 火焰图渲染物（SVG/HTML）的产出位置与生命周期（运行产物目录 vs eval/out，均不入账本——建议） | §6 |
| D26 | 首批探针域范围：cpu/memory/io/process+thread 先行（建议），network/os 二批？ | §5 |

## 12. 实现同步注记（2026-12-25 T0/T1 实现后回填）

落地时相对本 spec 草案的裁决与偏差（实现为准）：

1. **D20 取方案 A**：权限档位维持骨架四档不变；eBPF 探针 Perm 判 `PermReadOnly`，平台/内核/特权/资源上限全部进 `tool.Requirements`（新类型，注册期 `Spec.Validate` 级联校验）+ `tool.Preflighter`（运行前预检接口）。rca Session 在 Gate.Allow 之后执行预检：失败 → reject 账本行 + `gate_deny` 审计事件 + Read 永不执行（运行期负测钉死，`TestSessionPreflightDenyAudited`）。
2. **D21 落地**：`Query.Kind` 增 `host`/`profile`；telemetry 对二者保持「无数据源」诚实失败。
3. **D22 推迟**：T1 不引入 cilium/ebpf 依赖（离线管道零新依赖，check-deps 口径不变）；`LinuxProbe.Collect` 显式 `ErrRealCollection`（与 exec.Approval 桩同语义），cilium/ebpf 在 T2 受控验证单随真实加载落地。
4. **D23 固化**：`LinuxProbe.Spec.Requirements` 声明 linux/5.8/CAP_BPF+CAP_PERFMON + 资源上限（ring 16MiB、采样 99Hz、加载 5s）；无 BTF 显式拒绝不做受限降级。
5. **D26 固化**：首批 target 五值 cpu/memory/io/process/thread（spec 表格「process/thread」叙事域拆为两个数据切片）；network/os 枚举在案、采集显式拒绝。
6. **火焰图实现口径**：folded 文本（评测首选）+ pprof gzip protobuf 最小子集解码器（纯 stdlib，不引 google/pprof；Function.name 的 string_table 下标惯例与叶子优先序已处理，0 值样本滤除）。输出 Profile 结构化 JSON（children 按 frame 字典序、top 按 count 降序 + stack 字典序并列、无时间戳）——字节级可回放。
7. **评测 DSL 扩展**：case YAML 增 `tools: [...]`（词表 telemetry|host|flamegraph，缺省 telemetry，未知/重复 fail-fast）；token→Reader 唯一映射在 `harness.BuildReaders`（cmd 与清单生成器共用）。快照清单核对器多工具化（按工具名分发；清单含未注册工具名 = 漂移 = 红）。清单生成器 `scripts/toolcache`（`harness.GenerateManifest` 薄封装）：**并集语义**（共享 fixture 的全部 runbook/llm_stub 查询并入，条目按 tool+canonical query 规范排序）。checkout-deploy 清单因此有一次内容不变的顺序规范化（PR 说明）。
8. **CLI**：`diagnose`/`runbook-validate` 增 `--tools`（缺省 telemetry=零行为变化）与 `--host-probes`（收窄首批探针域）。
9. **check_deps 断言④**：ebpf/flamegraph 互不 import、也不 import telemetry（spec §4 不变量 3 代码化）。
10. **coverage 门禁**：9 包合计 ≥85%（新增 hostprobe/ebpf/flamegraph；实测 91.3%）。
