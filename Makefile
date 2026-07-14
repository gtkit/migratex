.PHONY: lint check tag gittag

LINT_TARGETS ?= ./...

lint: ## Lint Go code
	@ echo "▶️ golangci-lint run"
	golangci-lint run $(LINT_TARGETS)
	gofumpt -l -w .
	@ echo "✅ golangci-lint run"

check: ## Check vulnerabilities
	govulncheck ./...
	gosec ./...

tag: ## Create annotated tag from version.go (local only; push manually after review)
	@if [ -n "$$(git status --porcelain)" ]; then \
		echo "工作区存在未提交文件，禁止打 tag（先提交或清理）"; exit 1; \
	fi; \
	ver=$$(grep -oE 'v[0-9]+\.[0-9]+\.[0-9]+' version.go | head -n1); \
	if [ -z "$$ver" ]; then echo "version.go 中未找到版本号"; exit 1; fi; \
	if git rev-parse -q --verify "refs/tags/$$ver" >/dev/null; then \
		echo "tag $$ver 已存在，请先在 version.go 中更新版本号"; exit 1; \
	fi; \
	git tag -a "$$ver" -m "版本 $$ver"; \
	echo "已创建附注标签 $$ver（未推送；确认 CHANGELOG 与测试后手动执行: git push <remote> $$ver）"

gittag: ## Show latest tag
	git tag --sort=-version:refname | head -1