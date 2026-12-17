.PHONY: check check-skill check-docs check-repo check-go check-commits \
	mermaid-cli-version golangci-lint-version actionlint-version shellcheck-version shellcheck-sha256
.NOTPARALLEL: check

# CI 通过对应的 *-version 与 *-sha256 目标读取这些版本和校验和安装工具。
MERMAID_CLI_VERSION := 12.2.0
GOLANGCI_LINT_VERSION := 2.15.0
ACTIONLINT_VERSION := 1.7.12
SHELLCHECK_VERSION := 0.9.0
SHELLCHECK_SHA256 := 700324c6dd0ebea0117591c6cc9d7350d9c7c5c287acbad7630fa17b1d4d9e2f

# go test 的附加参数，例如限制并发时传 GO_TEST_FLAGS="-p=4 -parallel=4"。
GO_TEST_FLAGS ?=

check: check-skill check-docs check-repo check-go

check-skill:
	skills/devflow-workflow/scripts/tests/run.sh
	yq eval '.' skills/devflow-workflow/rules.yaml >/dev/null
	python3 -I -m json.tool skills/devflow-workflow/assets/mcp.json >/dev/null
	tools/check-skill-text.sh
	tools/check-skill-text-test.sh

check-docs:
	tools/check-mermaid.sh docs skills

check-repo:
	shellcheck skills/devflow-workflow/scripts/cr.sh skills/devflow-workflow/scripts/tests/run.sh tools/*.sh
	actionlint -ignore 'label "ubuntu-26.04" is unknown'
	@tracked="$$(git ls-files --cached -- .mcp.json .merge-train)" || exit 1; \
	if [ -n "$$tracked" ]; then \
	  printf '%s\n' "以下本地文件不应被 git 跟踪：" "$$tracked" >&2; \
	  exit 1; \
	fi
	tools/check-coverage.py

check-go:
	@files="$$(git ls-files --cached --others --exclude-standard -- '*.go')" || exit 1; \
	existing=""; \
	for file in $$files; do \
	  if [ -e "$$file" ]; then \
	    existing="$$existing $$file"; \
	  fi; \
	done; \
	if [ -n "$$existing" ]; then \
	  unformatted="$$(gofmt -l $$existing)" || exit 1; \
	  if [ -n "$$unformatted" ]; then \
	    printf '%s\n' "以下 Go 文件的格式与 gofmt 不一致：" "$$unformatted" >&2; \
	    exit 1; \
	  fi; \
	fi
	go mod tidy -diff
	golangci-lint run
	go build ./...
	go test -race -count=1 $(GO_TEST_FLAGS) ./...

check-commits:
	@if [ -z '$(BASE)' ]; then \
	  echo "用法：make check-commits BASE=<基准提交>" >&2; \
	  exit 2; \
	fi
	tools/check-commits.sh '$(BASE)'

mermaid-cli-version:
	@printf '%s\n' '$(MERMAID_CLI_VERSION)'

golangci-lint-version:
	@printf '%s\n' '$(GOLANGCI_LINT_VERSION)'

actionlint-version:
	@printf '%s\n' '$(ACTIONLINT_VERSION)'

shellcheck-version:
	@printf '%s\n' '$(SHELLCHECK_VERSION)'

shellcheck-sha256:
	@printf '%s\n' '$(SHELLCHECK_SHA256)'
