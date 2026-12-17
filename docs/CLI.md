# tb – the Tossbox command line

`tb` creates, connects to and deletes Tossbox devices from a terminal or a CI job. It talks to the
[REST API](API.md) with an API token and needs nothing but the binary (plus `ssh` for `tb ssh`).

```bash
tb login https://servers.example.com
tb create debian-13 --ttl 4h && tb ssh
tb rm --yes
```

## Install

Download `tb-<os>-<arch>` (linux, darwin, windows; amd64, arm64) from the
[releases](https://github.com/finn-freitag/tossbox/releases), check it against `SHA256SUMS`, make it
executable and put it on your `PATH`:

```bash
curl -fsSLo tb https://github.com/finn-freitag/tossbox/releases/latest/download/tb-linux-amd64
chmod +x tb && sudo mv tb /usr/local/bin/
```

Or build it: `go install github.com/finn-freitag/tossbox/cmd/tb@latest`.

### Nix / NixOS

The repository is a flake that packages `tb` (Linux and macOS, x86_64 and aarch64):

```bash
nix run github:finn-freitag/tossbox -- version             # try it without installing
nix profile install github:finn-freitag/tossbox/v0.1.0#tb  # install a tagged release
```

On NixOS, add the flake as an input and the package to your system packages:

```nix
# flake.nix
inputs.tossbox.url = "github:finn-freitag/tossbox";

# configuration.nix (pass `inputs` to your modules via specialArgs)
environment.systemPackages = [ inputs.tossbox.packages.${pkgs.system}.tb ];
```

Alternatively use `inputs.tossbox.overlays.default`, which adds `pkgs.tossbox-cli` (also available as `pkgs.tb`).
Builds from a tag report the commit (`git-<rev>`) in `tb version`; the release binaries report the tag.

#### Updating the Nix package

`flake.nix` pins the Go dependencies with `vendorHash`. Whenever `go.mod` or `go.sum` change, update it
(CI runs `nix build .#tb` and fails on a stale hash):

1. Set `vendorHash = pkgs.lib.fakeHash;` in `flake.nix`.
2. Run `nix build .#tb`; the build fails with `specified: sha256-AAAA… got: sha256-…`.
3. Copy the `got:` hash into `vendorHash` and build again.

## Logging in

```bash
tb login https://servers.example.com              # asks for an API token, or username + password
tb login https://servers.example.com --profile work --ssh-identity ~/.ssh/id_ed25519
echo "$TOKEN" | tb login https://servers.example.com --token-stdin
```

- With a token (create one in the dashboard: Profile page → API tokens), tb checks it and saves it.
- With username and password (leave the token prompt empty, or pass `--username`), tb logs in once and
  creates an API token named `tb@<hostname>` (`--token-name`, `--expires-days`). `tb logout` revokes
  tokens that tb created itself (`--keep-token` to keep it).
- Profiles live in `<user config dir>/tossbox/config.json` (Linux: `~/.config/tossbox/`, macOS:
  `~/Library/Application Support/tossbox/`, Windows: `%AppData%\tossbox\`), mode 0600.
  `tb profiles` lists them, `tb use <profile>` switches, `--profile <name>` (or `TOSSBOX_PROFILE`) picks
  one per command.
- `--ssh-identity` stores a private key that `tb ssh` passes to `ssh -i`.

### Environment (CI)

| Variable | Meaning |
|---|---|
| `TOSSBOX_URL` | Dashboard URL; overrides the profile. A profile's token is never sent to a different URL. |
| `TOSSBOX_TOKEN` | API token; overrides the profile. |
| `TOSSBOX_PROFILE` | Profile to use. |
| `TOSSBOX_CONFIG` | Path of the config file (also where tb keeps per-device `known_hosts/`). |

With `TOSSBOX_URL` and `TOSSBOX_TOKEN` set, no `tb login` is needed.

## Devices

`<device>` is a device ID, an ID prefix (≥ 4 characters, as shown by `tb list`), a name, a hostname or
an FQDN. **Without it, commands use the device created last** by `tb create` (per dashboard), so
`tb create debian-13 --ttl 4h && tb ssh` works.

```bash
tb templates [--family linux]
tb create <template> [flags]
tb list [--mine] [-q] [--folder <folder|none>] [--tag <tag>]
tb show [<device>] [--show-password]
tb wait [<device>] [--timeout 20m]
tb start|restart [<device>] [--preempt] [--wait]
tb stop [<device>] [--wait]
tb extend [<device>] <duration> [--from-now]
tb resize [<device>] [--vcpus 4] [--ram 8G] [--disk 100G] [--cpu-cap 50] [--apply auto|next_restart|restart] [--preempt]
tb folder ls|create|set|rename|rm ...
tb mv [<device>] <folder|none>
tb tag [<device>] +tag -tag ...
tb priority [<device>] low|normal|high|critical|inherit
tb rm [<device>...] [--yes] [--wait] [--ignore-missing]
```

### `tb create`

| Flag | Meaning |
|---|---|
| `<template>` | Template ID or name (`tb templates`). |
| `--name` | Device name; the hostname is derived from it. Default `<template>-<6 random characters>`. |
| `--ttl 4h` | Lifetime: `90m`, `4h`, `2d`, `1w`, `4` (hours). Rounded up to whole hours; `0`/`never` = no expiry. Dashboards usually require a TTL for devices created with API tokens. |
| `--vcpus`, `--cpu-cap` | Virtual CPUs; CPU cap in percent of the node. |
| `--ram 4G`, `--disk 40G` | Sizes with `M`/`G`/`T`; plain numbers are MiB for RAM and GiB for disk. Unset values use the template default. |
| `--node <name or id>`, `--driver` | Pin to a node or driver (default: chosen by the scheduler). |
| `--network offline` | No outbound traffic; the device stays reachable through its services. |
| `--service ssh,http` | Services to expose (repeatable); default from the template. |
| `--exposure`, `--allow <cidr>` | Exposure (`public`, `tailscale`, `none`) and source allowlist. |
| `--param key=value` | Template parameter (repeatable). |
| `--gpu`, `--gpu=false` | Share the node's GPU (default: template default). |
| `--license-pool <pool>` | Windows license from a pool. |
| `--stopped` | Create powered off (needs no RAM on the node until it is started). |
| `--folder <name or id>`, `--tag a,b` | Put the device into one of your folders; add tags (repeatable). |
| `--priority low\|normal\|high\|critical` | Priority (default: the folder's, else normal; `critical` is for admins). |
| `--preempt` | If no node has room, stop running devices with a lower priority (see below). |
| `--wait [--timeout 20m]` | Wait until the device is ready. |
| `--quiet` | Print only the device ID. |

Without `--wait`, `tb create` prints the device ID and returns while the device is provisioning;
`tb ssh`, `tb rdp --open` and `tb vnc --open` wait for it themselves.

`tb extend <device> 2h` adds two hours to the current expiry (or to now, if it already passed);
`--from-now` sets the expiry to now + duration, which also gives a never-expiring device an expiry.

`tb rm` asks for confirmation; without a terminal it refuses unless `--yes` is given.
`--ignore-missing` makes cleanup scripts idempotent.

## Folders, tags and priorities

```bash
tb folder create "build & test" --color '#3b82f6' --priority low
tb folder ls
tb folder set "build & test" --priority none --order 2
tb folder rename "build & test" ci
tb folder rm ci [--yes]               # its devices stay, unfiled
tb mv web prod                        # put a device into a folder (none = take it out)
tb tag web +nightly +ci -old          # add and remove tags (--add/--remove/--clear also work)
tb priority web high                  # low | normal | high | critical (admins) | inherit
tb list --folder prod --tag ci        # --folder none = unfiled; --tag repeats (all must match)
```

Folders are yours; `<folder>` is a name (case-insensitive) or an ID. A device is in at most one
folder. Tags are lowercase `a-z 0-9 space - _ .`, at most 20 per device. A folder can give its devices
a default priority: a device's priority is its own, else its folder's, else `normal`. `tb list`
shows FOLDER, PRIORITY and TAGS columns when any device has them; `tb show` lists them too.

### Starting without room (preemption)

Only running devices count for a node's RAM and CPU, so stopped devices are free to keep. Starting
one needs room on its node. If there isn't enough, `tb start`, `tb create` and `tb resize` fail with
exit code 5 and list the running devices of **lower priority** that could be stopped to make room.
On a terminal tb asks whether to stop them; otherwise run the command again with `--preempt`:

```bash
tb start build-7 --preempt --wait
tb create debian-13 --priority high --ram 8G --preempt --ttl 4h
```

The devices are shut down gracefully (like `tb stop`), the new one starts when they have stopped
(`tb show` says "Start: waiting for stopped devices to shut down"), and stopped devices show as
`preempted` with the reason. Users can stop their own devices with a strictly lower priority than the
device that needs room; admins can allow other users' lower-priority devices too (**Settings →
Preempt devices of other users**), and admins can stop anything below `critical`, which is never stopped
automatically.

## Connecting

```bash
tb ssh [<device>] [-- <command>...]     # interactive shell or remote command
tb ssh --print                          # show the ssh command line
tb ssh-config [<device>] >> ~/.ssh/config   # then scp/rsync with the host alias
tb rdp [<device>] [--open | --file box.rdp]
tb vnc [<device>] [--open]
tb password show|reset [<device>] [--wait]
```

`tb ssh` runs your local `ssh` with the device's host, port and user. Everything after `--` is the
remote command; the exit code of `ssh` (and so of the remote command) is tb's exit code.

- **Keys:** the SSH keys of your dashboard account (profile page) are installed on every new device.
  `-i <key>` or the profile's `ssh_identity` adds a specific key; `-o Option=value` passes ssh options.
- **Passwords:** if `sshpass` is installed, tb runs `sshpass -e ssh …` with the device password in the
  environment (never on the command line); ssh still tries keys first. `--password` uses only the
  password, `--no-password` never uses it. Without `sshpass`, on a terminal and with no keys in your
  account, tb prints the password before starting ssh.
- **Host keys:** device ports and names are reused by later devices, so tb keeps a separate
  `known_hosts` file per device (next to the config file) with `StrictHostKeyChecking=accept-new`:
  the key is pinned on first use and checked afterwards, without warnings about other devices.
  `tb rm` removes it.

`tb rdp` and `tb vnc` print address, user and password; `--open` opens the system's RDP client (with the
dashboard's `.rdp` file) or VNC viewer (`vnc://` URL).

## Resizing

`tb resize` changes vCPUs, RAM, disk (grow only) and CPU cap of a device you own (admins: any device).
`--apply auto` (default) applies what the driver can change live and the rest at the next restart;
`next_restart` never interrupts the device, `restart` restarts it now. Plain numbers are MiB for `--ram`
and GiB for `--disk`.

## Sharing

```bash
tb share add [<device>] <user> [--role viewer|user|manager]   # also changes the role
tb share ls [<device>]
tb share rm [<device>] <user>
```

Roles: `viewer` sees the status only, `user` also gets credentials, console and power control, `manager`
may also extend (within the owner's limit), rename, reset the password and handle backups. Only the owner
(and admins) share devices. A recipient can leave a shared device with `tb share rm <device> <own name>`;
shared devices show up in `tb list`, but recipients can't `tb rm` them.

## Backups

```bash
tb backup create [<device>] [--name before-upgrade] [--export[=false]] [--wait]
tb backup list [<device>]
tb backup restore [<device>] <backup> [--yes] [--wait]
tb backup rm [<device>] <backup> [--keep-export]
tb backup schedule [<device>] --every 24h [--keep 7] [--export[=false]]     # --every 0 turns it off
tb backup export [<device>] <backup> [--wait]
```

`<backup>` is a backup ID, ID prefix or name (the newest backup with that name). Backups normally live on
the device's node and die with the device. **Off-node backups** are stored in the dashboard's artifact
storage, belong to you (not to the device) and survive deleting it. Without `--export` the admin's policy
decides whether a backup is also stored off the node; `backup export` stores an existing backup (or retries
a failed export), `backup rm --keep-export` deletes only the copy on the node. Managers of a shared device
may create and export backups; the off-node copy belongs to the device's owner.

```bash
tb backups [--all]                                   # list off-node backups (--all: admins, every user)
tb backup download <off-node backup> [-o <file>|-] [--continue]
tb backup restore-new <off-node backup> [--name] [--node] [--ttl 4h] [--network offline] [--stopped] [--wait]
```

`<off-node backup>` is an ID, ID prefix or name from `tb backups`. `download` saves the backup (tar, or
`tar.zst`) under the server's file name (never overwriting a file), checks its SHA-256 and resumes an
interrupted download with `--continue`; `-o -` writes to stdout. `restore-new` creates a new device from the
backup on a node with the same driver and architecture and prints its ID (`tb wait` waits until it is ready).
Only the backup's owner and admins can download or restore it.

## Personal templates

```bash
tb template save [<device>] --name <name> [--description ...] [--generalize] [--backup <backup>] [--wait]
tb template ls [--all]
tb template rm <template> [--yes]
tb create user:<id> ...                      # or the template ID printed by 'tb template ls'
```

`template save` captures a device you own (or one of its backups with `--backup`) as a personal template
that only runs on nodes with the same driver and architecture. `--generalize` removes machine-specific state
(machine-id, SSH host keys, ...); for Windows run sysprep first. `tb templates` lists the catalog,
`tb template ls` your personal templates (and those admins share with everyone). Deleting a template keeps
devices created from it.

## Admin: moving devices and draining nodes

```bash
tb move [<device>] [--node <node>] [--wait]
tb node drain <node>
tb node undrain <node>
```

`tb move` moves a device to another node (the scheduler picks one without `--node`); the device is stopped
briefly and its address may change. `tb node drain` places no new devices on a node and moves its devices
away, listing the ones that can't be moved (and why); `undrain` reverts it and cancels moves that haven't
started. These commands need an admin account (otherwise: exit code 3).

## Output for scripts

- `--json` prints the API's JSON answer unchanged (also fields tb doesn't know yet), e.g.
  `tb show --json | jq -r .services[0].connect`.
- `--format` renders a device with a [Go template](https://pkg.go.dev/text/template). Fields follow the
  JSON names in Go style (`.ID`, `.Name`, `.Hostname`, `.FQDN`, `.State`, `.Ready`, `.Resources.RAMMB`,
  …) plus `.Host`, `.User`, `.Password` and `(.Service "ssh").Port`:

  ```bash
  tb show --format '{{.Host}} {{(.Service "ssh").Port}} {{.User}}'
  tb list --format '{{.Name}}	{{.State}}'
  ```
- Progress and hints go to stderr, results to stdout.

### Exit codes

| Code | Meaning |
|---|---|
| 0 | Success |
| 1 | Other error (network, server error, aborted) |
| 2 | Usage error or input rejected by the server (`validation`) |
| 3 | Not logged in, invalid token or forbidden |
| 4 | Device, template, node or backup not found |
| 5 | Quota exceeded or no capacity |
| 6 | Conflict (name taken, action not possible in the current state, service missing) |
| 7 | Timed out waiting |
| 8 | The device failed or was deleted while waiting (or a backup/restore failed) |

`tb ssh` exits with the exit code of `ssh`.

## CI

Any CI system:

```bash
export TOSSBOX_URL=https://servers.example.com TOSSBOX_TOKEN=$TOSSBOX_TOKEN
tb create debian-13 --ttl 2h --ram 4G --wait --quiet
trap 'tb rm --yes --ignore-missing' EXIT
tb ssh -- 'sudo apt-get update && sudo apt-get install -y make'
```

GitHub Actions: use the [action](../action/README.md), which also deletes the device when the job ends.

## Development

`tb` lives in `cmd/tb` (main) and `internal/tbcli`. It only uses the documented JSON API, not the
dashboard's internal packages, and only the Go standard library.

- `client.go`: `Client` with one method per endpoint and minimal response types; `--json` prints the raw
  server answer, so new fields need no client change.
- `cli.go`: the command table, flag parsing (flags may follow positional arguments, `--` ends them),
  device resolution and exit codes.
- `cmd_*.go`: the commands.

To add a command for a new endpoint, add a `Client` method, a `cmdXxx(cx *cmdCtx, args []string) error`
function and an entry in the `commands` table (or a subcommand in an existing group like `backup`), and
a test against the fake API in `fake_test.go`.
