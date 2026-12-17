// In-memory fake backend for `VITE_MOCK=1` (UI development without the Go server).
import { ApiError } from './client'
import type {
  ApiToken,
  Folder,
  Preemption,
  Priority,
  NotificationChannel,
  ShareRole,
  CreateDeviceRequest,
  Device,
  DeviceBackup,
  Node,
  ServiceName,
  Settings,
  Template,
  User,
} from './types'
import { emptyQuota } from './types'
import { slug } from '../util'

const BASE = 'servers.example.com'
const now = () => new Date().toISOString()
const uid = () => crypto.randomUUID()
const pw = () =>
  Array.from(crypto.getRandomValues(new Uint8Array(24)), (b) =>
    'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789-_.'.charAt(b % 59),
  ).join('')

const PORTS: Record<ServiceName, number> = { ssh: 22, rdp: 3389, vnc: 5900, adb: 5555, http: 80, https: 443 }

const me: User = {
  id: 'u-admin',
  username: 'finn',
  role: 'admin',
  ssh_keys: ['ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleKeyOnly finn@laptop'],
  adb_keys: [],
  quota: { ...emptyQuota(), max_machines: 10, max_ram_mb: 65536 },
  usage: { machines: 0, vcpus: 0, ram_mb: 0, storage_gb: 0, phones: 0, gpus: 0 },
  created_at: now(),
}

const users: User[] = [
  me,
  {
    id: 'u-2',
    username: 'ci-bot',
    role: 'user',
    ssh_keys: [],
    adb_keys: [],
    quota: { ...emptyQuota(), max_machines: 3, allowed_drivers: ['libvirt'], allowed_exposures: ['none', 'tailscale'], max_ttl_hours: 24 },
    usage: { machines: 0, vcpus: 0, ram_mb: 0, storage_gb: 0, phones: 0, gpus: 0 },
    created_at: now(),
  },
]

const res = (vcpus: number, ram_mb: number, storage_gb: number) => ({ vcpus, cpu_cap_percent: 0, ram_mb, storage_gb })

const templates: Template[] = [
  t('debian-13', 'Debian 13 (Trixie)', 'linux', ['libvirt', 'docker-qemu'], ['libvirt'], ['ssh', 'vnc', 'http', 'https'], res(1, 512, 8), res(2, 2048, 20)),
  t('ubuntu-24.04', 'Ubuntu 24.04 LTS', 'linux', ['libvirt', 'lxc'], ['libvirt', 'lxc'], ['ssh', 'vnc', 'http', 'https'], res(1, 1024, 10), res(2, 2048, 20)),
  { ...t('win11-pro', 'Windows 11 Pro', 'windows', ['libvirt', 'docker-qemu'], ['libvirt'], ['ssh', 'rdp', 'vnc', 'http', 'https'], res(2, 4096, 64), res(4, 8192, 80)), license: true },
  t('android-15', 'Android 15', 'android', ['android'], ['android'], ['adb', 'vnc'], res(2, 2048, 8), res(2, 4096, 16)),
  t('macos-tahoe', 'macOS Tahoe', 'macos', ['orchard'], [], ['ssh', 'vnc'], res(4, 8192, 60), res(4, 8192, 80)),
]

function t(
  id: string,
  name: string,
  family: Template['family'],
  compatible: string[],
  available: string[],
  services: ServiceName[],
  min: Template['min_resources'],
  def: Template['default_resources'],
): Template {
  return {
    id,
    name,
    description: `Mock template ${name}`,
    family,
    version: '1',
    icon: family,
    compatible_drivers: compatible,
    available_drivers: available,
    supported_services: services,
    default_services: services.filter((s) => s === 'ssh' || s === 'rdp' || s === 'adb'),
    min_resources: min,
    default_resources: def,
    license: false,
    source: 'mock',
  }
}

const nodes: Node[] = [
  {
    id: 'n-1',
    name: 'homelab',
    address: '100.64.0.12',
    status: 'online',
    agent_version: '0.1.0',
    last_seen: now(),
    enrolled: true,
    capabilities: {
      arch: 'x86_64',
      os: 'linux',
      host_cores: 12,
      host_ram_mb: 65536,
      host_storage_gb: 1800,
      limits: { ram_mb: 16384, cpu_percent: 70, storage_gb: 300 },
      drivers: [
        { name: 'libvirt', families: ['linux', 'windows'], services: ['ssh', 'rdp', 'vnc', 'http', 'https'], backends: [], fixed_slots: 0, healthy: true, message: '', physical_devices: [] },
        { name: 'lxc', families: ['linux'], services: ['ssh', 'http', 'https'], backends: [], fixed_slots: 0, healthy: true, message: '', physical_devices: [] },
        { name: 'incus-vm', families: ['linux', 'bsd'], services: ['ssh', 'rdp', 'http', 'https'], backends: [], fixed_slots: 0, healthy: true, message: '', physical_devices: [] },
        { name: 'android', families: ['android'], services: ['adb', 'vnc'], backends: ['redroid'], fixed_slots: 0, healthy: false, message: 'docker socket not found', physical_devices: [] },
      ],
      license_pools: [{ name: 'win-retail-pro', type: 'retail', total: 3, in_use: 1 }],
    },
    allocated: { vcpus: 0, cpu_percent: 0, ram_mb: 0, storage_gb: 0, devices: 0 },
    usage: { ram_used_mb: 3420, cpu_used_percent: 23.4, storage_used_gb: 41, host_ram_used_mb: 21500, host_storage_used_gb: 722, host_storage_total_gb: 914 },
  },
  {
    id: 'n-2',
    name: 'mac-mini',
    address: '100.64.0.20',
    status: 'offline',
    agent_version: '0.1.0',
    last_seen: new Date(Date.now() - 3600_000).toISOString(),
    enrolled: true,
    capabilities: {
      arch: 'arm64',
      os: 'darwin',
      host_cores: 8,
      host_ram_mb: 16384,
      host_storage_gb: 460,
      limits: { ram_mb: 0, cpu_percent: 0, storage_gb: 0 },
      drivers: [{ name: 'orchard', families: ['macos'], services: ['ssh', 'vnc'], backends: [], fixed_slots: 2, healthy: true, message: '', physical_devices: [] }],
      license_pools: [],
    },
    allocated: { vcpus: 0, cpu_percent: 0, ram_mb: 0, storage_gb: 0, devices: 0 },
    usage: null,
  },
]

let settings: Settings = {
  overcommit_ram: false,
  ram_overcommit_ratio: 1,
  overcommit_cpu: true,
  cpu_overcommit_ratio: 4,
  storage_accounting: 'provisioned',
  cross_user_preemption: false,
  memory_shedding: false,
  memory_shed_threshold_percent: 95,
  default_services: ['ssh', 'rdp'],
  password_length: 24,
  default_ttl_hours: 0,
  api_requires_ttl: true,
  public_vnc_allowed: true,
  public_adb_allowed: false,
}

const PRIO_RANK: Record<Priority, number> = { low: 0, normal: 1, high: 2, critical: 3 }
const folders: Folder[] = [
  { id: 'f-1', owner: { id: me.id, username: me.username }, name: 'build & test', color: '#3b82f6', priority: 'low', sort_order: 0, devices: 0 },
  { id: 'f-2', owner: { id: me.id, username: me.username }, name: 'single service prod', color: '#16a34a', priority: 'high', sort_order: 1, devices: 0 },
]

/** The device's priority: its own, else the folder's, else normal. */
function effectivePriority(d: Pick<Device, 'priority' | 'folder'>): Priority {
  return d.priority ?? folders.find((f) => f.id === d.folder?.id)?.priority ?? 'normal'
}

function setFolder(d: Device, id: string) {
  const f = folders.find((x) => x.id === id)
  d.folder = f ? { id: f.id, name: f.name, color: f.color } : null
  d.effective_priority = effectivePriority(d)
}

/** Running devices on the node that a start of priority prio could stop to free ram_mb (lowest priority first). */
function preemptionFor(d: Device, ramNeeded: number): Preemption {
  const prio = PRIO_RANK[d.effective_priority]
  const running = devices
    .filter((x) => x !== d && x.node?.id === d.node?.id && x.power === 'running' && PRIO_RANK[x.effective_priority] < prio)
    .sort((a, b) => PRIO_RANK[a.effective_priority] - PRIO_RANK[b.effective_priority] || b.created_at.localeCompare(a.created_at))
  let freed = 0
  const picked: Device[] = []
  for (const x of running) {
    if (freed >= ramNeeded) break
    picked.push(x)
    freed += x.resources.ram_mb
  }
  return {
    possible: freed >= ramNeeded,
    node: d.node ?? undefined,
    freed_ram_mb: freed,
    candidates: picked.map((x) => ({
      id: x.id,
      name: x.name,
      hostname: x.hostname,
      owner: x.owner,
      priority: x.effective_priority,
      ram_mb: x.resources.ram_mb,
      vcpus: x.resources.vcpus,
      since: x.updated_at,
    })),
  }
}

/** RAM the node's running devices reserve (stopped ones don't count). */
function nodeRunningRam(nodeId: string | undefined): number {
  return devices.filter((x) => x.node?.id === nodeId && (x.power === 'running' || x.start_pending)).reduce((a, x) => a + x.resources.ram_mb, 0)
}

function nodeAllocatable(nodeId: string | undefined): number {
  const n = nodes.find((x) => x.id === nodeId)
  const limit = n?.capabilities?.limits.ram_mb || n?.capabilities?.host_ram_mb || 0
  return limit * (n?.ram_overcommit ?? (settings.overcommit_ram ? settings.ram_overcommit_ratio : 1))
}

const tokens: ApiToken[] = [{ id: 'tk-1', name: 'gitlab-ci', created_at: now(), last_used_at: null, expires_at: null }]
const devices: Device[] = []

function makeDevice(req: CreateDeviceRequest): Device {
  const tpl = templates.find((x) => x.id === req.template_id)
  if (!tpl) throw new ApiError(400, { error: 'unknown template', code: 'validation' })
  const hostname = slug(req.name)
  if (!hostname) throw new ApiError(400, { error: 'name is required', code: 'validation' })
  if (devices.some((d) => d.hostname === hostname))
    throw new ApiError(409, { error: `hostname "${hostname}" is already taken`, code: 'conflict' })
  const driver = req.driver || tpl.available_drivers[0]
  if (!driver) throw new ApiError(503, { error: 'no online node can run this template', code: 'no_capacity' })
  const node = nodes.find((n) => n.id === req.node_id) ?? nodes.find((n) => n.status === 'online')!
  const fqdn = `${hostname}.${BASE}`
  let port = 40000 + devices.reduce((a, d) => a + d.services.length, 0)
  const password = pw()
  const services = (req.services ?? tpl.default_services).map((name) => {
    const p = port++
    const user = name === 'http' || name === 'https' || name === 'adb' ? undefined : 'tossbox'
    const connect =
      name === 'ssh'
        ? `ssh -p ${p} tossbox@${fqdn}`
        : name === 'http'
          ? `http://${fqdn}`
          : name === 'https'
            ? `https://${fqdn}`
            : name === 'adb'
              ? `adb connect ${fqdn}:${p}`
              : `${fqdn}:${p}`
    return { name, port: p, internal_port: PORTS[name], username: user, password: user ? password : undefined, connect }
  })
  const ttl = req.ttl_hours ?? 0
  return {
    id: uid(),
    name: req.name,
    hostname,
    fqdn,
    owner: { id: me.id, username: me.username },
    node: { id: node.id, name: node.name },
    driver,
    template: { id: tpl.id, name: tpl.name, family: tpl.family },
    resources: req.resources,
    folder: null,
    tags: req.tags ?? [],
    priority: req.priority ?? null,
    effective_priority: 'normal',
    preempted: null,
    start_pending: null,
    power: req.power ?? 'running',
    state: 'provisioning',
    ready: false,
    status_message: 'Downloading image (0%)',
    internal_ip: '',
    exposure: req.exposure ?? 'public',
    allowlist: req.allowlist ?? [],
    services,
    license: req.license ?? { mode: 'none' },
    ttl_hours: ttl,
    access: 'owner',
    shared: false,
    shares: [],
    max_ttl_hours: me.quota.max_ttl_hours,
    expires_at: ttl ? new Date(Date.now() + ttl * 3600_000).toISOString() : null,
    created_at: now(),
    updated_at: now(),
    params: req.params ?? {},
    network_policy: req.network_policy ?? 'internet',
    gpu: !!req.gpu,
    password_reset: { supported: services.some((s) => s.password) && driver !== 'docker-qemu' && driver !== 'android', pending: false },
    backups: {
      supported: driver !== 'browser' && driver !== 'orchard' && driver !== 'usb-phone',
      items: [],
      schedule: { interval_hours: 0, keep: 0, next_at: null },
      restore: { pending: false },
    },
  }
}

// Simulated node-side backup creation (pending -> creating with progress -> ready).
function mockCreateBackup(d: Device, name: string, scheduled = false) {
  const b: DeviceBackup = { id: uid(), name, scheduled, state: 'pending', message: '', error: '', size_mb: 0, created_at: now(), captured_at: null }
  d.backups!.items.push(b)
  let pct = -20
  const timer = setInterval(() => {
    if (!devices.includes(d) || !d.backups!.items.includes(b)) return clearInterval(timer)
    pct += 20
    if (pct === 0) {
      b.state = 'creating'
      b.captured_at = now()
      b.message = d.state === 'running' ? 'Pausing device' : 'Copying disk (0%)'
    } else if (pct < 100) b.message = `Copying disk (${pct}%)`
    else {
      b.state = 'ready'
      b.message = ''
      b.size_mb = 600 + Math.round(Math.random() * 3000)
      clearInterval(timer)
    }
    d.updated_at = now()
    emit('device', d)
  }, 900)
  return b
}

// Simulated provisioning progress, broadcast to the mock event stream.
type Listener = (event: string, data: unknown) => void
const listeners = new Set<Listener>()
export function mockSubscribe(fn: Listener) {
  listeners.add(fn)
  return () => listeners.delete(fn)
}
const emit = (event: string, data: unknown) => listeners.forEach((l) => l(event, data))

function simulate(d: Device) {
  let pct = 0
  const timer = setInterval(() => {
    if (!devices.includes(d)) return clearInterval(timer)
    pct += 25
    if (pct < 100) {
      d.status_message = `Downloading image (${pct}%)`
    } else if (pct === 100) {
      d.status_message = 'Booting'
    } else {
      d.state = d.power === 'running' ? 'running' : 'stopped'
      d.ready = d.power === 'running'
      d.status_message = ''
      d.internal_ip = '192.168.122.' + (20 + devices.indexOf(d))
      clearInterval(timer)
    }
    d.updated_at = now()
    emit('device', d)
  }, 900)
}

/** Stops a running device because another one needs its RAM. */
function mockPreempt(d: Device, reason: string) {
  d.power = 'stopped'
  d.state = 'stopped'
  d.ready = false
  d.preempted = { at: now(), reason }
  d.updated_at = now()
  emit('device', d)
}

/** The start waiting for preempted devices completes once they have shut down. */
function startAfterPreemption(d: Device) {
  if (!devices.includes(d) || !d.start_pending) return
  d.start_pending = null
  d.preempted = null
  d.power = 'running'
  d.state = 'running'
  d.ready = true
  d.updated_at = now()
  emit('device', d)
}

const delay = () => new Promise((r) => setTimeout(r, 150))

function recomputeUsage() {
  const mine = devices.filter((d) => d.owner.id === me.id)
  // vCPUs and RAM count running devices only; machines and storage all.
  const on = mine.filter((d) => d.power === 'running' || d.start_pending)
  me.usage = {
    machines: mine.length,
    vcpus: on.reduce((a, d) => a + d.resources.vcpus, 0),
    ram_mb: on.reduce((a, d) => a + d.resources.ram_mb, 0),
    storage_gb: mine.reduce((a, d) => a + d.resources.storage_gb, 0),
    phones: 0,
    gpus: 0,
  }
  for (const n of nodes) {
    const on = devices.filter((d) => d.node?.id === n.id)
    const running = on.filter((d) => d.power === 'running' || d.start_pending)
    n.allocated = {
      vcpus: running.reduce((a, d) => a + d.resources.vcpus, 0),
      cpu_percent: running.reduce((a, d) => a + d.resources.cpu_cap_percent, 0),
      ram_mb: running.reduce((a, d) => a + d.resources.ram_mb, 0),
      stopped_ram_mb: on.filter((d) => !running.includes(d)).reduce((a, d) => a + d.resources.ram_mb, 0),
      storage_gb: on.reduce((a, d) => a + d.resources.storage_gb, 0),
      devices: on.length,
    }
    const limit = n.capabilities?.limits.ram_mb || n.capabilities?.host_ram_mb || 0
    const ratio = n.ram_overcommit ?? (settings.overcommit_ram ? settings.ram_overcommit_ratio : 1)
    n.ram = {
      limit_mb: limit,
      overcommit: ratio,
      overcommit_own: n.ram_overcommit ?? null,
      allocatable_mb: limit * ratio,
      allocated_mb: n.allocated.ram_mb,
      stopped_mb: n.allocated.stopped_ram_mb ?? 0,
      measured_mb: n.usage?.ram_used_mb ?? 0,
      host_used_mb: n.usage?.host_ram_used_mb ?? 0,
      host_total_mb: n.capabilities?.host_ram_mb ?? 0,
    }
  }
}

const notifySettings = {
  expiry_lead_minutes: 60,
  events: ['device.expiring', 'device.ready', 'device.expired', 'device.deleted', 'device.failed', 'backup.created', 'backup.failed', 'backup.export_failed', 'template.ready', 'template.failed', 'device.moved', 'device.move_failed', 'device.preempted', 'device.start_failed', 'node.offline', 'node.online'],
  email_available: true,
  links_available: true,
}
const myChannels: NotificationChannel[] = []
const globalChannels: NotificationChannel[] = []

export async function mockRequest<T>(method: string, fullPath: string, body?: unknown): Promise<T> {
  await delay()
  const path = fullPath.split('?')[0]
  const b = (body ?? {}) as Record<string, unknown>
  const r = (v: unknown) => structuredClone(v) as T
  const notFound = () => {
    throw new ApiError(404, { error: 'not found', code: 'not_found' })
  }
  let m: RegExpMatchArray | null

  if (path === '/info')
    return r({
      version: '0.1.0-mock',
      base_domain: BASE,
      guacamole_enabled: true,
      setup_required: false,
      password_login: true,
      oidc: { enabled: true, button_label: 'Sign in with SSO (mock)' },
    })
  if (path === '/me/notification-settings') {
    if (method === 'PUT') notifySettings.expiry_lead_minutes = Number(b.expiry_lead_minutes)
    return r(notifySettings)
  }
  if ((m = path.match(/^(\/me)?\/notification-channels(?:\/([^/]+))?(\/test)?$/))) {
    const global = !m[1]
    const list = global ? globalChannels : myChannels
    if (!m[2]) {
      if (method === 'GET') return r(list)
      const c: NotificationChannel = {
        id: uid(), name: String(b.name), type: b.type as NotificationChannel['type'], global, config: (b.config ?? {}) as Record<string, string>,
        has_secret: !!b.secret, events: (b.events as string[]) ?? notifySettings.events, enabled: true, created_at: now(), last_sent_at: null, last_error: '',
      }
      list.push(c)
      return r(c)
    }
    const i = list.findIndex((x) => x.id === m![2])
    if (i < 0) notFound()
    if (m[3]) {
      list[i].last_sent_at = now()
      return r(list[i])
    }
    if (method === 'DELETE') {
      list.splice(i, 1)
      return undefined as T
    }
    const c = list[i]
    if (b.name !== undefined) c.name = String(b.name)
    if (b.config) c.config = b.config as Record<string, string>
    if (b.events) c.events = b.events as string[]
    if (b.enabled !== undefined) c.enabled = !!b.enabled
    if (b.secret !== undefined) c.has_secret = !!b.secret
    return r(c)
  }
  if (path === '/auth/login') return r(me)
  if (path === '/auth/logout') return undefined as T
  if (path === '/auth/me') return r(me)
  if (path === '/me/ssh-keys') {
    me.ssh_keys = b.ssh_keys as string[]
    return r(me)
  }
  if (path === '/me/adb-keys') {
    me.adb_keys = b.adb_keys as string[]
    return r(me)
  }
  if (path === '/me/password') return undefined as T
  if (path === '/me/tokens' && method === 'GET') return r(tokens)
  if (path === '/me/tokens' && method === 'POST') {
    const tk = { id: uid(), name: String(b.name), created_at: now(), last_used_at: null, expires_at: null }
    tokens.push(tk)
    return r({ id: tk.id, name: tk.name, token: 'tbt_' + pw() + pw() })
  }
  if ((m = path.match(/^\/me\/tokens\/(.+)$/))) {
    tokens.splice(tokens.findIndex((x) => x.id === m![1]), 1)
    return undefined as T
  }
  if (path === '/templates') return r(templates)
  if (path === '/templates/reload') return r({ count: templates.length, errors: [] })
  if (path === '/create-options') {
    recomputeUsage()
    return r({
      templates,
      nodes: nodes.map((n) => ({
        id: n.id,
        name: n.name,
        status: n.status,
        drivers: n.capabilities?.drivers.map((d) => d.name) ?? [],
        free: {
          vcpus: 0,
          cpu_percent: Math.max(0, (n.capabilities?.limits.cpu_percent || 100) - n.allocated.cpu_percent),
          ram_mb: Math.max(0, (n.capabilities?.limits.ram_mb || n.capabilities?.host_ram_mb || 0) - n.allocated.ram_mb),
          storage_gb: Math.max(0, (n.capabilities?.limits.storage_gb || n.capabilities?.host_storage_gb || 0) - n.allocated.storage_gb),
        },
        fixed_slots_free: n.name === 'mac-mini' ? { orchard: 2 } : {},
        license_pools: n.capabilities?.license_pools.map((p) => ({ name: p.name, type: p.type, free: p.total - p.in_use })) ?? [],
        host_cores: n.capabilities?.host_cores ?? 0,
        arch: n.capabilities?.arch ?? '',
      })),
      license_pools: [{ name: 'win-retail-pro', type: 'retail', free: 2 }],
      quota: me.quota,
      usage: me.usage,
      allowed_exposures: ['public', 'tailscale', 'none'],
      driver_features: {
        libvirt: { network_policies: ['internet', 'offline'], gpu: true },
        lxc: { network_policies: ['internet', 'offline'], gpu: true },
        'docker-qemu': { network_policies: ['internet', 'offline'], gpu: true },
      },
      default_ttl_hours: settings.default_ttl_hours,
      max_ttl_hours: me.quota.max_ttl_hours,
      service_catalog: [
        { name: 'ssh', label: 'SSH', default: true, desktop_only: false },
        { name: 'rdp', label: 'RDP', default: true, desktop_only: true },
        { name: 'vnc', label: 'VNC', default: false, desktop_only: true, warning: 'VNC is unencrypted; prefer Guacamole, an SSH tunnel or Tailscale' },
        { name: 'adb', label: 'ADB', default: true, desktop_only: false },
        { name: 'http', label: 'HTTP (port 80)', default: false, desktop_only: false },
        { name: 'https', label: 'HTTPS (port 443)', default: false, desktop_only: false },
      ],
    })
  }
  if (path === '/folders' && method === 'GET') {
    for (const f of folders) f.devices = devices.filter((d) => d.folder?.id === f.id).length
    return r([...folders].sort((a, b) => a.sort_order - b.sort_order))
  }
  if (path === '/folders' && method === 'POST') {
    const name = String(b.name ?? '').trim()
    if (!name) throw new ApiError(400, { error: 'name is required (max 64 characters)', code: 'validation' })
    if (folders.some((f) => f.name.toLowerCase() === name.toLowerCase()))
      throw new ApiError(409, { error: `a folder named "${name}" already exists`, code: 'conflict' })
    const f: Folder = { id: uid(), owner: { id: me.id, username: me.username }, name, color: String(b.color ?? ''), priority: (b.priority || null) as Priority | null, sort_order: Number(b.sort_order ?? folders.length), devices: 0 }
    folders.push(f)
    return r(f)
  }
  if ((m = path.match(/^\/folders\/([^/]+)$/))) {
    const f = folders.find((x) => x.id === m![1]) ?? notFound()!
    if (method === 'DELETE') {
      folders.splice(folders.indexOf(f), 1)
      for (const d of devices) if (d.folder?.id === f.id) (d.folder = null), (d.effective_priority = effectivePriority(d))
      return undefined as T
    }
    if (b.name !== undefined) f.name = String(b.name)
    if (b.color !== undefined) f.color = String(b.color)
    if (b.priority !== undefined) f.priority = (b.priority || null) as Priority | null
    if (b.sort_order !== undefined) f.sort_order = Number(b.sort_order)
    for (const d of devices) if (d.folder?.id === f.id) (d.folder = { id: f.id, name: f.name, color: f.color }), (d.effective_priority = effectivePriority(d))
    return r(f)
  }
  if (path === '/devices' && method === 'GET') return r(devices)
  if (path === '/devices' && method === 'POST') {
    const req = body as CreateDeviceRequest
    const d = makeDevice(req)
    if (req.folder_id) setFolder(d, req.folder_id)
    d.effective_priority = effectivePriority(d)
    // Not enough RAM on the node: offer to stop lower-priority devices (409), or do it with preempt.
    const free = nodeAllocatable(d.node?.id) - nodeRunningRam(d.node?.id)
    if (d.power === 'running' && d.resources.ram_mb > free) {
      const offer = preemptionFor(d, d.resources.ram_mb - free)
      if (!req.preempt || !offer.possible)
        throw new ApiError(409, {
          error: `the node ${d.node?.name} has no room for ${d.name}${offer.possible ? '; stopping lower-priority devices would make room' : ''}`,
          code: 'no_capacity',
          preemption: offer,
        })
      for (const c of offer.candidates) mockPreempt(devices.find((x) => x.id === c.id)!, `stopped to make room for ${d.name}`)
      d.power = 'stopped'
      d.start_pending = { since: now(), deadline: new Date(Date.now() + 300_000).toISOString() }
      setTimeout(() => startAfterPreemption(d), 2500)
    }
    devices.push(d)
    recomputeUsage()
    simulate(d)
    return r(d)
  }
  if ((m = path.match(/^\/devices\/([^/]+)\/backups$/)) && method === 'POST') {
    const d = devices.find((x) => x.id === m![1]) ?? notFound()!
    if (!d.backups?.supported) throw new ApiError(409, { error: `the ${d.driver} driver on this device's node cannot back up devices`, code: 'conflict' })
    mockCreateBackup(d, ((body as { name?: string })?.name ?? '').trim())
    return r(d)
  }
  if ((m = path.match(/^\/devices\/([^/]+)\/backups\/([^/]+)\/restore$/)) && method === 'POST') {
    const d = devices.find((x) => x.id === m![1]) ?? notFound()!
    const b = d.backups!.items.find((x) => x.id === m![2]) ?? notFound()!
    if (b.state !== 'ready') throw new ApiError(409, { error: `the backup is ${b.state}, only ready backups can be restored`, code: 'conflict' })
    if (d.backups!.restore.pending) throw new ApiError(409, { error: 'the device is already being restored', code: 'conflict' })
    d.backups!.restore = { pending: true, backup_id: b.id }
    const wasOn = d.power === 'running'
    d.state = 'provisioning'
    d.ready = false
    d.status_message = 'Powering off'
    const steps = ['Restoring disk (30%)', 'Restoring disk (70%)', 'Booting']
    let i = 0
    const timer = setInterval(() => {
      if (!devices.includes(d)) return clearInterval(timer)
      if (i < steps.length) d.status_message = steps[i++]
      else {
        d.backups!.restore = { pending: false, backup_id: b.id }
        d.state = wasOn ? 'running' : 'stopped'
        d.ready = wasOn
        d.status_message = ''
        clearInterval(timer)
      }
      d.updated_at = now()
      emit('device', d)
    }, 1200)
    return r(d)
  }
  if ((m = path.match(/^\/devices\/([^/]+)\/backups\/([^/]+)$/)) && method === 'DELETE') {
    const d = devices.find((x) => x.id === m![1]) ?? notFound()!
    if (!d.backups!.items.some((x) => x.id === m![2])) notFound()
    if (d.backups!.restore.pending && d.backups!.restore.backup_id === m![2])
      throw new ApiError(409, { error: 'the device is being restored from this backup', code: 'conflict' })
    d.backups!.items = d.backups!.items.filter((x) => x.id !== m![2])
    return r(d)
  }
  if ((m = path.match(/^\/devices\/([^/]+)\/backup-schedule$/)) && method === 'PUT') {
    const d = devices.find((x) => x.id === m![1]) ?? notFound()!
    const req = body as { interval_hours: number; keep: number }
    if (req.keep < 0 || req.keep > 30) throw new ApiError(400, { error: 'keep must be between 1 and 30', code: 'validation' })
    const h = req.interval_hours
    d.backups!.schedule = h
      ? { interval_hours: h, keep: req.keep || 7, next_at: new Date(Date.now() + h * 3600_000).toISOString() }
      : { interval_hours: 0, keep: 0, next_at: null }
    return r(d)
  }
  if ((m = path.match(/^\/devices\/([^/]+)\/extend$/)) && method === 'POST') {
    const d = devices.find((x) => x.id === m![1]) ?? notFound()!
    if (!d.expires_at) throw new ApiError(409, { error: "the device doesn't expire", code: 'conflict' })
    d.ttl_hours += Number(b.hours)
    d.expires_at = new Date(new Date(d.created_at).getTime() + d.ttl_hours * 3600_000).toISOString()
    emit('device', d)
    return r(d)
  }
  if ((m = path.match(/^\/devices\/([^/]+)\/shares(?:\/([^/]+))?$/))) {
    const d = devices.find((x) => x.id === m![1]) ?? notFound()!
    d.shares ??= []
    if (method === 'POST') {
      const u = users.find((x) => x.username === b.username)
      if (!u) throw new ApiError(404, { error: `user "${String(b.username)}" not found`, code: 'not_found' })
      d.shares = [...d.shares.filter((x) => x.user_id !== u.id), { user_id: u.id, username: u.username, role: b.role as ShareRole, created_at: now() }]
    }
    if (method === 'DELETE') {
      d.shares = d.shares.filter((x) => x.user_id !== m![2])
      return undefined as T
    }
    return r(d.shares)
  }
  if ((m = path.match(/^\/devices\/([^/]+)\/guacamole$/))) return r({ url: 'https://guacamole.' + BASE + '/#/?data=mock' })
  if ((m = path.match(/^\/devices\/([^/]+)\/reset-password$/)) && method === 'POST') {
    const d = devices.find((x) => x.id === m![1]) ?? notFound()!
    if (!d.password_reset?.supported)
      throw new ApiError(409, { error: `the ${d.driver} driver on this device's node cannot change passwords of existing devices`, code: 'conflict' })
    const password = pw()
    d.services = d.services.map((s) => (s.password ? { ...s, password } : s))
    d.password_reset = { supported: true, pending: true }
    d.updated_at = now()
    // The node applies it once the device runs.
    const apply = setInterval(() => {
      if (!devices.includes(d)) return clearInterval(apply)
      if (d.state !== 'running' || !d.ready) return
      d.password_reset = { supported: true, pending: false }
      d.updated_at = now()
      emit('device', d)
      clearInterval(apply)
    }, 2500)
    return r(d)
  }
  if ((m = path.match(/^\/devices\/([^/]+)$/))) {
    const d = devices.find((x) => x.id === m![1]) ?? notFound()!
    if (method === 'GET') return r(d)
    if (method === 'PATCH') {
      if (b.name !== undefined) d.name = String(b.name)
      if (b.ttl_hours !== undefined) d.ttl_hours = Number(b.ttl_hours)
      if (b.allowlist !== undefined) d.allowlist = b.allowlist as string[]
      if (b.tags !== undefined) d.tags = (b.tags as string[]).map((t) => t.toLowerCase())
      if (b.folder_id !== undefined) setFolder(d, String(b.folder_id))
      if (b.priority !== undefined) {
        d.priority = (b.priority || null) as Priority | null
        d.effective_priority = effectivePriority(d)
      }
      if (b.power === 'running' && d.power === 'stopped' && !d.start_pending) {
        const free = nodeAllocatable(d.node?.id) - nodeRunningRam(d.node?.id)
        if (d.resources.ram_mb > free) {
          const offer = preemptionFor(d, d.resources.ram_mb - free)
          if (!b.preempt || !offer.possible)
            throw new ApiError(409, {
              error: `the node ${d.node?.name} can't start ${d.name}: not enough RAM${offer.possible ? '; stopping lower-priority devices would make room' : ''}`,
              code: 'no_capacity',
              preemption: offer,
            })
          for (const c of offer.candidates) mockPreempt(devices.find((x) => x.id === c.id)!, `stopped to make room for ${d.name}`)
          d.start_pending = { since: now(), deadline: new Date(Date.now() + 300_000).toISOString() }
          setTimeout(() => startAfterPreemption(d), 2500)
        } else {
          d.power = 'running'
          d.state = 'running'
          d.ready = true
          d.preempted = null
        }
      } else if (b.power) {
        d.power = b.power as Device['power']
        d.state = d.power === 'running' ? 'running' : 'stopped'
        d.ready = d.power === 'running'
        d.start_pending = null
      }
      d.updated_at = now()
      emit('device', d)
      return r(d)
    }
    if (method === 'DELETE') {
      d.state = 'destroying'
      emit('device', d)
      setTimeout(() => {
        devices.splice(devices.indexOf(d), 1)
        recomputeUsage()
        emit('device_deleted', { id: d.id })
      }, 1200)
      return undefined as T
    }
  }
  // Off-node backups, personal templates and moves: empty in the mock.
  if (path === '/backups' && method === 'GET') return r([])
  if (path === '/user-templates' && method === 'GET') return r([])
  if (path === '/moves' && method === 'GET') return r([])
  if ((m = path.match(/^\/nodes\/([^/]+)\/drain$/)) && method === 'GET') {
    const n = nodes.find((x) => x.id === m![1]) ?? notFound()
    return r({ node: n, moves: [], unmovable: [] })
  }
  if (path === '/nodes' && method === 'GET') {
    recomputeUsage()
    return r(nodes)
  }
  if (path === '/nodes' && method === 'POST') {
    const n: Node = {
      id: uid(),
      name: String(b.name),
      address: String(b.address),
      status: 'pending',
      agent_version: '',
      last_seen: null,
      enrolled: false,
      capabilities: null,
      allocated: { vcpus: 0, cpu_percent: 0, ram_mb: 0, storage_gb: 0, devices: 0 },
      usage: null,
    }
    nodes.push(n)
    return r({ node: n, enrollment_token: 'tb1.' + 'ab12'.repeat(16) + '.' + pw(), grpc_endpoint: 'dashboard.example.com:7443' })
  }
  if ((m = path.match(/^\/nodes\/([^/]+)\/token$/))) {
    const n = nodes.find((x) => x.id === m![1]) ?? notFound()!
    return r({ node: n, enrollment_token: 'tb1.' + 'cd34'.repeat(16) + '.' + pw(), grpc_endpoint: 'dashboard.example.com:7443' })
  }
  if ((m = path.match(/^\/nodes\/([^/]+)$/))) {
    const i = nodes.findIndex((x) => x.id === m![1])
    if (i < 0) notFound()
    if (method === 'DELETE') {
      if (devices.some((d) => d.node?.id === nodes[i].id))
        throw new ApiError(409, { error: 'node still has devices', code: 'conflict' })
      nodes.splice(i, 1)
      return undefined as T
    }
    if (method === 'PATCH') {
      Object.assign(nodes[i], b)
      recomputeUsage()
    }
    return r(nodes[i])
  }
  if (path === '/users' && method === 'GET') return r(users)
  if (path === '/users' && method === 'POST') {
    const u: User = {
      id: uid(),
      username: String(b.username),
      role: b.role as User['role'],
      ssh_keys: [],
      adb_keys: [],
      quota: b.quota as User['quota'],
      usage: { machines: 0, vcpus: 0, ram_mb: 0, storage_gb: 0, phones: 0, gpus: 0 },
      created_at: now(),
    }
    users.push(u)
    return r(u)
  }
  if ((m = path.match(/^\/users\/([^/]+)$/))) {
    const i = users.findIndex((x) => x.id === m![1])
    if (i < 0) notFound()
    if (method === 'DELETE') {
      users.splice(i, 1)
      return undefined as T
    }
    if (b.role) users[i].role = b.role as User['role']
    if (b.quota) users[i].quota = b.quota as User['quota']
    return r(users[i])
  }
  if (path === '/settings' && method === 'GET') return r(settings)
  if (path === '/settings' && method === 'PUT') {
    settings = { ...settings, ...(b as Partial<Settings>) }
    return r(settings)
  }
  return notFound()!
}
