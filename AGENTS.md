# opsagent 工作约定（散文预算 ≤40 行，由 scripts/check_agents_md.sh 强制）

完成定义：`make check` 退出码 0，验收只认评测 Report 与证据链轨迹；"编译通过"不算完成。
enforced by: make check / CI test job

改动走 PR：变更背景/核心改动/验证方式/潜在风险/回滚方案五段；Agent PR 附 replay Report 与轨迹产物路径；禁止直推 main。
enforced by: .github/pull_request_template.md + GitHub 分支保护

高危操作（PermDangerous）任何自治档位拒绝；写操作只经 exec.Approval 通道，包外伪造在编译期失败。
enforced by: internal/tool Gate.Allow + scripts/negative-tests/cases/forge-approval.go

工具必须声明权限级别与失败回退策略，注册期校验；写工具进不了只读循环。
enforced by: tool.Spec.Validate + tool.NewRegistry + negative-tests/cases/mutator-into-registry.go

诊断必须引用已入账证据，幻觉引用在引擎 Resolve 层拒绝；预算耗尽诚实产出 nil 诊断。
enforced by: evidence.NewDiagnosis + internal/rca 引擎不变量测试

密钥/真实拓扑/未脱敏数据禁止入库；评测用例必须标记 synthetic: true。
enforced by: scripts/check_secrets.sh + eval.LoadCases

时钟只走注入点，internal 禁直调 time.Now（golden 字节级可回放的前提）。
enforced by: scripts/check_clock.sh

Runbook/Prompt 变更必须随附 eval/cases 伴随变更；豁免用 `case-pair-exempt: <理由>`（被审计）。
enforced by: scripts/case-pair.sh

评测断言 DSL 锁死五种；新断言须先证明现有五种+fixture 表达不了。
enforced by: eval 包 validKind + 评审清单

同一个错出现第二次：写成检查脚本/类型守卫/测试，不写第五版规则文档；发现本文件某条已可代码化，删条目、补脚本、同一 PR 交付。
enforced by: scripts/check_agents_md.sh（本预算 ≤40 行）
