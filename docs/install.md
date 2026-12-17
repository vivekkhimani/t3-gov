# Install gov

Choose one method for macOS or Linux on ARM64 or x86-64. The local CLI includes the scheduler. Build from source for the new worktree lifecycle. The released v0.1.0 fleet prototype is unsuitable for real tasks.

## Prebuilt binary

Download the `gov` archive for your platform and `checksums.txt` from the [same release](https://github.com/vivekkhimani/t3-gov/releases/latest). Choose `darwin` for macOS, `linux` for Linux, `arm64` for Apple silicon or ARM64 Linux, and `amd64` for Intel or AMD.

Compare the archive's `shasum -a 256` or `sha256sum` output with the matching line before extracting it. Put the extracted `gov` on your PATH. Linux packages are named `t3-gov` and come in deb, rpm, and apk formats.

The [installer](../scripts/install.sh) automates platform selection and checksum verification. To review it first, download it and run it separately.

```sh
curl -fsSL https://raw.githubusercontent.com/vivekkhimani/t3-gov/main/scripts/install.sh -o install-gov.sh
less install-gov.sh
sh install-gov.sh
export PATH="$HOME/.local/bin:$PATH"
gov version
```

Set `GOV_VERSION=v0.1.0` to select a release or `INSTALL_DIR` to change the destination.

## Go toolchain

```sh
go install github.com/vivekkhimani/t3-gov/cmd/gov@latest
```

If your shell cannot find `gov`, check `go env GOBIN`. When empty, use the bin directory under `go env GOPATH`. Go installs can show `dev` in the version output because they omit release build flags.

## From a checkout

```sh
make build
./bin/gov doctor
```

Run `make install` to copy it to `~/.local/bin`. Check `command -v gov` and `gov version` on the T3 host. [Prepare a T3 checkout](worktrees.md).

### Upgrading a running daemon

Replacing the CLI leaves a running daemon on its previous build. Pause new submissions and check `gov status`. Wait for both active leases and queued commands to reach zero. For a foreground daemon, restart it from its terminal. For the standard macOS launch agent, run `launchctl kickstart -k "gui/$(id -u)/dev.t3gov.govd"`. Verify a new PID with `gov status` before resuming work.

For optional [local history](history.md), run `gov history enable` on that host. Check `gov history` after a managed task and a minute of daemon sampling. Existing commands and earlier pressure readings cannot be backfilled.
