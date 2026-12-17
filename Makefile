.PHONY: check check-skill check-docs mermaid-cli-version
.NOTPARALLEL: check

# CI 通过 mermaid-cli-version 目标读取这个版本安装 mermaid-cli。
MERMAID_CLI_VERSION := 12.2.0

check: check-skill check-docs

check-skill:
	skills/devflow-workflow/scripts/tests/run.sh
	yq eval '.' skills/devflow-workflow/rules.yaml >/dev/null

check-docs:
	tools/check-mermaid.sh docs skills

mermaid-cli-version:
	@printf '%s\n' '$(MERMAID_CLI_VERSION)'
