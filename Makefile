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

verify-release: ## Run the full release gate (vet/lint/fmt/security/race/bench/coverage/CHANGELOG); needs MIGRATEX_MYSQL_DSN
	@if [ -z "$$MIGRATEX_MYSQL_DSN" ]; then \
		echo "verify-release 需要 MIGRATEX_MYSQL_DSN 指向专用测试库：迁移执行为 MySQL-only，"; \
		echo "覆盖率与集成路径必须在真实 MySQL 上度量（⚠ 该库的全部表会被测试清空）。"; \
		echo "示例：MIGRATEX_MYSQL_DSN='user:pass@tcp(127.0.0.1:3306)/migratex_test?parseTime=true' make verify-release"; \
		exit 1; \
	fi
	go vet ./...
	golangci-lint run ./...
	@unformatted="$$(gofumpt -l $$(git ls-files '*.go'))"; \
	if [ -n "$$unformatted" ]; then \
		echo "以下 Git 跟踪 Go 文件未通过 gofumpt："; \
		printf '%s\n' "$$unformatted"; \
		exit 1; \
	fi
	gosec ./...
	govulncheck ./...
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

tag: ## 从 version.go 读取版本，通过完整发布门禁后仅创建本地附注标签（不 commit、不 push）
	@ver=$$(grep -oE 'v[0-9]+\.[0-9]+\.[0-9]+' version.go | head -n1); \
	if [ -z "$$ver" ]; then echo "version.go 中未找到版本号"; exit 1; fi; \
	if [ -n "$$(git status --porcelain)" ]; then \
		echo "工作区不干净，禁止打 tag（先提交或清理未跟踪文件）："; \
		git status --short; \
		exit 1; \
	fi; \
	if git rev-parse -q --verify "refs/tags/$$ver" >/dev/null 2>&1; then \
		echo "标签 $$ver 已存在，禁止覆盖；发错版本请在 version.go 改用新的修订号后重试"; \
		exit 1; \
	fi; \
	$(MAKE) verify-release && \
	git tag -a "$$ver" -m "版本 $$ver" && \
	printf '已在本地创建附注标签 %s（未 commit、未 push）。确认无误后手动推送：git push gtkit %s\n' "$$ver" "$$ver"

gittag: ## Show latest tag
	git tag --sort=-version:refname | head -1
