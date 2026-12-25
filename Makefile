# opsagent 唯一验证入口。GNU Make 3.81 兼容（无花活）。
# 本地门禁不依赖 golangci-lint（CI lint job 用官方 action 自装）。

.PHONY: check lint fmt vet test replay replay-update diagnose runbook-validate \
        secrets agents-md clock negative-tests case-pair coverage verify-evidence check-deps e2e privacy

check: lint test replay secrets agents-md negative-tests case-pair coverage verify-evidence check-deps e2e privacy
	@echo "== make check: 全部绿 =="

lint: fmt vet clock

fmt:
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "gofmt 需要 -w:"; echo "$$out"; exit 1; fi
	@echo "gofmt: 绿"

vet:
	go vet ./...

clock:
	bash scripts/check_clock.sh

test:
	go test ./...

verify-evidence:
	bash scripts/verify-evidence.sh

replay:
	go run ./cmd/opsagent replay --root . eval/cases

# golden 更新专用：必须在 PR 描述里说明差异原因（AGENTS.md 纪律）
replay-update:
	go run ./cmd/opsagent replay -update --root . eval/cases

diagnose:
	go run ./cmd/opsagent diagnose eval/fixtures/checkout-deploy --runbook runbooks/checkout-latency.yaml

runbook-validate:
	go run ./cmd/opsagent runbook-validate --runbook runbooks/checkout-latency.yaml

privacy:
	python3 -B scripts/test_privacy.py
	python3 -B scripts/check_privacy.py

secrets:
	bash scripts/check_secrets.sh

agents-md:
	bash scripts/check_agents_md.sh

check-deps:
	bash scripts/check_deps.sh

negative-tests:
	bash scripts/negative-tests/run.sh

case-pair:
	bash scripts/case-pair.sh

# 安全核心五包+工具插件三包合计覆盖率 ≥85%（'先有测试再放量'落数字）
coverage:
	@go test -cover ./internal/evidence/ ./internal/rca/ ./internal/tool/ ./internal/exec/ ./internal/store/ ./internal/llmplanner/ ./internal/tool/hostprobe/ ./internal/tool/ebpf/ ./internal/tool/flamegraph/ | awk '/coverage:/ {pct=$$(NF-2); gsub("%","",pct); sum+=pct; n+=1} END {if (n==0) {print "coverage: no data RED"; exit 1} avg=sum/n; printf "coverage: avg %.1f%% (threshold 85%%, n=%d)\n", avg, n; if (avg < 85) {print "coverage: RED"; exit 1} print "coverage: GREEN"}'

e2e:
	python3 scripts/e2e.py

.PHONY: release
release: check
	python3 scripts/release.py
