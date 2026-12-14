# Tossbox REST API (v1)

Contract between the Go backend (`internal/`) and the React UI (`web/`), and the public API for automation (CI).

General rules:

- Base path: `/api`. JSON in, JSON out (`Content-Type: application/json`), except where noted.
- Times: RFC 3339 strings (UTC). IDs: UUID strings.
- **Auth:** either a session cookie `tossbox_session` (set by `POST /api/auth/login`, HttpOnly, SameSite=Lax), or `Authorization: Bearer <api token>`. Cookie-authenticated, state-changing requests must send the header `X-Tossbox-CSRF: 1` (simple CSRF guard; the UI always sends it).
- **Errors:** non-2xx with body `{"error": "human readable message", "code": "machine_code"}`. Codes include `unauthorized`, `forbidden`, `not_found`, `validation`, `quota_exceeded`, `no_capacity`, `conflict`, `internal`.
- Numbers: `0` or empty list in quota fields means **unlimited / all allowed**.
- Resource units: `ram_mb` (MiB), `storage_gb` (GiB), `cpu_cap_percent` (percent of the node's CPU), `vcpus` (count).

---

## Public

### `GET /api/info`
No auth.
```json
{
  "version": "0.1.0",
  "base_domain": "servers.finnfreitag.com",
  "guacamole_enabled": true,
  "setup_required": false
}
```

---

## Auth and profile

### `POST /api/auth/login`
`{"username": "admin", "password": "..."}` → `200` user object (see `GET /api/auth/me`) and sets the cookie. `401` on bad credentials.

### `POST /api/auth/logout`
→ `204`.

### `GET /api/auth/me`
```json
{
  "id": "uuid",
  "username": "finn",
  "role": "admin",
  "ssh_keys": ["ssh-ed25519 AAAA... finn@laptop"],
  "adb_keys": [],
  "quota": { ...Quota },
  "usage": { ...Usage }
}
```

`GET /api/auth/me` additionally returns, for the caller only:
- `measured`: `{running_devices, memory_used_mb, storage_used_mb, cpu_cores}`, what the caller's devices actually use right now (`usage` is what they reserve).
- `remaining`: quota minus usage per limit (`machines`, `vcpus`, `ram_mb`, `storage_gb`, `phones`, `gpus`), `-1` = unlimited.

### `GET /api/openapi.json`
OpenAPI 3.1 description of this API (no authentication), meant for clients and AI assistants.

### `PUT /api/me/ssh-keys`
`{"ssh_keys": ["ssh-ed25519 ..."]}` → updated user. These keys are added to every new device of the user.

### `PUT /api/me/adb-keys`
`{"adb_keys": ["QAAAA... you@laptop"]}` → updated user. adb public keys (content of `~/.android/adbkey.pub`), copied to every new Android device of the user. Devices with adb authentication only accept these keys.

### `POST /api/me/password`
`{"current_password": "...", "new_password": "..."}` → `204`.

### `GET /api/me/tokens`
`[{"id": "uuid", "name": "gitlab-ci", "created_at": "...", "last_used_at": null, "expires_at": null}]`

### `POST /api/me/tokens`
`{"name": "gitlab-ci", "expires_in_days": 0}` → `201` `{"id": "...", "name": "...", "token": "tbt_..."}`. The plain token is only returned once.

### `DELETE /api/me/tokens/{id}`
→ `204`.

---

## Shared objects

### Quota
```json
{
  "max_machines": 5,
  "max_vcpus": 16,
  "max_ram_mb": 32768,
  "max_storage_gb": 500,
  "max_phones": 1,
  "max_gpus": 0,
  "allowed_drivers": ["libvirt", "lxc"],
  "allowed_templates": [],
  "allowed_license_pools": ["win-retail-pro"],
  "allowed_exposures": ["public", "tailscale", "none"],
  "max_ttl_hours": 0,
  "max_artifact_storage_gb": 0
}
```
`max_artifact_storage_gb`: off-node backups and personal templates of the user (0 = unlimited).

### Usage
```json
{ "machines": 2, "vcpus": 6, "ram_mb": 12288, "storage_gb": 214, "phones": 0, "gpus": 0 }
```

### Resources
```json
{ "vcpus": 4, "cpu_cap_percent": 50, "ram_mb": 8192, "storage_gb": 150 }
```

---

## Templates

### `GET /api/templates`
Templates visible to the current user (filtered by `allowed_templates` and `allowed_drivers`).
```json
[
  {
    "id": "debian-13",
    "name": "Debian 13 (Trixie)",
    "description": "Official Debian cloud image",
    "family": "linux",
    "version": "1",
    "icon": "debian",
    "compatible_drivers": ["libvirt", "docker-qemu"],
    "available_drivers": ["libvirt"],
    "supported_services": ["ssh", "vnc", "http", "https"],
    "default_services": ["ssh"],
    "min_resources": { "vcpus": 1, "cpu_cap_percent": 0, "ram_mb": 512, "storage_gb": 8 },
    "default_resources": { "vcpus": 2, "cpu_cap_percent": 0, "ram_mb": 2048, "storage_gb": 20 },
    "license": false,
    "source": "https://raw.githubusercontent.com/finn-freitag/tb-templates/main/catalog.json",
    "gpu": "",
    "arch": ["arm64", "x86_64"],
    "arch_drivers": { "arm64": ["docker-qemu", "libvirt"], "x86_64": ["docker-qemu", "libvirt"] }
  }
]
```
`available_drivers`: compatible drivers that are enabled on at least one online node (whose architecture the template has an image for) and allowed for the user. `arch`: node architectures the template has images for (`[]` = any); `arch_drivers`: the drivers per architecture (templates can have different images per architecture, see tb-templates `arch_variants`; omitted if the template runs anywhere). Devices are only placed on nodes whose architecture has an image for the driver, and the node gets that architecture's image and params. `default_services` = the global default services (ssh, rdp on; vnc off), filtered to what the template supports. `license: true` for Windows templates.

### `POST /api/templates/reload` (admin)
Re-reads all template sources. → `{"count": 12, "errors": []}`.

---

## Create options

### `GET /api/create-options`
Everything the create-device form needs in one call.
```json
{
  "templates": [ ...Template ],
  "nodes": [
    {
      "id": "uuid", "name": "homelab", "status": "online",
      "drivers": ["libvirt", "lxc"],
      "free": { "vcpus": 0, "cpu_percent": 20, "ram_mb": 8192, "storage_gb": 150 },
      "fixed_slots_free": { "orchard": 0 },
      "license_pools": [ { "name": "win-retail-pro", "type": "retail", "free": 2 } ],
      "host_cores": 12,
      "arch": "x86_64"
    }
  ],
  "license_pools": [ { "name": "win-retail-pro", "type": "retail", "free": 2 } ],
  "quota": { ...Quota },
  "usage": { ...Usage },
  "allowed_exposures": ["public", "tailscale", "none"],
  "driver_services": { "libvirt": ["ssh", "rdp", "vnc", "http", "https"], "lxc": ["ssh", "http", "https"] },
  "driver_features": { "libvirt": { "network_policies": ["internet", "offline"], "gpu": true } },
  "default_ttl_hours": 0,
  "max_ttl_hours": 0,
  "service_catalog": [
    { "name": "ssh", "label": "SSH", "default": true, "desktop_only": false },
    { "name": "rdp", "label": "RDP", "default": true, "desktop_only": true },
    { "name": "vnc", "label": "VNC", "default": false, "desktop_only": true, "warning": "VNC is unencrypted; prefer Guacamole, an SSH tunnel or Tailscale" },
    { "name": "adb", "label": "ADB", "default": true, "desktop_only": false },
    { "name": "http", "label": "HTTP (port 80)", "default": false, "desktop_only": false },
    { "name": "https", "label": "HTTPS (port 443)", "default": false, "desktop_only": false }
  ]
}
```
`driver_services`: union of `services` reported by online nodes per driver (a service is offered only if template **and** driver support it). `license_pools` lists only pools the user may use; `free` is summed over online nodes. Nodes are visible to all users here (name, drivers, free capacity); full node details are admin only.

---

## Devices

### Device object
```json
{
  "id": "uuid",
  "name": "windowsGitlabBuildMachine1",
  "hostname": "windowsgitlabbuildmachine1",
  "fqdn": "windowsgitlabbuildmachine1.servers.finnfreitag.com",
  "owner": { "id": "uuid", "username": "finn" },
  "node": { "id": "uuid", "name": "homelab" },
  "driver": "libvirt",
  "template": { "id": "win11-pro", "name": "Windows 11 Pro", "family": "windows" },
  "resources": { "vcpus": 4, "cpu_cap_percent": 50, "ram_mb": 8192, "storage_gb": 150 },
  "power": "running",
  "state": "provisioning",
  "ready": false,
  "status_message": "Downloading image (42%)",
  "internal_ip": "192.168.122.31",
  "exposure": "public",
  "allowlist": [],
  "services": [
    {
      "name": "ssh", "port": 40000, "internal_port": 22,
      "username": "tossbox", "password": "Zq...24 chars...",
      "connect": "ssh -p 40000 tossbox@windowsgitlabbuildmachine1.servers.finnfreitag.com"
    },
    {
      "name": "rdp", "port": 40001, "internal_port": 3389,
      "username": "tossbox", "password": "...",
      "connect": "windowsgitlabbuildmachine1.servers.finnfreitag.com:40001"
    },
    {
      "name": "http", "port": 40002, "internal_port": 80,
      "connect": "http://windowsgitlabbuildmachine1.servers.finnfreitag.com"
    }
  ],
  "license": { "mode": "pool", "pool": "win-retail-pro" },
  "ttl_hours": 24,
  "expires_at": "2026-11-23T16:00:00Z",
  "created_at": "2026-11-22T16:00:00Z",
  "updated_at": "2026-11-22T16:01:10Z",
  "params": {},
  "network_policy": "internet",
  "gpu": false,
  "usage": { "memory_used_mb": 1536, "storage_used_mb": 2048, "cpu_percent": 12.5, "cpu_cores": 1, "updated_at": "..." },
  "password_reset": { "supported": true, "pending": false },
  "backups": {
    "supported": true,
    "items": [
      { "id": "uuid", "name": "before upgrade", "scheduled": false, "state": "ready", "message": "", "error": "",
        "size_mb": 1830, "created_at": "...", "captured_at": "..." }
    ],
    "schedule": { "interval_hours": 24, "keep": 7, "next_at": "...", "export": true },
    "restore": { "pending": false, "backup_id": "uuid", "error": "" },
    "export_supported": true,
    "export_policy": "optional"
  },
  "resize": {
    "capabilities": { "cpu_ram": true, "cpu_ram_live": false, "disk": true, "disk_live": true },
    "applied": { "vcpus": 4, "cpu_cap_percent": 50, "ram_mb": 8192, "storage_gb": 150 },
    "pending": false, "restart_pending": false, "error": ""
  },
  "move": null,
  "image_capture": true
}
```
- `power`: desired power, `"running" | "stopped"` (the on/off switch).
- `state`: actual state reported by the node: `pending | provisioning | running | stopping | stopped | destroying | destroyed | failed`. `"offline"` when the node is disconnected.
- `services[].password`: plaintext (decrypted for the owner and admins only). License user keys are never returned.
- `backups`: backups of the device, stored on its node (oldest first). `supported` = the node's driver can create and restore backups (libvirt, docker-qemu, lxc, android/redroid). Item `state`: `pending` (requested, the node hasn't started it; stays pending while the node is offline) → `creating` (`message` shows progress) → `ready`, or `failed` (`error`). `captured_at` = when the device state was saved. `scheduled` = made by the schedule. `restore.pending` = a restore of `restore.backup_id` was requested and the node hasn't finished it; `restore.error` = why the last restore failed.
- `backups.items[].export`: the backup's off-node copy in the dashboard's artifact storage, `null` if it only exists on the node: `{"artifact_id", "state": "pending" | "ready" | "failed", "message", "error", "done_bytes", "total_bytes", "size_bytes"}`. `pending` covers waiting and uploading (`message` e.g. "Uploading (42%)"). `export_supported` = the node's driver can export backups (`backup_artifacts`) and storage is configured. `export_policy` is the admin setting (see Settings). `schedule.export` = scheduled backups are exported too. For a device created from an off-node backup, `restore.backup_id` is the off-node backup's id while the restore is pending.
- `resize`: `capabilities` of the device's driver on its node; `applied` = what the device has right now as reported by the node (`null` = not reported yet; `resources` is what was requested); `pending` = the requested resources are applied at the next stop; `restart_pending` = the dashboard stops and starts the device to apply them; `error` = why they aren't (fully) applied.
- `move`: a running move to another node `{"id", "state": "queued" | "exporting" | "restoring", "target": {"id", "name"}, "message"}`, else `null`. While a device moves, power, backups, resize, password reset and "save as template" return `409`.
- `image_capture`: `POST .../save-as-template` works for this device.
- `password_reset`: `supported` = `POST .../reset-password` works for this device (its node's driver can change passwords of running devices). `pending` = the shown password isn't active in the device yet; the node applies it once the device runs. `error` = why applying it failed (the node keeps retrying).

### `GET /api/devices`
Own devices; admins get all devices, and can filter with `?owner=<user id>` or `?all=false`. → `[Device]`.

### `POST /api/devices`
```json
{
  "name": "windowsGitlabBuildMachine1",
  "template_id": "win11-pro",
  "driver": "",
  "node_id": "",
  "resources": { "vcpus": 4, "cpu_cap_percent": 50, "ram_mb": 8192, "storage_gb": 150 },
  "services": ["ssh", "rdp"],
  "exposure": "public",
  "allowlist": [],
  "ttl_hours": 24,
  "license": { "mode": "pool", "pool": "win-retail-pro", "user_key": "" },
  "power": "running",
  "params": {},
  "network_policy": "internet",
  "gpu": false
}
```
- `driver` / `node_id` empty = chosen by the scheduler.
- `network_policy`: `internet` (default; private networks blocked by the node firewall) or `offline` (no outbound traffic, no DNS; the device stays reachable through its services). Only nodes whose driver supports the policy are used.
- `usage` (device views): measured by the node, refreshed at most every 30 s. `cpu_percent` is the share of the whole node (0–100), `cpu_cores` the same in cores. RAM and CPU are 0 while the device isn't running.
- Error responses are `{"error": "...", "code": "..."}`. The message names the relevant values, e.g. `not enough RAM: 8192 MB requested, 4096 MB free of 16384 MB` or `quota exceeded for RAM: 4096 MB requested, 6144 MB of your 8192 MB already used (2048 MB left)`.
- `gpu`: share the node's GPU (VirGL, SR-IOV VF or render node, depending on the driver). Omitted = the template's default (`gpu` param `required`/`recommended`). Counts against `max_gpus`.
- `services` omitted = template default services. Services not supported by template **and** driver → `400 validation`.
- `power` defaults to `"running"`.
- `ttl_hours`: hours counted from creation (`expires_at = created_at + ttl_hours`); `0` = no expiry. The same applies to `PATCH`.
- `exposure` defaults to `"public"`; must be in the user's `allowed_exposures`.
- `license` only for Windows templates; default `{"mode": "none"}`.
- `hostname` is derived from `name` (lowercase, `[a-z0-9-]`, max 63 chars). Must be unique across all users and not reserved → `409 conflict`.

→ `201` Device. Errors: `400 validation`, `403 forbidden` (driver/template/pool/exposure not allowed), `409 conflict`, `422 quota_exceeded`, `503 no_capacity`.

### `GET /api/devices/{id}`
→ Device.

### `PATCH /api/devices/{id}`
Any subset of `{"power": "stopped", "name": "...", "ttl_hours": 48, "allowlist": [...]}` → Device. (`name` changes only the display name; the hostname is fixed.)

### `DELETE /api/devices/{id}`
→ `202` (the device moves to `destroying`; it disappears from lists once the node reports `destroyed`, or immediately if the node was never assigned).

### `GET /api/devices/{id}/rdp`
→ `.rdp` file download (`Content-Type: application/x-rdp`), full address + username.

### `GET /api/devices/{id}/ssh-config`
→ `text/plain` OpenSSH config snippet (`Host <hostname>` block).

### `POST /api/devices/{id}/reset-password`
No body. Generates a new random password for the device's user and its SSH/RDP/VNC services → Device (with the new password and `password_reset.pending: true` until the node reports it active). Linux and Windows VMs (libvirt) change it through the QEMU guest agent, containers (lxc) with `chpasswd`; browser devices are restarted (the browser session is lost). `409 conflict` if the device's driver can't do this.

### `POST /api/devices/{id}/backups`
Optional body `{"name": "before upgrade", "export": true}` (name ≤ 64 characters). `export`: also store the backup off the node (omitted = the admin's `backup_export` default; `forced` rejects `false` with `403`; `409` if the driver can't export). Exported backups count against `max_artifact_storage_gb`. → `202` Device with the new backup in state `pending`. The node saves the device's disk (libvirt: the VM's overlay disk; docker-qemu/redroid: the device directory; lxc: an Incus snapshot). A running device is paused/frozen while that happens, so the backup is consistent like after a power cut; UEFI variables and TPM state of libvirt VMs are not included. At most 10 manual backups per device (`422 quota_exceeded`). `409 conflict` if the driver can't create backups.

### `DELETE /api/devices/{id}/backups/{backup}`
→ Device. The node deletes the backup's data. Its off-node copy is deleted as well unless `?keep_export=true` (then it stays under `GET /api/backups`). `409` while the device is being restored from it.

### `POST /api/devices/{id}/backups/{backup}/export`
No body → `202` Device. Stores an existing `ready` backup off the node, or retries a `failed` export (the node gets a fresh upload token). `409` if it is already exported or being exported.

### `POST /api/devices/{id}/backups/{backup}/restore`
No body → `202` Device with `backups.restore.pending: true`. The node powers the device off, replaces its disk with the backup and starts it again if its power is on; everything changed since the backup is lost. If the password was reset after the backup, the node applies the current password again once the device is up. `409` if the backup isn't `ready` or a restore is already pending.

### `PUT /api/devices/{id}/backup-schedule`
Body `{"interval_hours": 24, "keep": 7, "export": true}` → Device. `export` (optional, default per admin policy): scheduled backups are stored off the node too; when the schedule prunes a backup, its off-node copy goes as well. Creates a backup every `interval_hours` (1–720, `0` = off; the first one after one interval) and keeps the newest `keep` (1–30, default 7) scheduled backups; older and failed scheduled backups are deleted. Manual backups are never deleted by the schedule. While a scheduled backup is still pending (e.g. node offline) no new one is requested.

### `POST /api/devices/{id}/resize`
Body: any of `{"vcpus": 4, "ram_mb": 8192, "storage_gb": 200, "cpu_cap_percent": 0, "apply": "auto"}` → Device. Checks the template minimums, that storage only grows (`400`), the owner's quota (`422`), the node's free capacity without the device itself (`503 no_capacity`) and the driver's `resize` capabilities (`409` if it can't change that at all). If the device is running and the driver can't apply the change live: `apply: "auto"` (default) → `409` with an explanation; `"next_restart"` → accepted, the node applies it the next time the device stops (`resize.pending`); `"restart"` → the dashboard stops the device and starts it again once it is stopped. GPUs can't be changed. Growing the partition inside the guest is the guest's job (cloud-init does it at boot).

### `POST /api/devices/{id}/save-as-template`
`{"name": "My dev box", "description": "", "generalize": true, "backup_id": "uuid (optional)"}` → `202` personal template (see below) in state `capturing`. The node copies the device's current disks (or the given `ready` local backup), generalizes the copy if asked (machine-id, SSH host keys, cloud-init state, logs; Windows: run sysprep in the guest first), converts and uploads it. A running device keeps running (it is paused briefly); stop it first for a clean image. The template belongs to the caller; it counts against `max_artifact_storage_gb`. `409` if the driver can't capture images (`image_capture`).

### `POST /api/devices/{id}/move` (admin)
Optional body `{"node_id": "uuid"}` (omitted = the scheduler picks a node) → `202` Move. See [Moves and draining](#moves-and-draining-admin).

### `POST /api/devices/{id}/guacamole`
Optional body `{"service": "rdp"}` (default: rdp, else vnc, else ssh). → `{"url": "https://guacamole.servers.finnfreitag.com/#/?data=..."}`. `404` if Guacamole isn't configured.

---

## Off-node backups

Backups stored in the dashboard's artifact storage (`TOSSBOX_ARTIFACTS_BACKEND`). They survive deleting their device (and node).

### Off-node backup object
```json
{
  "id": "uuid", "name": "before upgrade", "owner": { "id": "uuid", "username": "finn" },
  "state": "ready", "message": "", "error": "", "done_bytes": 0, "total_bytes": 0,
  "size_bytes": 1932735283, "content_size_bytes": 4294967296, "sha256": "…", "compression": "zstd",
  "driver": "libvirt", "backend": "", "arch": "x86_64",
  "device": { "id": "uuid", "name": "devbox", "hostname": "devbox", "exists": false },
  "template": { "id": "debian-13", "name": "Debian 13", "family": "linux" },
  "resources": { "vcpus": 2, "cpu_cap_percent": 0, "ram_mb": 4096, "storage_gb": 40 },
  "min_storage_gb": 40, "created_at": "...", "completed_at": "...", "captured_at": "...", "expires_at": null
}
```
`expires_at`: when a backup of a deleted device is deleted automatically (`orphan_backup_retention_days`).

### `GET /api/backups`
Own off-node backups; admins: `?all=true` or `?owner=<user id>`. → `[OffNodeBackup]`.
### `GET /api/backups/{id}` → OffNodeBackup
### `PATCH /api/backups/{id}`
`{"name": "..."}` → OffNodeBackup.
### `DELETE /api/backups/{id}`
→ `204`. `409` while a device is being restored from it.
### `GET /api/backups/{id}/download`
Owner or admin. Streams the payload from the storage with `Content-Disposition: attachment; filename="<hostname>-<date>.tar[.zst]"`, `Content-Length`, `X-Content-SHA256`. `Range: bytes=N-` resumes (`206`). The payload is the backup as the node's driver wrote it: a tar archive, zstd-compressed as a whole when `compression` is `zstd` (`zstd -d < file.tar.zst | tar -x`). The first entry `manifest.json` describes the device (driver, arch, template, firmware parameters, file list); `data/` holds the driver's files, e.g. qcow2 disk images plus UEFI variables and TPM state for libvirt VMs. To get at the files of a qcow2 disk: `qemu-nbd` or `guestmount`.
### `POST /api/backups/{id}/restore`
Optional body `{"name": "devbox restored", "node_id": "uuid", "resources": {...}, "services": [...], "exposure": "public", "allowlist": [], "ttl_hours": 0, "power": "running", "network_policy": "internet"}` → `201` Device. Creates a **new** device from the backup on a node with the same driver (`backup_artifacts`), arch and backend; quotas and placement as for `POST /api/devices` (resources default to the original's, storage at least `min_storage_gb`). The device has the original's user and password (applied again by drivers with password reset) and is `provisioning` until the node restored it; failures show in `backups.restore.error`.

---

## Personal templates

### Template object
```json
{
  "id": "uuid", "template_id": "user:uuid", "name": "My dev box", "description": "",
  "owner": { "id": "uuid", "username": "finn" }, "state": "ready", "message": "", "error": "", "shared": false,
  "based_on": { "id": "debian-13", "name": "Debian 13" }, "driver": "libvirt", "arch": "x86_64", "family": "linux",
  "generalized": true, "min_storage_gb": 40, "default_resources": { "vcpus": 2, "cpu_cap_percent": 0, "ram_mb": 4096, "storage_gb": 40 },
  "size_bytes": 1932735283, "done_bytes": 0, "total_bytes": 0, "created_at": "..."
}
```
`state`: `capturing` → `ready` or `failed`. Ready templates appear in `GET /api/templates` and `GET /api/create-options` with `id` = `template_id` (`"user:<uuid>"`) and `source` `"user"` (own) or `"shared"`; create devices with `POST /api/devices {"template_id": "user:<uuid>", ...}`. They run on nodes with the same driver (with `image_capture`) and arch. The allowed-templates quota applies to `based_on`.

### `GET /api/user-templates`
Own and shared templates; admins `?all=true` for all. → `[Template]`.
### `GET /api/user-templates/{id}` → Template
### `PATCH /api/user-templates/{id}`
Owner or admin: `{"name": "...", "description": "..."}`; admins also `{"shared": true}` (offer it to all users). → Template.
### `DELETE /api/user-templates/{id}`
Owner or admin → `204`. Deletes the template and its image; cancels a running capture. `409` while devices are still being created from it (downloading the image). Existing devices keep working.

---

## Moves and draining (admin)

Moving a device: its node stops it and makes a final backup that is uploaded to the dashboard; the target node creates the device from it with the same id, hostname, ports and password; once it runs there (or is restored, if it was off) the gateway routes to the target and the source deletes its copy. On failure the target's copy is deleted and the device is powered on again on the source. Only drivers with `backup_artifacts` can move; devices with a license pool key, physical phones (`usb-phone`) and Macs (`orchard`) can't. Progress is persistent: a dashboard restart continues where it stopped.

### Move object
```json
{
  "id": "uuid", "device": { "id": "uuid", "name": "devbox" }, "owner": { "id": "uuid", "username": "finn" },
  "source": { "id": "uuid", "name": "homelab" }, "target": { "id": "uuid", "name": "rack2" },
  "state": "exporting", "drain": false, "message": "Source: Uploading (42%)", "error": "",
  "done_bytes": 0, "total_bytes": 0, "created_at": "...", "updated_at": "..."
}
```
`state`: `queued` (at most 2 moves run per source node) → `exporting` → `restoring` → `done`, or `failed` / `cancelled` (rolled back; `error` says why).

### `GET /api/moves`
Running moves and moves of the last 7 days, `?node=<id>` for one node (source or target). → `[Move]`.
### `POST /api/moves/{id}/cancel`
→ Move (`cancelled`, rolled back). `409` if it already finished.
### `POST /api/nodes/{id}/drain`
→ `202` Drain status. Marks the node `draining` (no new devices are placed on it) and queues a move for every movable device, to nodes chosen by the scheduler.
### `GET /api/nodes/{id}/drain`
```json
{ "node": Node, "moves": [Move], "unmovable": [ { "device": { "id": "uuid", "name": "phone" }, "owner": {...}, "driver": "usb-phone", "reason": "..." } ] }
```
`unmovable`: devices still on the node that are not being moved, with the reason (driver can't move, no target with matching driver/arch/capacity, last move failed, ...). Delete them or recreate them from their template.
### `POST /api/nodes/{id}/undrain`
→ Drain status. The node takes new devices again; queued moves of the drain are cancelled, running ones finish.

---

## Nodes (admin)

### Node object
```json
{
  "id": "uuid",
  "name": "homelab",
  "address": "100.64.0.12",
  "status": "online",
  "agent_version": "0.1.0",
  "last_seen": "2026-11-22T16:00:00Z",
  "enrolled": true,
  "capabilities": {
    "arch": "x86_64", "os": "linux", "host_cores": 12, "host_ram_mb": 65536, "host_storage_gb": 1800,
    "limits": { "ram_mb": 16384, "cpu_percent": 70, "storage_gb": 300 },
    "drivers": [ { "name": "libvirt", "families": ["linux", "windows"], "services": ["ssh","rdp","vnc","http","https"], "backends": [], "fixed_slots": 0, "healthy": true, "message": "", "physical_devices": [] } ],
    "license_pools": [ { "name": "win-retail-pro", "type": "retail", "total": 3, "in_use": 1 } ]
  },
  "allocated": { "vcpus": 6, "cpu_percent": 50, "ram_mb": 8192, "storage_gb": 150, "devices": 2 },
  "usage": { "ram_used_mb": 6100, "cpu_used_percent": 12.5, "storage_used_gb": 31, "host_ram_used_mb": 21000, "host_storage_used_gb": 722, "host_storage_total_gb": 914 },
  "draining": false
}
```
Driver capabilities additionally contain `password_reset`, `backups`, `backup_artifacts` (export backups, restore them on other nodes, moves), `image_capture` (save as template) and `resize` (`{"cpu_ram", "cpu_ram_live", "disk", "disk_live"}`). `draining`: no new devices are placed on the node.
`usage` comes from the agent heartbeat (every 15 s) and is measured, not allocated: `ram_used_mb` is the memory running devices really use (docker stats, libvirt QEMU RSS, Incus state); `cpu_used_percent` is whole-host CPU; `storage_used_gb` is the disk devices really occupy; `host_*` cover the whole host (including non-Tossbox workloads) and the filesystem of the agent's data dir.
`status`: `pending` (not enrolled yet) | `online` | `offline`.

### `GET /api/nodes` → `[Node]`
### `GET /api/nodes/{id}` → Node
### `POST /api/nodes`
`{"name": "homelab", "address": "100.64.0.12"}` → `201` `{"node": Node, "enrollment_token": "tb1.<fp>.<secret>", "grpc_endpoint": "dashboard.example.com:7443"}`.
`address` is where the **gateway** reaches the node's forwarded ports (e.g. its Tailscale IP).
### `PATCH /api/nodes/{id}` → `{"name": "...", "address": "..."}` → Node
### `POST /api/nodes/{id}/token`
Revokes the node's certificate and issues a new enrollment token → same shape as `POST /api/nodes`.
### `DELETE /api/nodes/{id}`
Only if the node has no devices (`409` otherwise) → `204`.

---

## Users (admin)

### User object
Same as `GET /api/auth/me` plus `"created_at"`.

### `GET /api/users` → `[User]`
### `POST /api/users`
`{"username": "...", "password": "...", "role": "user", "quota": {...}}` → `201` User.
### `PATCH /api/users/{id}`
Any subset of `{"password": "...", "role": "...", "quota": {...}}` → User.
### `DELETE /api/users/{id}`
`409` if the user still owns devices, off-node backups or personal templates → `204`.

---

## Settings (admin)

### `GET /api/settings`
```json
{
  "overcommit_ram": false,
  "ram_overcommit_ratio": 1.0,
  "overcommit_cpu": true,
  "cpu_overcommit_ratio": 4.0,
  "storage_accounting": "provisioned",
  "stopped_keeps_reservation": true,
  "default_services": ["ssh", "rdp"],
  "password_length": 24,
  "default_ttl_hours": 0,
  "api_requires_ttl": true,
  "public_vnc_allowed": true,
  "public_adb_allowed": false,
  "backup_export": "optional",
  "orphan_backup_retention_days": 0
}
```
`backup_export`: off-node copies of backups are `optional` (users choose, off by default), `default` (on unless users turn them off) or `forced`. `orphan_backup_retention_days`: off-node backups of deleted devices are deleted that many days after the device (`0` = kept until deleted).
### `PUT /api/settings`
Full or partial object → settings. `password_length` must be ≥ 20.

---

## Server-sent events

### `GET /api/events`
`text/event-stream`. Events: `device` (data: Device JSON), `device_deleted` (data: `{"id": "..."}`), `node` (data: Node JSON, admin only), and failure notices for the device owner (and admins) with data `{"device_id", "device_name", "id", "error"}`: `backup_failed`, `export_failed`, `capture_failed`, `move_failed`, plus `move_finished`. The UI uses this to update lists live; it re-fetches on reconnect.
