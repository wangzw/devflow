# devflow

devflow lets several Claude Code sessions on the same machine divide the development work among them. It has a service and two skills: a single service that stays running on the local machine, keeping records for the sessions, sending notifications and reconciling them, and providing a read-only Dashboard for people; a skill called devflow-workflow that defines how architect and engineer sessions work together; and an optional skill called devflow-sessions that lets one Claude Code session start the architect and engineer sessions for you in tmux and watch over them. Sessions reach the service through one MCP server named `devflow`.

The same service also includes a peers wake module, the merge train and a read-only observation surface. All three are on by default: without explicit configuration the service registers with the local peers Broker to wake sessions, checks and lands merge segments in the service process and serves the observation endpoints. Set `peers.enabled: false` to disable the peers module, `train.enabled: false` to disable the train runtime and `observe.enabled: false` to disable the observation endpoints; peers is independent of the other switches. Because observe requires train, disabling train also requires setting `observe.enabled: false`, otherwise the service refuses to start with a config error. There is no separate merge-train service to install or start. The service only reads GitHub unless the merge train is enabled, in which case its check requests, landing and cleanup are the only GitHub writes; GitHub credentials are loaded lazily from the local `gh` login.

## Requirements

- Linux or macOS, amd64 or arm64.
- git 2.41 or newer, curl, and a logged-in GitHub CLI (`gh auth login`). Change size is read from `.gitattributes` per commit; earlier versions cannot compute it, and the rest of the service works as usual. The launcher script `cr.sh` uses curl to check whether the service responds. When extra settings are passed to `cr.sh` with `--settings`, it also needs python3 to merge them with its own.
- Claude Code 2.1.330 or newer; on earlier versions the scheduled task that queries notifications expires after 7 days.
- The develop-convention skill. The devflow release contains the devflow-workflow and devflow-sessions skills as separate packages but not develop-convention, which you install manually as described in "Installation" below.
- Only for the optional devflow-sessions skill: tmux and python3 3.7 or newer. It has been tested on Linux only.

## Installation

Get the program, skills and checksums for the same version from [Releases](https://github.com/wangzw/devflow/releases). `platform` is one of `linux-amd64`, `linux-arm64`, `darwin-amd64`, `darwin-arm64`: check the system with `uname -sm`; `Linux` with `x86_64` is `linux-amd64`, `Linux` with `aarch64` is `linux-arm64`, `Darwin` with `x86_64` is `darwin-amd64`, and `Darwin` with `arm64` is `darwin-arm64`. The example below uses version 0.3.0 on Linux amd64:

```sh
version=0.3.0
platform=linux-amd64
mkdir -p ~/.cache
dir=$(mktemp -d ~/.cache/devflow-install.XXXXXX)
gh release download "v$version" --repo wangzw/devflow --dir "$dir" \
  --pattern "devflow-$version-$platform" \
  --pattern "devflow-workflow-$version.tar.gz" \
  --pattern "devflow-sessions-$version.tar.gz" \
  --pattern checksums.txt
(cd "$dir" && grep -F -e "devflow-$version-$platform" -e "devflow-workflow-$version.tar.gz" -e "devflow-sessions-$version.tar.gz" checksums.txt | sha256sum --check)
```

On macOS, replace `sha256sum` on the last line with `shasum -a 256`.

Install the program and skill:

```sh
mkdir -p ~/.local/bin ~/.claude/skills
install -m 0755 "$dir/devflow-$version-$platform" ~/.local/bin/devflow
tar -xzf "$dir/devflow-workflow-$version.tar.gz" -C ~/.claude/skills
~/.local/bin/devflow version
```

Optionally install devflow-sessions, which lets one Claude Code session start and watch architect and engineer sessions in tmux. Extract it into the same skills directory as devflow-workflow, because it starts sessions with the `scripts/cr.sh` of the devflow-workflow next to it. If `~/.claude/skills/devflow-sessions` already exists (for example a copy made by hand or changed locally), do not extract over it: move the whole directory away first, extract, compare the moved copy with `diff -r`, and delete the moved copy only after you have confirmed that no change in it needs to be kept.

```sh
if [ -f "$dir/devflow-sessions-$version.tar.gz" ]; then
  if [ -e ~/.claude/skills/devflow-sessions ]; then mv ~/.claude/skills/devflow-sessions "$dir/devflow-sessions-old"; fi
  tar -xzf "$dir/devflow-sessions-$version.tar.gz" -C ~/.claude/skills
  [ ! -e "$dir/devflow-sessions-old" ] || diff -r "$dir/devflow-sessions-old" ~/.claude/skills/devflow-sessions
fi
```

If the release has no devflow-sessions package, the commands above change nothing.

develop-convention is a separate skill and must be installed manually: clone the repository from https://github.com/wangzw/develop-convention and run its `scripts/install.sh develop-convention`, which installs to `~/.claude/skills/develop-convention` by default:

```sh
git clone https://github.com/wangzw/develop-convention.git "$dir/develop-convention"
(cd "$dir/develop-convention" && scripts/install.sh develop-convention)
```

When you specify the skills directory with `CLAUDE_SKILLS_DIR` or the install script's `--dest`, all the skills you install (devflow-workflow, develop-convention and, if used, devflow-sessions) must be installed to the same directory.

Once everything is installed and checked, remove the download directory. If devflow-sessions replaced an existing copy, first review the `diff -r` output, because the moved copy is in this directory. The checkout of develop-convention contains read-only files, so make the directory writable before removing it:

```sh
chmod -R u+w "$dir"
rm -r "$dir"
```

Write the configuration `~/.config/devflow/config.yaml`. The rules file is installed with the skill, and its location must be specified:

```sh
mkdir -p ~/.config/devflow
cat > ~/.config/devflow/config.yaml <<'EOF'
reconcile:
  rules: ~/.claude/skills/devflow-workflow/rules.yaml
EOF
```

All other configuration has defaults; see the [host module design](docs/design/modules/design-host.md#配置). The peers wake module is on by default (`peers.enabled` defaults to `true`) and is independent of the train and observe switches; set `peers.enabled: false` to disable it. When enabled, the service registers with the local peers Broker selected by the peers SDK and owns a dedicated topic whose name is kept in `<data-dir>/peers.topic`; the service generates the file on first start if it is missing and replaces invalid contents with a new name and a warning. That file is not part of the database, is not copied by migration safety snapshots, and is preserved when the database is rebuilt from empty. If the local Broker is missing or unreachable, its version does not match, or `peers.topic` cannot be read or written, the service still starts normally and only the peers wake channel is inactive. With `peers.enabled: false` the peers module is not assembled, the service does not register with the Broker, `session.register` and `session.rename` responses omit `peers_topic`, and `peers.topic` is left untouched. Sessions query notifications only through `notify.events`; merge-train results and target branch changes are delivered as notifications, and `train.segment` and `train.status` report segment results and queue state. The merge train is on by default (`train.enabled` defaults to `true`) and applies to all registered projects; set `train.enabled: false` to disable its runtime. The observation endpoints are also on by default (`observe.enabled` defaults to `true`) and serve the four read-only JSON routes; add `observe.metrics: true` under `observe` to also serve `/api/v1/observe/metrics` and export OpenTelemetry metrics (`observe.metrics` remains off by default). Observe requires train: when `train.enabled: false`, set `observe.enabled: false` too, or startup fails with a config error; observe is not disabled automatically. The first start under the defaults on an existing baseline database saves the one-time migration safety backup, applies the train migrations and updates the schema fingerprint; a fresh database skips the backup and repeated starts create none. Train and observe settings are validated even while their modules are disabled. An existing database that already records train migrations can run with `train.enabled: false`: the train runtime stays unassembled while the shipped train migrations remain dormant in the migration and fingerprint set, preserving tables and records; pending train migrations still apply normally. Toggling within the same shipped migration set (no pending train migrations) creates no extra backup or fingerprint change; when pending train migrations exist and are applied, the migration set changes and normal rules apply, producing a one-time safety backup and a fingerprint update. Re-enabling train likewise creates no extra backup or fingerprint change when no train migrations are pending. Fresh or baseline-only data directories with train disabled stay baseline-only. The Dashboard Trains panel has data by default; with `observe.enabled: false` it keeps the unavailable fallback state.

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

Startup failures are written to the standard error file above, and the runtime log is at `~/.local/share/devflow/logs/devflow.log`. The data directory defaults to `~/.local/share/devflow` (`host.data-dir`) and holds `state.db`, `schema.fingerprint`, the `backups/` migration safety snapshots, logs and `peers.topic`; `peers.topic` is the dedicated topic name for peers wake and is not part of the database or the migration safety snapshots. The Dashboard is at <http://127.0.0.1:40700/>.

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

If you installed devflow-sessions, you can instead ask one Claude Code session to start and watch these sessions for you; see `~/.claude/skills/devflow-sessions/SKILL.md`.

The first time a project is used, the architect goes through the skill's [project setup](skills/devflow-workflow/references/setup.md) item by item.

## Upgrading

The program and the skills are released together with the same version; install them from the same release. For an ordinary upgrade where only the rules file changed, upgrade the service first, then update the skill, because the new rules file may use syntax the old service does not understand; if reversed, `rules-invalid` anomalies appear and clear once the service is upgraded. When a release changes the contract between the service and the skill, or renames or removes tools or fields (for example the notification query rename to `notify.events`, or the removed train event tools and event cursor field), switch the service and the skill to that version together: the old skill and its scheduled task call interfaces that no longer exist, and the new skill calls interfaces the old service does not provide. After updating the skill, each running session must reload it and delete and recreate its notification query scheduled task from the new prompt; otherwise every idle query keeps calling the old interfaces and fails. Sessions started or resumed with `cr.sh` rebuild the task themselves.

You cannot go back to an older program after upgrading and keep using the new database, because the old program does not understand new migrations. A migration safety snapshot is a copy of the database taken before the upgraded program applies new migrations; restoring it rolls back to that pre-upgrade state and loses writes made after the upgrade. It does not contain `schema.fingerprint` or `peers.topic`: to roll back, also restore the fingerprint (or delete it if the old version had none), while `peers.topic` stays in the data directory so the dedicated topic name remains the same. `<data-dir>/peers.topic` is not part of the database and is never copied into a migration safety snapshot. See the migration guide for the rollback steps and limits.

1. Follow the first step of "Installation" to get the new version, setting `version`, `platform` and `dir`.
2. Stop the service, replace the program, and start it again. In a release that renames or removes tools or fields, complete steps 2 to 4 as one switch; do not leave running sessions on the old skill after the new service starts.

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

   If you installed devflow-sessions, do the same for it, then compare the two directories. When the old one holds changes made on this machine, keep it until you have decided what to carry over, and delete it only after you have confirmed that nothing in it is needed. Skip this if you did not install it. The commands also change nothing when the release has no devflow-sessions package.

   ```sh
   if [ -d ~/.claude/skills/devflow-sessions ] && [ -f "$dir/devflow-sessions-$version.tar.gz" ]; then
     if [ -e ~/.claude/skills/devflow-sessions ]; then mv ~/.claude/skills/devflow-sessions "$dir/devflow-sessions-old"; fi
     tar -xzf "$dir/devflow-sessions-$version.tar.gz" -C ~/.claude/skills
     [ ! -e "$dir/devflow-sessions-old" ] || diff -r "$dir/devflow-sessions-old" ~/.claude/skills/devflow-sessions
   fi
   ```

4. Have running sessions reload the skill and rebuild the notification query scheduled task. When neither `scripts/cr.sh` nor `assets/mcp.json` has changed and the release adds, renames or removes no service tools, reloading the skill and rebuilding the task is enough: sessions do not need to restart, and they resume on their own after the service comes back. When the release changes the service tools, the sessions also have to reconnect, as described after the commands below. When either file has changed, reloading the skill does not update the arguments, environment variables and MCP configuration passed at startup, so exit the running sessions and resume them with `cr.sh <role> --resume` (the full script path is `~/.claude/skills/devflow-workflow/scripts/cr.sh`); resuming rebuilds the task. In either case, delete the old task before creating the new one, because an old task prompt can call removed tools. You can compare these two files with the moved old directory using the commands below:

   ```sh
   diff -u "$dir/devflow-workflow-old/scripts/cr.sh" ~/.claude/skills/devflow-workflow/scripts/cr.sh
   diff -u "$dir/devflow-workflow-old/assets/mcp.json" ~/.claude/skills/devflow-workflow/assets/mcp.json
   ```

   A session keeps the list of devflow tools it got when it connected, and neither reloading the skill nor the service restart refreshes that list. When a release adds, renames or removes service tools, every session that was running before the upgrade must reconnect its devflow MCP connection before it can use the new tools: in the session, run `/mcp`, choose devflow and choose Reconnect. Exiting the session and resuming it with `cr.sh <role> --resume` reconnects it as well. To tell whether the tools changed, read the release notes, or compare the number of tools `/mcp` shows for devflow in a session that was running before the upgrade with the number in a session started after it.

5. After the `diff -u` output above and the `diff -r` output of devflow-sessions have been reviewed, and nothing in the moved old directories needs to be kept, delete the download directory. The old directories are in it, and some of its files are read-only, so make it writable first:

   ```sh
   chmod -R u+w "$dir"
   rm -r "$dir"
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
