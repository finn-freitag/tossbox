# Tossbox GitHub Action

Creates a throwaway [Tossbox](../README.md) device for a job – a Linux VM or container, a Windows box,
an Android device, … – waits until it is ready, gives you its connection details and **deletes it when
the job ends**, also when the job fails or is cancelled.

```yaml
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4

      - id: box
        uses: finn-freitag/tossbox/action@v1.0.0   # a release tag
        with:
          url: https://servers.example.com
          token: ${{ secrets.TOSSBOX_TOKEN }}
          template: debian-13
          ttl: 2h
          ram: 4G

      - name: Test on the device
        run: |
          sudo apt-get install -y sshpass          # for password logins (see below)
          tar czf - . | tb ssh -- 'mkdir -p src && tar xzf - -C src'
          tb ssh -- 'cd src && make test'
          echo "ran on ${{ steps.box.outputs.host }}, port ${{ steps.box.outputs.ssh-port }}"
```

After the action, `tb` is on the `PATH` and `TOSSBOX_URL` and `TOSSBOX_CONFIG` are set. The API token is **not**
passed on to later steps by default (every later step, including third-party actions, could read it). To run
`tb ssh`, `tb show`, `tb backup create`, … without naming the device, either give just those steps the token:

```yaml
      - run: tb ssh -- make test
        env:
          TOSSBOX_TOKEN: ${{ secrets.TOSSBOX_TOKEN }}
```

or opt in with `export-env: true` to export `TOSSBOX_TOKEN` to all later steps of the job. Prefer a dedicated
Tossbox user with a small quota for CI tokens. See [docs/CLI.md](../docs/CLI.md).

## Inputs

| Input | Default | Description |
|---|---|---|
| `url` | (required) | Dashboard URL |
| `token` | (required) | API token – keep it in a secret |
| `template` | (required) | Template ID (`tb templates`) |
| `name` | `<template>-<random>` | Device name; the hostname is derived from it and must be unique |
| `ttl` | `2h` | Lifetime (`90m`, `4h`, `1d`). The safety net if the cleanup can't run |
| `vcpus`, `ram`, `disk` | template default | Resources, e.g. `ram: 4G`, `disk: 40G` |
| `node` | scheduler | Node name or ID |
| `network` | `internet` | `offline` blocks outbound traffic |
| `services` | template default | Comma-separated: `ssh,rdp,vnc,adb,http,https` |
| `params` | | Template parameters, one `key=value` per line |
| `wait` | `true` | Wait until the device is ready |
| `timeout` | `20m` | Maximum time to wait |
| `cleanup` | `true` | Delete the device when the job ends. `false` keeps it until its TTL ends |
| `export-env` | `false` | Also export `TOSSBOX_TOKEN` to all later steps (`TOSSBOX_URL` and `TOSSBOX_CONFIG` are always exported). Opt-in: later steps, including third-party actions, can read it |
| `tb-version` | action tag, else `latest` | tb release to download, or `source` to build tb from the action's source with Go |
| `tb-path` | | Use an existing tb binary |

## Outputs

| Output | Description |
|---|---|
| `device-id`, `name`, `hostname` | The device |
| `host` | Host to connect to (FQDN; the gateway/node address for `tailscale`/`none` exposure) |
| `ssh-port`, `ssh-command` | SSH port and a ready-made `ssh -p … user@host` (empty without SSH) |
| `user`, `password` | Login of the device; the password is masked in logs |
| `device-json` | The full device object (contains the password) |
| `tb-path` | Path of the tb binary |

## Logging in to the device

- **Password:** install `sshpass` on the runner (`sudo apt-get install -y sshpass`); `tb ssh` then logs in
  with the device password (passed via the environment). Or use the `user`/`password` outputs yourself.
- **Key:** add a public key to the dashboard account of the token (Profile page → SSH keys); it is
  installed on every new device. Put the private key in a secret, write it to a file and use
  `tb ssh -i key`.

## Cleanup

The action is a JavaScript action with a `post` step (`post-if: always()`), so the device is deleted
after the job's last step whether the job succeeded, failed or was cancelled. If the deletion fails, the
step logs a warning and the device disappears when its `ttl` ends – keep the TTL short.

To keep a device for debugging, set `cleanup: false` and delete it yourself, e.g. only on success:

```yaml
      - if: success()
        run: tb rm --yes ${{ steps.box.outputs.device-id }}
```

*Why a JavaScript action and not a composite one:* composite actions have no post steps, so every
workflow would need its own `if: always()` cleanup step, and forgetting it leaks devices until their TTL
ends. The action uses only Node.js built-ins (no `node_modules`, nothing to bundle).

## Where tb comes from

By default the action downloads the `tb` release matching its own tag (`uses: …/action@v1.2.3` →
release `v1.2.3`; branches and SHAs use the latest release) and verifies it against the release's
`SHA256SUMS`. If that fails – or with `tb-version: source` – it builds `tb` from the action's checkout with
the Go toolchain on the runner; add `actions/setup-go` first if the runner has no Go:

```yaml
      - uses: actions/setup-go@v5
        with:
          go-version: stable
      - uses: finn-freitag/tossbox/action@main
        with:
          tb-version: source
          # ...
```

## Development

`node --test action/` runs the unit tests of the helpers in `lib.js`. The `action-e2e` workflow
(manual, needs the secrets `TOSSBOX_URL` and `TOSSBOX_TOKEN`) runs the action against a real dashboard.
