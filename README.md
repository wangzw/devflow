# devflow

devflow lets several Claude Code sessions on the same machine divide the development work among them. It has two parts: a single service that stays running on the local machine, keeping records for the sessions, sending notifications and reconciling them, and providing a read-only Dashboard for people; and a skill called devflow-workflow that defines how architect and engineer sessions work together. Sessions reach the service through one MCP server named `devflow`.

The same service also includes the merge train and a read-only observation surface. Both are on by default: without explicit configuration the service checks and lands merge segments in the service process and serves the observation endpoints. Set `train.enabled: false` to disable the train runtime and `observe.enabled: false` to disable the observation endpoints; because observe requires train, disabling train also requires setting `observe.enabled: false`, otherwise the service refuses to start with a config error. There is no separate merge-train service to install or start. The service only reads GitHub unless the merge train is enabled, in which case its check requests, landing and cleanup are the only GitHub writes; GitHub credentials are loaded lazily from the local `gh` login.

## Requirements

- Linux or macOS, amd64 or arm64.
- git 2.41 or newer, curl, and a logged-in GitHub CLI (`gh auth login`). Change size is read from `.gitattributes` per commit; earlier versions cannot compute it, and the rest of the service works as usual. The launcher script `cr.sh` uses curl to check whether the service responds.
- Claude Code 2.1.330 or newer; on earlier versions the scheduled task that queries notifications expires after 7 days.
- The develop-convention skill. The devflow release package contains only the devflow-workflow skill, so develop-convention must be installed manually as described in "Installation" below.

## Installation

Get the program, skill and checksums for the same version from [Releases](https://github.com/wangzw/devflow/releases). `platform` is one of `linux-amd64`, `linux-arm64`, `darwin-amd64`, `darwin-arm64`: check the system with `uname -sm`; `Linux` with `x86_64` is `linux-amd64`, `Linux` with `aarch64` is `linux-arm64`, `Darwin` with `x86_64` is `darwin-amd64`, and `Darwin` with `arm64` is `darwin-arm64`. The example below uses version 0.2.0 on Linux amd64:

```sh
version=0.2.0
platform=linux-amd64
dir=$(mktemp -d /tmp/devflow-install.XXXXXX)
gh release download "v$version" --repo wangzw/devflow --dir "$dir" \
  --pattern "devflow-$version-$platform" \
  --pattern "devflow-workflow-$version.tar.gz" \
  --pattern checksums.txt
(cd "$dir" && grep -F -e "devflow-$version-$platform" -e "devflow-workflow-$version.tar.gz" checksums.txt | sha256sum --check)
```

On macOS, replace `sha256sum` on the last line with `shasum -a 256`.

Install the program and skill:

```sh
mkdir -p ~/.local/bin ~/.claude/skills
install -m 0755 "$dir/devflow-$version-$platform" ~/.local/bin/devflow
tar -xzf "$dir/devflow-workflow-$version.tar.gz" -C ~/.claude/skills
~/.local/bin/devflow version
```

The devflow release package contains only the devflow-workflow skill. develop-convention is a separate skill and must be installed manually: clone the repository from https://github.com/wangzw/develop-convention and run its `scripts/install.sh develop-convention`, which installs to `~/.claude/skills/develop-convention` by default:

```sh
git clone https://github.com/wangzw/develop-convention.git "$dir/develop-convention"
(cd "$dir/develop-convention" && scripts/install.sh develop-convention)
```

When you specify the skills directory with `CLAUDE_SKILLS_DIR` or the install script's `--dest`, both skills must be installed to the same directory.

Write the configuration `~/.config/devflow/config.yaml`. The rules file is installed with the skill, and its location must be specified:

```sh
mkdir -p ~/.config/devflow
cat > ~/.config/devflow/config.yaml <<'EOF'
reconcile:
  rules: ~/.claude/skills/devflow-workflow/rules.yaml
EOF
```

All other configuration has defaults; see the [host module design](docs/design/modules/design-host.md#配置). The merge train is on by default (`train.enabled` defaults to `true`) and applies to all registered projects; set `train.enabled: false` to disable its runtime. The observation endpoints are also on by default (`observe.enabled` defaults to `true`) and serve the four read-only JSON routes; add `observe.metrics: true` under `observe` to also serve `/api/v1/observe/metrics` and export OpenTelemetry metrics (`observe.metrics` remains off by default). Observe requires train: when `train.enabled: false`, set `observe.enabled: false` too, or startup fails with a config error; observe is not disabled automatically. The first start under the defaults on an existing baseline database saves the one-time migration safety backup, applies the train migrations and updates the schema fingerprint; a fresh database skips the backup and repeated starts create none. Train and observe settings are validated even while their modules are disabled. An existing database that already records train migrations can run with `train.enabled: false`: the train runtime stays unassembled while the shipped train migrations remain dormant in the migration and fingerprint set, preserving tables and records; pending train migrations still apply normally. Toggling within the same shipped migration set (no pending train migrations) creates no extra backup or fingerprint change; when pending train migrations exist and are applied, the migration set changes and normal rules apply, producing a one-time safety backup and a fingerprint update. Re-enabling train likewise creates no extra backup or fingerprint change when no train migrations are pending. Fresh or baseline-only data directories with train disabled stay baseline-only. The Dashboard Trains panel has data by default; with `observe.enabled: false` it keeps the unavailable fallback state.

## Keeping the service running

First try `~/.local/bin/devflow serve` in the foreground. If there are no errors, stop it with Ctrl-C and hand it over to the system; on success `serve` does not return on its own.

Linux uses systemd. Create the directories first, then write the following into `~/.config/systemd/user/devflow.service`; `PATH` must include the directories containing `git` and `gh`:

```sh
mkdir -p ~/.config/systemd/user ~/.local/state/devflow
cat > ~/.config/systemd/user/devflow.service <<'EOF'
[Unit]
Description=devflow

[Service]
ExecStart=%h/.local/bin/devflow serve
Environment=PATH=%h/.local/bin:/usr/local/bin:/usr/bin:/bin
Restart=on-failure
RestartSec=5
TimeoutStopSec=30
StandardError=append:%h/.local/state/devflow/stderr.log

[Install]
WantedBy=default.target
EOF
systemctl --user daemon-reload
systemctl --user enable --now devflow
loginctl enable-linger
```

The last line keeps the service running after you log out.

macOS uses launchd. Create the directories first, then write the following into `~/Library/LaunchAgents/io.github.wangzw.devflow.plist`, replacing `/Users/me` with your own home directory:

```sh
mkdir -p ~/Library/LaunchAgents
cat > ~/Library/LaunchAgents/io.github.wangzw.devflow.plist <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>io.github.wangzw.devflow</string>
  <key>ProgramArguments</key>
  <array>
    <string>/Users/me/.local/bin/devflow</string>
    <string>serve</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin</string>
  </dict>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key>
    <false/>
  </dict>
  <key>StandardErrorPath</key>
  <string>/Users/me/Library/Logs/devflow.log</string>
</dict>
</plist>
EOF
launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/io.github.wangzw.devflow.plist
```

Startup failures are written to the standard error file above, and the runtime log is at `~/.local/share/devflow/logs/devflow.log`. The Dashboard is at <http://127.0.0.1:40700/>.

The service does not authenticate, and by default listens only on the local machine. Before changing it to an address other machines can reach, read the [security boundary](docs/design/architecture.md#安全边界).

## Getting started

Register a project; if the target branch is not GitHub's default branch, add `--target <branch>`:

```sh
~/.local/bin/devflow project add /path/to/project
```

The merge train, when enabled, uses these same project registrations, the same database and the same `devflow` MCP server. Then start sessions with the launcher script from the project directory. Sessions must be started with it, otherwise they cannot see devflow's tools:

```sh
~/.claude/skills/devflow-workflow/scripts/cr.sh architect --name architect-a
~/.claude/skills/devflow-workflow/scripts/cr.sh engineer --name engineer-1
```

The first time a project is used, the architect goes through the skill's [project setup](skills/devflow-workflow/references/setup.md) item by item.

## Upgrading

Upgrade the service first, then update the skill, because the new rules file may use syntax the old service does not understand. You cannot go back to an older version after upgrading, because the old program does not understand the new database.

1. Follow the first step of "Installation" to get the new version, setting `version`, `platform` and `dir`.
2. Stop the service, replace the program, and start it again.

   Linux with systemd:

   ```sh
   systemctl --user stop devflow
   install -m 0755 "$dir/devflow-$version-$platform" ~/.local/bin/devflow
   systemctl --user start devflow
   ```

   macOS with launchd. `launchctl bootout` may return before the old process exits; wait for the old process to exit before running `bootstrap`:

   ```sh
   launchctl bootout "gui/$(id -u)/io.github.wangzw.devflow"
   install -m 0755 "$dir/devflow-$version-$platform" ~/.local/bin/devflow
   # Wait for the old process to exit before running the next line
   launchctl bootstrap "gui/$(id -u)" ~/Library/LaunchAgents/io.github.wangzw.devflow.plist
   ```

3. Move the old skill directory elsewhere, then extract the new one. Move the whole directory so that files removed in the old version are not left behind.

   ```sh
   mv ~/.claude/skills/devflow-workflow "$dir/devflow-workflow-old"
   tar -xzf "$dir/devflow-workflow-$version.tar.gz" -C ~/.claude/skills
   ```

4. Have running sessions reload the skill. When neither `scripts/cr.sh` nor `assets/mcp.json` has changed, reloading the skill is enough: sessions do not need to restart, and they resume on their own after the service comes back. When either has changed, reloading the skill does not update the arguments, environment variables and MCP configuration passed at startup, so exit the running sessions and resume them with `cr.sh <role> --resume` (the full script path is `~/.claude/skills/devflow-workflow/scripts/cr.sh`). You can compare these two files with the moved old directory using the commands below:

   ```sh
   diff -u "$dir/devflow-workflow-old/scripts/cr.sh" ~/.claude/skills/devflow-workflow/scripts/cr.sh
   diff -u "$dir/devflow-workflow-old/assets/mcp.json" ~/.claude/skills/devflow-workflow/assets/mcp.json
   ```

## Building from source

Requires Go; see `go.mod` for the version.

```sh
go build ./cmd/devflow
```

## Documentation

- [Requirements](docs/prd/README.md)
- [Design](docs/design/README.md)
- [Architecture decision records](docs/adr/README.md)
- [Glossary](docs/glossary.md)
- [External references](docs/references.md)
- [Migration from merge-train](docs/migration.md)
- [Releasing](docs/releasing.md)
