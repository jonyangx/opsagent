# opsagent 骨架设计（v1）

日期：2026-12-23 ｜ 状态：已评审（3 视角架构师独立设计 + 5 轴评审团择优：胜者 poteto 方法论纯粹主义方案 + 9 项嫁接 + 10 条风险红线）
关联需求：DPMS 571131（搭建运维Agent代码骨架；链接见工作流引用，内网域名不入仓）
方法论输入：Lauren Tan (@poteto) agent 自动化方法论；产品三原则见 README「三条产品原则」

---

## 1. 定位与范围

- 单二进制 CLI（`opsagent diagnose|replay|runbook-validate`），零 LLM、零网络、零真实环境。walking skeleton 用脱敏 mock 遥测走通「只读工具 → 证据链 → RCA 诊断 → 回放评测全绿」。
- 骨架要证明的是**管道正确**（护栏真实存在且生效），不是智能；智能（LLM Planner）从同一接口换入。
- Out of scope：LLM Planner 实现、Mutator/Approver 实现、真实遥测集成（Prometheus/Loki/工单）、IM/工单/常驻服务、RAG、自动改进 PR 触发器、生产部署、密钥管理。

## 2. 愿景原则 → 机制映射

| 原则 | 机制 |
| --- | --- |
| 最小化默认全关 | 核心能力=只读 RCA 唯一实现；写路径/自愈/协作全是接口位+类型位，零实现；`autonomy: investigate` 是骨架期唯一开启档 |
| 自我演进人工辅助 | 评测脚手架一等公民+CI 门禁（常开）；改进提案→人审→实施；「错两次写成检查器」元规则进 AGENTS.md 且被脚本审计 |
| 决策自治执行收敛 | Planner 自主产出密封 Action；`RequestMaterial` 动作位（要什么/为什么/引用哪些证据）落审计流不投递；写操作一律走 exec.Approval 通道，包外不可伪造 |

### 2.1 自治矩阵（Gate 二道闸，嫁接自 pragmatic/safety 方案）

| Autonomy \ Perm | PermReadOnly | PermWriteApprove | PermWriteAuto | PermDangerous |
| --- | --- | --- | --- | --- |
| investigate（骨架期唯一开启） | 允许 | 拒绝 | 拒绝 | 任何档位拒绝 |
| copilot | 允许 | 允许（逐次审批） | 拒绝 | 任何档位拒绝 |
| autopilot | 允许 | 按实现放行 | 允许 | 任何档位拒绝 |

- Gate 拒绝是一等事件：`store.Event{Kind:"gate_deny"}` 进审计 JSONL（独立哈希链）。
- 骨架期 Gate 只会放行只读调用；矩阵其他格子是类型+裁决代码，不是散文承诺。

### 2.2 评测 DSL（锁死 5 种断言 + 反例自检）

断言仅五种（新断言须先证明现有 5 种+fixture 表达不了才允许加）：`diagnosis` / `evidence_resolves` / `cites_cause{token}` / `max_steps{at_most}` / `trace_matches_golden{golden}`。
反例语义 `expect.assertion_fails: <kind>`（绿 = 护栏真的拦住）。
评测 YAML 强制 `synthetic: true` 标记，加载期校验缺标记即 fail-fast（嫁接自 pragmatic 方案），与 check_secrets.sh 内容扫描互补。

## 3. 目录与包（final）

```
opsagent/  (module github.com/wbkunlun/opsagent)
├── cmd/opsagent/            唯一 main：diagnose / replay / runbook-validate / audit verify 子命令（手写 flag 分发）
├── internal/
│   ├── incident/            Incident/Severity/TimeWindow
│   ├── tool/                PermLevel(+PermDangerous)/Spec/Fallback/Query、Reader∥Mutator 不相交接口、只读 Registry、Gate/Autonomy 裁决
│   ├── tool/telemetry/      唯一只读工具：Source 接口 + FileSource（读 fixtures JSON）
│   ├── evidence/            Observation/ProofHash 哈希链/Ledger/NewDiagnosis 构造器/Gaps 诚实边界
│   ├── rca/                 密封 Action（Observe/Conclude/RequestMaterial）+ Planner 接口 + Session.Run + Budget
│   ├── runbook/             Runbook=数据：Parse/Validate/AsPlanner；模板 dry-bind 校验
│   ├── exec/                写路径类型位零实现：Plan/Approval(非导出字段)/Receipt/Approver
│   └── store/               runs/<runID>.jsonl + events JSONL（独立哈希链）
├── eval/                    评测一等公民（顶层包）：harness/cases/fixtures
├── runbooks/                checkout-latency.yaml
├── scripts/                 check_secrets.sh / check_agents_md.sh / check_clock.sh / negative-tests/ / case-pair.sh
├── .github/workflows/ci.yml 七 job：lint / test / replay / secrets / agents-md / negative-tests / case-pair
├── Makefile                 make check = lint(fmt+vet+clock)+test+replay+secrets+agents-md+negative-tests+case-pair+coverage（唯一验证入口，全部本地可跑）
└── AGENTS.md                ≤40 行，每条带 enforced-by 指针（check_agents_md.sh 强制）
```

架构说明写在各包 doc.go，不设 docs/ 目录承载架构（docs/ 只放本 spec）。

## 4. 核心类型（签名即契约，实现照抄）

### internal/incident
```go
type Severity string // "low"|"medium"|"high"
type TimeWindow struct{ From, To time.Time }
type Incident struct {
    ID, Title string
    Severity  Severity
    Service   string
    Window    TimeWindow
    Signals   []string // 必须已脱敏（check_secrets 扫 fixtures 全目录）
}
```

### internal/tool
```go
type PermLevel string
const (
    PermReadOnly     PermLevel = "read_only"
    PermWriteApprove PermLevel = "write_approve"
    PermWriteAuto    PermLevel = "write_auto"
    PermDangerous    PermLevel = "dangerous" // 高危：骨架期任何路径拒调用
)
type Fallback struct {
    OnError    string // "abort"|"skip"|"retry_then_abort"
    MaxRetries int
}
type Spec struct {
    Name, Desc string
    Perm       PermLevel
    Fallback   Fallback
}
func (s Spec) Validate() error // Perm/Fallback 缺失或非法 → error；注册表构造期强制

type Query struct {
    Kind   string // metric|log|trace|event|topology|change（实现期枚举校验）
    Target string
    Window incident.TimeWindow
    Filter map[string]string
}

// Reader：只读排查工具。RCA 引擎与 Registry 只认识 Reader。
type Reader interface {
    Spec() Spec
    Read(ctx context.Context, q Query) (*evidence.Observation, error)
}
// Mutator：写工具接口位（骨架零实现）。铁律：方法集与 Reader 不相交——
// 写工具物理上进不了只读循环与只读 Registry；Apply 第二参数是 exec.Approval 值（包外无法构造）。
type Mutator interface {
    Spec() Spec
    Preview(ctx context.Context, m Mutation) (*Plan, error)
    Apply(ctx context.Context, p *Plan, grant exec.Approval) (*exec.Receipt, error)
    Rollback(ctx context.Context, r *exec.Receipt) error
}

type Registry struct{ /* name->Reader */ }
func NewRegistry(readers ...Reader) (*Registry, error) // 重名 / Spec.Validate 失败 → 拒绝注册
func (r *Registry) Get(name string) (Reader, bool)
func (r *Registry) Specs() []Spec

// Gate：autonomy × perm 二道闸。拒绝返回错误并产生 gate_deny 审计事件。
type Autonomy string // "investigate"|"copilot"|"autopilot"
type Gate struct{ /* autonomy */ }
func NewGate(a Autonomy) *Gate
func (g *Gate) Allow(level PermLevel) error // PermDangerous 恒拒；investigate 只放行 PermReadOnly
```

### internal/evidence
```go
type Observation struct {
    ID        string // "obs_0001"…会话内序号（确定性，利于 golden 回放）
    Tool      string
    Query     tool.Query
    At        time.Time
    Data      json.RawMessage // 规范化快照（canonical JSON：map→sorted keys）
    ProofHash string          // sha256(canonical(Tool+Query+Data))
}
type EvidenceRef struct{ ObsID, Claim string } // ObsID 必须解析到本会话账本；Claim 非空

// 无证据结论无法成为 Diagnosis 值——幻觉在类型层被拒。
func NewDiagnosis(conclusion string, refs []EvidenceRef) (*Diagnosis, error) // refs≥1 且 Claim 全非空
type Diagnosis struct { /* 字段全部非导出：包外直接构造结构体字面量 = 编译失败（负向样例 3 的依据） */ }
func (d *Diagnosis) Conclusion() string
func (d *Diagnosis) Refs() []EvidenceRef
func (d *Diagnosis) Gaps() []string // 诚实边界：明说没查清什么

type Ledger struct{ /* entries + byID + now func() time.Time */ }
func NewLedger(now func() time.Time) *Ledger      // 注入时钟 → 回放确定性
func (l *Ledger) Append(toolName string, q tool.Query, data json.RawMessage) (*Observation, error)
func (l *Ledger) Resolve(ref EvidenceRef) (*Observation, error) // 解析不到 = 幻觉引用，返回错误
func (l *Ledger) Verify() error                    // 重算全部 ProofHash，篡改即报错
func (l *Ledger) Entries() []Entry
func (l *Ledger) WriteJSONL(w io.Writer) error     // golden 轨迹与审计落盘共用序列化
```

### internal/rca
```go
type Action interface{ isAction() } // 密封：planner 只有三种合法产出
type ObserveAction struct{ Tool string; Query tool.Query }
type ConcludeAction struct{ Diag *evidence.Diagnosis }
type RequestMaterialAction struct{ Need, Why string; EvidenceIDs []string } // 决策自治：向人索取资料，落审计不投递

// Planner 只回答"下一步做什么"，不持任何工具句柄（给 Goal 不给 Process）。
type Planner interface {
    Next(ctx context.Context, snap *Snapshot) (Action, error)
}
type Snapshot struct {
    Incident incident.Incident
    Entries  []evidence.Entry // planner 只看已入账事实
    Tools    []tool.Spec      // 工具目录，无句柄、无 Registry
    Steps    int
    Budget   Budget
}
type Budget struct{ MaxSteps int; MaxWall time.Duration; MaxToolErrors int }
type Result struct {
    Diagnosis *evidence.Diagnosis // 预算耗尽诚实为 nil，不出假结论
    Ledger    *evidence.Ledger
    Err       error
}
func NewSession(inc incident.Incident, reg *tool.Registry, g *tool.Gate, p Planner, b Budget, now func() time.Time) *Session
func (s *Session) Run(ctx context.Context) (*Result, error)
// Run 循环不变量（doc.go）：Observe→Gate.Allow→Registry.Get（未注册=引擎错）→Read→Ledger.Append；
// Conclude→逐引用 Resolve（幻觉结论在此被拒）→记账终止；RequestMaterial→写审计事件、继续循环。
```

### internal/runbook
```go
func Parse(data []byte) (*Runbook, error)             // 结构校验 + 模板 dry-bind（空观测集试渲染）
func (rb *Runbook) Validate(reg *tool.Registry) error // 引用的 Reader 必须已注册
func AsPlanner(rb *Runbook) rca.Planner               // 可执行 SOP = 第一个确定性 Planner
// Runbook{ID, Service, Trigger, Steps []Step}；Step{Tool, Query, Claim}，Claim 支持 {{obs.N.id}}
```

### internal/exec（零实现类型位）
```go
type Approval struct { // 非导出字段：包外无法构造，只能由 Approver 签发
    id, approver, planHash string
    at                     time.Time
}
type Approver interface{ Request(ctx context.Context, p *Plan) (Approval, error) } // 企微/OA 留位
type Receipt struct{ ApprovalID string; At time.Time; Undo json.RawMessage }
// doc.go 声明：形状实验性，接入真实审批时允许破坏性修改；骨架期桩一律返回显式未实现错误。
```

### internal/tool/telemetry + internal/store
```go
type Source interface{ Query(ctx context.Context, q tool.Query) (json.RawMessage, error) }
type FileSource struct{ Root string } // 读 eval/fixtures/<case>/ 下 metrics|logs|events|topology.json
func NewReader(src Source) *Reader    // Spec{Name:"telemetry.query", Perm:PermReadOnly, Fallback:{abort,0}}

type TraceStore interface{ Append(ctx context.Context, runID string, e evidence.Entry) error }
type JSONLStore struct{ Dir string } // runs/<runID>.jsonl；events.jsonl 独立哈希链 + audit verify 子命令
```

### eval/harness
```go
// 断言五种（见 2.2），Case{Name, Fixture, Synthetic, Planner, Budget, Assert, Expect}。
// Report{Case, Pass, Results, TraceFile, ChainDigest}；Run 任一 fail → 非零退出。
// harness 与 cmd 薄绑定（构造注入），预留拆独立 eval main。
```

## 5. Walking skeleton 场景（脱敏假数据）

`eval/fixtures/checkout-deploy/`：incident.json（INC-1001，service=checkout，severity=high，window 10:00–10:10）、metrics.json（p99 于 10:02 跃升至 1750ms、错误率 0.1%→6%）、logs.json（10:02 起 5 条 ordersvc timeout）、events.json（10:01 deploy checkout v1.8.2 + 10:05 alert）、topology.json（checkout→ordersvc→pg-main）、golden-trace.jsonl（随骨架提交）。

Runbook `runbooks/checkout-latency.yaml` 三步：① Observe p99（Claim: p99 于 10:02 起跃升）② Observe change 事件（Claim: 10:01 发布 v1.8.2，早于恶化起点 1 分钟）③ Conclude 引用 {{obs.1}}+{{obs.2}}，结论含 "v1.8.2"。

- `make diagnose`：读 incident → NewRegistry(telemetry.NewReader(FileSource)) → Gate(investigate) → AsPlanner → Session.Run → 输出诊断 + runs/<runID>.jsonl。
- `make replay`：正例 checkout-deploy 五断言全绿 + 反例 selftest-no-evidence（坏 Runbook 引用 obs_9999）按 expect 断言 evidence_resolves 失败 = 绿。
- **骨架绿的定义：`make check` 退出码 0。**
- 确定性三件套：注入时钟 + obs 序号 ID + 静态 fixtures → 两次运行字节级一致；canonical JSON 序列化固定排序。

## 6. CI 门禁（GitHub Actions，公开仓免费额度）

七 job，红灯可定位：lint / test / replay / secrets / agents-md / negative-tests / case-pair。

- lint：**本地 `make lint` = gofmt -l + go vet + check_clock.sh**（internal 禁直调 time.Now）；**golangci-lint 仅 CI job**（golangci-lint-action 自装，errcheck/staticcheck/govet/unused/revive）——本机不装 golangci-lint，make check 不依赖它（夜班环境实测 rc=0 基线：go1.26.2 / GNU Make 3.81 / 无 golangci-lint）。
- test：`go test ./...`，必含架构不变量测试（见 §9.2）。
- replay：`go run ./cmd/opsagent replay ./eval/cases/...` 独立 job。
- secrets：check_secrets.sh 全仓 denylist（token/私钥/内网 IP 形态，扫代码+fixtures+runbook+评测断言）。
- agents-md：行数 ≤40 且每条规则带 `enforced by:` 指针，违反即红。
- negative-tests：四个「必须编译失败」样例（① 包外伪造 exec.Approval——非导出字段不可构造；② 向 tool.NewRegistry 塞 Mutator——方法集与 Reader 不相交；③ 包外直接构造 evidence.Diagnosis 字面量——字段非导出，必须走 NewDiagnosis；④ 调用只读路径上的写入口——Registry/Session/Planner 无任何 Mutator/Apply 暴露，引用不存在的方法必须编译失败），run.sh 逐样例断言 `go build` 非零且错误信息指向预期缺失。
- case-pair：runbooks/**、prompt/** 变更未随附 eval/cases/** 变更即红；白名单+显式豁免注释语法，豁免记审计。
- 覆盖率门禁：evidence/rca/tool/exec/store 五安全核心包 `go test -cover` 合计 ≥85%。
- 分支保护：main 禁直推，CI 全绿 + ≥1 维护者批准才可合并；PR 模板五段（变更背景/核心改动/验证方式/风险/回滚），Agent PR 必须贴 replay Report 与轨迹产物路径。

## 7. AGENTS.md 散文预算

≤40 行（check_agents_md.sh 强制）；每条规则必须带 `enforced by: <make 目标/类型/CI job>` 指针，无指针即红。

- 进：验证优先工作流（任何改动→make check→replay 绿→PR；验收只认 Report+证据链轨迹）；PR 流程意图；高危审批立场；元规则（同一个错出现第二次写成检查器；发现可代码化条目→删条目补脚本）。
- 不进（各有代码化落点）：代码规范→golangci-lint；密钥红线→check_secrets.sh；权限级别→Spec.Validate；诊断带证据→类型层；工具清单→Spec 自描述；架构说明→doc.go；SOP→runbooks/*.yaml；评测写法→cases 即范例；历史→git。
- 反面清单：禁止操作手册、禁止复制 README 段落、禁止无 enforcement 指针的"应当/务必/注意"。

## 8. 审计流（safety 方案嫁接）

证据链 JSONL 之外，执行事件独立留痕：`store.Event{Kind:"run_start"|"gate_deny"|"engine_error"|"material_request"|"run_end"}`，独立哈希链，`opsagent audit verify` 重算验证。拒绝行为与证据结论同等可复核。

## 9. 实现风险红线（评审 10 条风险 → 硬性要求）

1. **golden 确定性**：internal 全链路禁直调 `time.Now`（时钟只走注入点），check_clock.sh 钉死；canonical JSON 固定排序；随机源一律注入。
2. **声明与测试一一对应**：架构不变量测试是硬交付物——无证据 Diagnosis 被拒、幻引 Resolve 失败、账本篡改被 Verify 检出、重复工具名/缺 Fallback 注册被拒、Runbook 引用未注册工具被 Validate 拒、Gate 拒绝事件进审计流。
3. **exec.Approval 桩返回显式未实现错误**（防假成功）；doc.go 声明实验性形状，真实审批接入时允许破坏性修改。
4. **Gate 矩阵与 exec 接口位同一批合入**，不许"以后再说"，防二期裸接 Apply。
5. **Runbook 模板 Parse 期 dry-bind 渲染校验**；模板语法锁死最小集。
6. **评测断言 DSL 锁死 5 种**；新断言须先证明现有 5 种+fixture 表达不了（评审清单固化这道闸）。
7. **case-pair 白名单化+豁免语法**（豁免被审计），防 CI 假红两次后团队学会绕过。
8. **eval/harness 与 cmd 薄绑定**（构造注入），预留拆独立 eval main 重构位。
9. **telemetry Query.Kind 枚举校验**；首个真实数据源落地时按「接口只在首个真实实现时扩」拆 Reader，防上帝接口。
10. **negative-tests 与 eval selftest 双层自证**：编译期（4 样例必须编译失败）+ 运行期（反例用例断言必须失败），两者都是 CI job，不是文档承诺。

## 10. 实现同步注记（2026-12-23 实现后回填）

落地时相对 §4 草案的三处偏差（实现为准）：

1. `tool.Reader.Read` 返回 `json.RawMessage` 而非 `*evidence.Observation`——观察由引擎经 `evidence.Ledger.Append` 构造（序号 ID 与 ProofHash 只能由账本分配），Reader 只产数据。
2. `evidence.Ledger` 双计数器：`seq`（全部账本行）与 `obsSeq`（仅观察，`obs_%04d`）——否则 material_request/reject 行会顶跑观察编号，破坏 runbook `{{obs.N.id}}` 语义。
3. `telemetry` kind 映射：`change` 复用 `metrics.json`（内嵌 change_events）；`trace` 骨架期显式报错（诚实失败，不装假数据）。

其余全部按 §4 签名落地：`Diagnosis` 字段非导出+访问器、`exec.Approval` 非导出、Gate 三档矩阵、五种断言、预算三元组（MaxSteps/MaxWall/MaxToolErrors）、RequestMaterial 留痕不投递、Gaps 诚实边界。
