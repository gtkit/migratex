.PHONY: lint fmt check verify-release tag gittag

LINT_TARGETS ?= ./...
COVERAGE_MIN ?= 80

lint: ## Lint Go code (check only, safe for CI)
	golangci-lint run $(LINT_TARGETS)

fmt: ## Format Go code (writes files)
	gofumpt -l -w .

check: ## Check vulnerabilities
	govulncheck ./...
	gosec ./...

verify-release: ## Run the full release gate (vet/lint/race/bench/coverage/CHANGELOG); needs MIGRATEX_MYSQL_DSN
	@if [ -z "$$MIGRATEX_MYSQL_DSN" ]; then \
		echo "verify-release 需要 MIGRATEX_MYSQL_DSN 指向专用测试库：迁移执行为 MySQL-only，"; \
		echo "覆盖率与集成路径必须在真实 MySQL 上度量（⚠ 该库的全部表会被测试清空）。"; \
		echo "示例：MIGRATEX_MYSQL_DSN='user:pass@tcp(127.0.0.1:3306)/migratex_test?parseTime=true' make verify-release"; \
		exit 1; \
	fi
	go vet ./...
	golangci-lint run ./...
	# -p 1：串行执行各包测试二进制。多个包的集成测试共享同一个 MySQL 库，
	# 并行跑会互相清表（如 migration 包的 DeleteAllTables 冲掉 migratex 包正在用的表）。
	go test -p 1 -race -count=1 -timeout=5m ./...
	go test -p 1 -bench=. -benchmem -count=3 ./...
	go test -p 1 -coverprofile=coverage.out ./...
	@coverage=$$(go tool cover -func=coverage.out | awk '/^total:/{gsub(/%/, "", $$3); print $$3}'); \
	if [ -z "$$coverage" ]; then echo "未能从 coverage.out 读取总覆盖率"; exit 1; fi; \
	if ! awk -v minimum="$(COVERAGE_MIN)" 'BEGIN { exit !(minimum ~ /^[0-9]+([.][0-9]+)?$$/ && minimum >= 0 && minimum <= 100) }'; then \
		echo "COVERAGE_MIN 必须是 0 到 100 之间的数字，当前值：$(COVERAGE_MIN)"; exit 1; \
	fi; \
	if ! awk -v coverage="$$coverage" -v minimum="$(COVERAGE_MIN)" 'BEGIN { exit !(coverage + 0 >= minimum + 0) }'; then \
		echo "测试覆盖率不足：$${coverage}% < $(COVERAGE_MIN)%"; exit 1; \
	fi; \
	printf '测试覆盖率通过：%s%%（阈值 %s%%）\n' "$$coverage" "$(COVERAGE_MIN)"
	@ver=$$(grep -oE 'v[0-9]+\.[0-9]+\.[0-9]+' version.go | head -n1); \
	if [ -z "$$ver" ]; then echo "version.go 中未找到版本号"; exit 1; fi; \
	if ! grep -q "^## \[$${ver#v}\]" CHANGELOG.md; then \
		echo "CHANGELOG.md 缺少 [$${ver#v}] 版本条目（发版前先把 Unreleased 剪切到该区段）"; exit 1; \
	fi; \
	echo "verify-release 通过（$$ver）"

tag:
	@current=$$(grep -oE 'v[0-9]+\.[0-9]+\.[0-9]+' version.go | head -n1 | tr -d 'v'); \
	if [ -z "$$current" ]; then echo "version not found in version.go"; exit 1; fi; \
	maj=$$(echo $$current | cut -d. -f1); \
	min=$$(echo $$current | cut -d. -f2); \
	patch=$$(echo $$current | cut -d. -f3); \
	newpatch=$$(expr $$patch + 1); \
	new="v$$maj.$$min.$$newpatch"; \
	printf "Bump: v%s -> %s\n" "$$current" "$$new"; \
	sed -E -i.bak 's/(const Version = ")([^"]+)(")/\1'"$$new"'\3/' version.go; \
	git add version.go; \
	git commit -m "chore(release): $$new"; \
	printf "Release: %s\n" "$$new"; \
	git push gtkit HEAD; \
	git tag -a "$$new" -m "release $$new"; \
	printf "Tag: %s\n" "$$new"; \
	git push gtkit "$$new"; \
	printf "Done\n"
	rm -f version.go.bak

gittag: ## Show latest tag
	git tag --sort=-version:refname | head -1
