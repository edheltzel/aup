# aup

Update every installed agent harness (or any tool with an update command) in one run.

- Steps run in order from a TOML config. A step whose command is not installed is skipped.
- A failed step never stops the next one. The exit code is 1 when any step failed.
- On a terminal you get a live TUI: a step list with spinners, the running step's output, a progress bar, and a summary table. Off a terminal, under `CI`, with `TERM=dumb`, or with `--plain`, you get plain line output. The report marks a step that changed with a green check, one already current with an amber dash, and a failure in red. The name keeps its own colour and the version is shown in white, so the three read apart.
- Every run is logged, without colour codes, to `~/.local/state/aup/last.log`.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/edheltzel/aup/master/install.sh | sh
# or
brew install --cask edheltzel/tap/aup
# or
go install github.com/edheltzel/aup/cmd/aup@latest
```

The script installs the latest release for macOS or Linux (amd64, arm64) to `~/.local/bin`, checks it against the release checksums, and writes a starter config to `~/.config/aup/config.toml` when you have none. An existing `config.toml`, legacy `harnesses.toml`, or `$AUP_CONFIG` is never touched. Set `AUP_VERSION=v0.1.0` to pin a release or `AUP_BIN_DIR` to install elsewhere. Run it again to update.

Uninstall (keeps your config and log):

```sh
curl -fsSL https://raw.githubusercontent.com/edheltzel/aup/master/install.sh | sh -s -- --uninstall
```

From a clone, with [just](https://github.com/casey/just):

```sh
just install     # build to ~/.local/bin/aup (override with AUP_BIN_DIR)
just update      # git pull, then reinstall
just uninstall   # remove the binary
```

The config in `~/.config/aup/` and the log in `~/.local/state/aup/` are left in place by `uninstall`.

## Use

```sh
aup                 # update everything
aup --plain         # plain output
aup --only codex    # one step, by label, any case
aup --dry-run       # show what would run
aup --config path   # another config file
```

TUI keys: `j`/`k` select a step, `f` follow the running step, other keys such as `y`, `n` and `enter` go to the running step when it is shown so it can answer a prompt. A `[y/N]` or `[Y/n/q]` line is answered yes, once per item, so a step does not sit waiting. `esc` asks whether to cancel the running step or stop the whole run, `ctrl+c` cancels the running step, `q` stops and quits, `enter` closes the summary.

Use Page Up and Page Down to scroll a long summary. Failed steps show the error or the last nonblank line of terminal output. Press Tab to review the first failed step, `j`/`k` to switch steps, and Tab to return to the summary. Check `~/.local/state/aup/last.log` for the full log.

## Config

Looked up in this order: `--config`, `$AUP_CONFIG`, `$XDG_CONFIG_HOME/aup/config.toml` (default `~/.config/aup/config.toml`), then the legacy `~/.config/aup/harnesses.toml`. See [examples/config.toml](examples/config.toml) for every field.

| Field | Required | Meaning |
| --- | --- | --- |
| `label` | yes | Name shown in the output |
| `color` | yes | Hex colour for the label. Leave green, red, and amber free: the report uses those for updated, failed, and already current |
| `binary` | unless using `skills_provider` | Command to run |
| `skills_provider` | no | Update global skills with `"gap"` (`gap update --global`) or `"skills.sh"` (`npx skills update --global`). Replaces `binary`, `args`, `installed` and `version`. |
| `args` | no | String or list |
| `installed` | no | Command that proves the tool is installed; defaults to `binary` |
| `version` | no | Command probed with `--version` before and after. Each check gets at most 5 seconds. Only matching versions count as current. If only the final version is known, the report shows it and marks the starting version unknown. Omit it or use `-` to skip. |
| `interactive` | no | In the TUI, give the command direct terminal input for prompts or sudo. Aup captures stdout and stderr, not keystrokes or messages written directly to `/dev/tty`. |
| `env` | no | Extra environment variables |
| `timeout` | no | Limit the entire step, including both version checks, to a duration like `"10m"`. In the TUI, a timeout stops the update and helpers in its process group. Without it the update command has no time limit. |

To switch an existing Skills step to GAP, keep its label and colour and replace the command fields with `skills_provider = "gap"`. Aup skips the step if `gap` is missing. It never switches providers or uses the updater's version to judge whether skills changed.

Use `aup --only Skills --dry-run` to see the command without running it. To preview the skill changes themselves, run `gap update --global --dry-run`. GAP keeps each skill's original manager.

GAP exits 1 for skips as well as failures. With `skills_provider = "gap"`, aup reports a warning and shows the skill counts when GAP's final summary confirms skips and zero failures. The step counts as completed. If the summary is missing or unclear, the nonzero exit still fails the step. Custom commands keep their normal exit handling.

Top-level settings for the TUI summary:

| Setting | Default | Meaning |
| --- | --- | --- |
| `auto_close` | `false` | Close the TUI as soon as the run ends, failures included. The summary still prints to the terminal. |
| `close_after` | `"10s"` | After a run with no failures, close the summary on its own after this long. `"0s"` always waits for Enter. Any key stops the countdown. |

## Develop

```sh
just test                                        # vet and all tests, including a PTY end-to-end run
go test ./internal/tui -run TestViewGolden -update  # refresh TUI snapshots after a deliberate UI change
```

Layout: `internal/config` loads TOML, `internal/runner` plans and runs steps and never touches the screen, `internal/plain` and `internal/tui` render runner events, `internal/cli` picks the mode, `cmd/aup` is the entry point. Releases are cut by tagging `v*`; GoReleaser publishes binaries and the Homebrew cask.
