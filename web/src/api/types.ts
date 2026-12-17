// Types mirroring tossbox/docs/API.md (the contract). Keep in sync.
import type { BackupExport, BackupExportPolicy, DeviceMove, DeviceResize, ResizeCapabilities } from './artifacts'

export type Role = 'admin' | 'user'
export type Family = 'linux' | 'bsd' | 'windows' | 'android' | 'macos' | 'ios' | 'chromeos' | 'browser'
export type NetworkPolicy = 'internet' | 'offline'
export type ServiceName = 'ssh' | 'rdp' | 'vnc' | 'adb' | 'http' | 'https'
export type Exposure = 'public' | 'tailscale' | 'none'
export type Power = 'running' | 'stopped'
export type DeviceState =
  | 'pending'
  | 'provisioning'
  | 'running'
  | 'stopping'
  | 'stopped'
  | 'destroying'
  | 'destroyed'
  | 'failed'
  | 'offline'
export type LicenseMode = 'none' | 'user_key' | 'pool'
export type NodeStatus = 'pending' | 'online' | 'offline'

export interface ApiErrorBody {
  error: string
  code: string
  /** 409 no_capacity: what could be stopped to make room. */
  preemption?: Preemption
}

export interface Info {
  version: string
  base_domain: string
  guacamole_enabled: boolean
  setup_required: boolean
  /** false = only single sign-on. */
  password_login?: boolean
  oidc?: { enabled: boolean; button_label: string }
}

export interface Quota {
  max_machines: number
  max_vcpus: number
  max_ram_mb: number
  max_storage_gb: number
  max_phones: number
  max_gpus: number
  allowed_drivers: string[]
  allowed_templates: string[]
  allowed_license_pools: string[]
  allowed_exposures: Exposure[]
  max_ttl_hours: number
  /** Off-node backups and personal templates, GB (0 = unlimited). */
  max_artifact_storage_gb?: number
}

export interface Usage {
  machines: number
  vcpus: number
  ram_mb: number
  storage_gb: number
  phones: number
  gpus: number
}

export interface Resources {
  vcpus: number
  cpu_cap_percent: number
  ram_mb: number
  storage_gb: number
}

export interface User {
  id: string
  username: string
  role: Role
  ssh_keys: string[]
  adb_keys: string[]
  quota: Quota
  usage: Usage
  created_at?: string
  email?: string
  /** Can log in with a local password (false for users created by single sign-on). */
  has_password?: boolean
  /** Has a linked single sign-on identity. */
  sso?: boolean
  measured?: { running_devices: number; memory_used_mb: number; storage_used_mb: number; cpu_cores: number }
}

export interface ApiToken {
  id: string
  name: string
  created_at: string
  last_used_at: string | null
  expires_at: string | null
}

export interface CreatedToken {
  id: string
  name: string
  token: string
}

export interface Template {
  id: string
  name: string
  description: string
  family: Family
  version: string
  icon: string
  compatible_drivers: string[]
  available_drivers: string[]
  supported_services: ServiceName[]
  default_services: ServiceName[]
  min_resources: Resources
  default_resources: Resources
  license: boolean
  source: string
  /** "required", "recommended" or "" */
  gpu?: string
  /** Node architectures with images (empty = any) */
  arch?: string[]
  /** Drivers per architecture (absent = same drivers everywhere) */
  arch_drivers?: Record<string, string[]>
}

export interface LicensePoolSummary {
  name: string
  type: string
  free: number
}

export interface NodeFree {
  vcpus: number
  cpu_percent: number
  ram_mb: number
  storage_gb: number
}

export interface CreateOptionNode {
  id: string
  name: string
  status: NodeStatus
  drivers: string[]
  free: NodeFree
  fixed_slots_free: Record<string, number>
  license_pools: LicensePoolSummary[]
  host_cores: number
  /** x86_64, arm64; "" = unknown */
  arch?: string
}

export interface ServiceCatalogEntry {
  name: ServiceName
  label: string
  default: boolean
  desktop_only: boolean
  warning?: string
}

export interface CreateOptions {
  templates: Template[]
  nodes: CreateOptionNode[]
  license_pools: LicensePoolSummary[]
  quota: Quota
  usage: Usage
  allowed_exposures: Exposure[]
  /** Services per driver, reported by online nodes. */
  driver_services?: Record<string, ServiceName[]>
  default_ttl_hours: number
  max_ttl_hours: number
  service_catalog: ServiceCatalogEntry[]
  /** Optional features per driver, reported by online nodes. */
  driver_features?: Record<string, { network_policies: NetworkPolicy[]; gpu: boolean; gpu_families?: string[] | null }>
}

export interface DeviceService {
  name: ServiceName
  port: number
  internal_port: number
  username?: string
  password?: string
  connect: string
}

/** Priority of a device or folder: decides what is stopped when a node lacks RAM. */
export type Priority = 'low' | 'normal' | 'high' | 'critical'
export const PRIORITIES: Priority[] = ['low', 'normal', 'high', 'critical']

/** A folder as shown with a device (recipients only get the name). */
export interface FolderRef {
  id?: string
  name: string
  color?: string
}

export interface Folder {
  id: string
  owner: { id: string; username: string }
  name: string
  /** "#rrggbb" or empty. */
  color: string
  /** Default priority of the folder's devices (null = none). */
  priority: Priority | null
  sort_order: number
  devices: number
}

export interface FolderRequest {
  name?: string
  color?: string
  /** "" = none. */
  priority?: Priority | ''
  sort_order?: number
}

/** A running device that could be stopped to make room (409 no_capacity). */
export interface PreemptCandidate {
  id: string
  name: string
  hostname: string
  owner: { id: string; username: string }
  priority: Priority
  ram_mb: number
  vcpus: number
  since: string
}

export interface Preemption {
  possible: boolean
  node?: { id: string; name: string }
  candidates: PreemptCandidate[]
  freed_ram_mb: number
}

export interface Device {
  id: string
  name: string
  hostname: string
  fqdn: string
  owner: { id: string; username: string }
  node: { id: string; name: string } | null
  driver: string
  template: { id: string; name: string; family: Family }
  resources: Resources
  power: Power
  state: DeviceState
  ready: boolean
  status_message: string
  internal_ip: string
  exposure: Exposure
  allowlist: string[]
  services: DeviceService[]
  license: { mode: LicenseMode; pool?: string }
  ttl_hours: number
  expires_at: string | null
  created_at: string
  updated_at: string
  params: Record<string, string>
  network_policy: NetworkPolicy
  gpu: boolean
  /** Measured usage reported by the node. */
  usage?: { memory_used_mb: number; storage_used_mb: number; cpu_percent: number; cpu_cores: number; updated_at: string | null }
  /** Password reset: possible for this device; new password not yet active in it; why applying it failed. */
  password_reset?: { supported: boolean; pending: boolean; error?: string }
  /** Backups stored on the device's node, the schedule and the last restore. */
  backups?: DeviceBackups
  /** Applied vs. requested resources and what the driver can change. */
  resize?: DeviceResize
  /** Running move to another node. */
  move?: DeviceMove | null
  /** "Save as template" is possible. */
  image_capture?: boolean
  /** The caller's role on the device. */
  access?: DeviceAccess
  /** The device belongs to someone else and is shared with the caller. */
  shared?: boolean
  /** Only for the owner and admins. */
  shares?: DeviceShare[]
  /** The owner's TTL limit (0 = none). */
  max_ttl_hours?: number
  /** Folder (recipients only get the name), tags and priority. */
  folder: FolderRef | null
  tags: string[]
  /** The device's own priority (null = from its folder, else normal). */
  priority: Priority | null
  effective_priority: Priority
  /** Stopped to make room for another device. */
  preempted: { at: string; reason: string } | null
  /** Starts when the devices stopped for it have shut down. */
  start_pending: { since: string; deadline: string } | null
}

export type ShareRole = 'viewer' | 'user' | 'manager'
export type DeviceAccess = 'owner' | 'admin' | ShareRole

export interface DeviceShare {
  user_id: string
  username: string
  role: ShareRole
  created_at: string
}

export type ChannelType = 'webhook' | 'ntfy' | 'email'

export interface NotificationChannel {
  id: string
  name: string
  type: ChannelType
  global: boolean
  config: Record<string, string>
  has_secret: boolean
  events: string[]
  enabled: boolean
  created_at: string
  last_sent_at: string | null
  last_error: string
}

export interface ChannelRequest {
  name?: string
  type?: ChannelType
  config?: Record<string, string>
  /** "" removes the secret, undefined keeps it. */
  secret?: string
  events?: string[]
  enabled?: boolean
}

export interface NotificationSettings {
  expiry_lead_minutes: number
  events: string[]
  email_available: boolean
  links_available: boolean
}

export type BackupState = 'pending' | 'creating' | 'ready' | 'failed'

export interface DeviceBackup {
  id: string
  name: string
  /** Created by the schedule (pruned to schedule.keep). */
  scheduled: boolean
  state: BackupState
  /** Progress while creating. */
  message: string
  error: string
  size_mb: number
  /** When it was requested. */
  created_at: string
  /** When the device state was captured (once the node made it). */
  captured_at: string | null
  /** Off-node copy (null = only on the node). */
  export?: BackupExport | null
}

export interface DeviceBackups {
  supported: boolean
  /** Backups can also be stored off the node. */
  export_supported?: boolean
  /** The admin setting for off-node backups. */
  export_policy?: BackupExportPolicy
  /** Oldest first. */
  items: DeviceBackup[]
  schedule: { interval_hours: number; keep: number; next_at: string | null; export?: boolean }
  restore: { pending: boolean; backup_id?: string; error?: string }
}

export interface CreateDeviceRequest {
  name: string
  template_id: string
  driver?: string
  node_id?: string
  resources: Resources
  services?: ServiceName[]
  exposure?: Exposure
  allowlist?: string[]
  ttl_hours?: number
  license?: { mode: LicenseMode; pool?: string; user_key?: string }
  power?: Power
  params?: Record<string, string>
  network_policy?: NetworkPolicy
  gpu?: boolean
  folder_id?: string
  tags?: string[]
  priority?: Priority
  /** Stop running devices with a lower priority if no node has room. */
  preempt?: boolean
}

export interface PatchDeviceRequest {
  power?: Power
  name?: string
  ttl_hours?: number
  allowlist?: string[]
  tags?: string[]
  /** "" = none. */
  folder_id?: string
  /** "" = inherit from the folder. */
  priority?: Priority | ''
  preempt?: boolean
}

export interface DriverCapabilities {
  name: string
  families: string[]
  services: string[]
  backends: string[]
  network_policies?: string[]
  gpu_mode?: string
  gpu_slots?: number
  fixed_slots: number
  healthy: boolean
  message: string
  physical_devices: { serial: string; family: string; model: string; available: boolean }[]
  backups?: boolean
  backup_artifacts?: boolean
  image_capture?: boolean
  resize?: ResizeCapabilities
}

export interface NodeCapabilities {
  arch: string
  os: string
  host_cores: number
  host_ram_mb: number
  host_storage_gb: number
  limits: { ram_mb: number; cpu_percent: number; storage_gb: number }
  drivers: DriverCapabilities[]
  license_pools: { name: string; type: string; total: number; in_use: number }[]
}

export interface Node {
  id: string
  name: string
  address: string
  status: NodeStatus
  /** No new devices are placed on the node. */
  draining?: boolean
  agent_version: string
  last_seen: string | null
  enrolled: boolean
  capabilities: NodeCapabilities | null
  /** Running devices count for RAM and CPU; stopped ones only for storage. */
  allocated: { vcpus: number; cpu_percent: number; ram_mb: number; storage_gb: number; devices: number; stopped_ram_mb?: number }
  /** The node's own RAM overcommit ratio (null = the global setting). */
  ram_overcommit?: number | null
  ram?: NodeRam
  /** Live values from the agent's heartbeat (every 15 s). */
  usage: {
    ram_used_mb: number // measured memory of running devices
    cpu_used_percent: number // whole host
    storage_used_gb: number // disk actually used by devices
    host_ram_used_mb?: number
    host_storage_used_gb?: number
    host_storage_total_gb?: number
  } | null
}

export interface NodeRam {
  limit_mb: number
  /** The ratio in effect (1 = none). */
  overcommit: number
  overcommit_own: number | null
  /** limit x overcommit: what running devices may reserve. */
  allocatable_mb: number
  allocated_mb: number
  stopped_mb: number
  /** Measured by the node. */
  measured_mb: number
  host_used_mb: number
  host_total_mb: number
}

export interface NodeEnrollment {
  node: Node
  enrollment_token: string
  grpc_endpoint: string
}

export interface Settings {
  overcommit_ram: boolean
  ram_overcommit_ratio: number
  overcommit_cpu: boolean
  cpu_overcommit_ratio: number
  storage_accounting: 'provisioned' | 'actual'
  default_services: ServiceName[]
  password_length: number
  default_ttl_hours: number
  api_requires_ttl: boolean
  public_vnc_allowed: boolean
  public_adb_allowed: boolean
  /** Store backups off the node: optional, default (on unless turned off) or forced. */
  backup_export?: BackupExportPolicy
  /** Off-node backups of deleted devices are deleted after this many days (0 = keep). */
  orphan_backup_retention_days?: number
  notify_block_private_targets?: boolean
  new_user_quota?: Quota
  /** Starting a device may also stop lower-priority devices of other users. */
  cross_user_preemption?: boolean
  /** Stop the lowest-priority device of a node whose host RAM stays above the threshold. */
  memory_shedding?: boolean
  memory_shed_threshold_percent?: number
}

export interface CreateUserRequest {
  username: string
  password: string
  role: Role
  quota: Quota
  email?: string
}

export interface PatchUserRequest {
  password?: string
  role?: Role
  quota?: Quota
  email?: string
}

export interface ReloadResult {
  count: number
  errors: string[]
}

export const ALL_SERVICES: ServiceName[] = ['ssh', 'rdp', 'vnc', 'adb', 'http', 'https']
export const ALL_EXPOSURES: Exposure[] = ['public', 'tailscale', 'none']
export const ALL_DRIVERS = ['libvirt', 'docker-qemu', 'lxc', 'incus-vm', 'proxmox', 'hyperv', 'microvm', 'android', 'orchard', 'usb-phone']

export const emptyQuota = (): Quota => ({
  max_machines: 0,
  max_vcpus: 0,
  max_ram_mb: 0,
  max_storage_gb: 0,
  max_phones: 0,
  max_gpus: 0,
  allowed_drivers: [],
  allowed_templates: [],
  allowed_license_pools: [],
  allowed_exposures: [],
  max_ttl_hours: 0,
})
