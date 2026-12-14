// Off-node backups, personal templates, resize, moves and node draining
// (docs/API.md). Kept apart from types.ts/client.ts to keep those small.
import { useQuery } from '@tanstack/react-query'
import { MOCK } from './client'
import type { ApiErrorBody, Device, Family, Node, Resources } from './types'
import { ApiError } from './client'

export type BackupExportPolicy = 'optional' | 'default' | 'forced'

/** Off-node copy of a device backup (an artifact). */
export interface BackupExport {
  artifact_id: string
  /** pending = being uploaded (or waiting), ready, failed */
  state: 'pending' | 'ready' | 'failed'
  message: string
  error: string
  done_bytes: number
  total_bytes: number
  size_bytes: number
}

export interface ResizeCapabilities {
  cpu_ram: boolean
  cpu_ram_live: boolean
  disk: boolean
  disk_live: boolean
}

export interface DeviceResize {
  capabilities: ResizeCapabilities
  /** What the device has right now (null = not reported). */
  applied: Resources | null
  /** The requested resources are applied at the next stop. */
  pending: boolean
  restart_pending: boolean
  error?: string
}

export interface DeviceMove {
  id: string
  state: MoveState
  target: { id: string; name?: string }
  message?: string
}

export type MoveState = 'queued' | 'exporting' | 'restoring' | 'done' | 'failed' | 'cancelled'

export interface OffNodeBackup {
  id: string
  name: string
  owner: { id: string; username: string }
  state: 'pending' | 'ready' | 'failed'
  message?: string
  error?: string
  done_bytes: number
  total_bytes: number
  size_bytes: number
  content_size_bytes: number
  sha256: string
  compression: string
  driver: string
  backend?: string
  arch: string
  device: { id: string; name: string; hostname: string; exists: boolean }
  template: { id: string; name: string; family: Family }
  resources: Resources
  min_storage_gb: number
  created_at: string
  completed_at: string | null
  captured_at: string | null
  expires_at: string | null
}

export interface RestoreBackupRequest {
  name: string
  node_id?: string
  resources?: Partial<Resources>
  ttl_hours?: number
  power?: 'running' | 'stopped'
}

export interface UserTemplate {
  id: string
  /** "user:<id>", usable as template_id in POST /api/devices */
  template_id: string
  name: string
  description: string
  owner: { id: string; username: string }
  state: 'capturing' | 'ready' | 'failed'
  message?: string
  error?: string
  shared: boolean
  based_on: { id: string; name?: string }
  driver: string
  arch: string
  family: Family
  generalized: boolean
  min_storage_gb: number
  default_resources: Resources
  size_bytes: number
  done_bytes: number
  total_bytes: number
  source_device_id?: string
  created_at: string
}

export interface SaveTemplateRequest {
  name: string
  description?: string
  generalize: boolean
  backup_id?: string
}

export type ResizeApply = 'auto' | 'next_restart' | 'restart'

export interface ResizeRequest {
  vcpus?: number
  ram_mb?: number
  storage_gb?: number
  cpu_cap_percent?: number
  apply?: ResizeApply
}

export interface Move {
  id: string
  device: { id: string; name?: string }
  owner: { id: string; username: string }
  source: { id: string; name?: string }
  target: { id: string; name?: string }
  state: MoveState
  drain: boolean
  message?: string
  error?: string
  done_bytes: number
  total_bytes: number
  created_at: string
  updated_at: string
}

export interface DrainStatus {
  node: Node
  moves: Move[]
  unmovable: { device: { id: string; name?: string }; owner: { id: string; username: string }; driver: string; reason: string }[]
}

type Method = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'

async function req<T>(method: Method, path: string, body?: unknown): Promise<T> {
  if (MOCK) {
    const { mockRequest } = await import('./mock')
    return mockRequest<T>(method, path, body)
  }
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (method !== 'GET') headers['X-Tossbox-CSRF'] = '1'
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  const res = await fetch('/api' + path, { method, headers, credentials: 'same-origin', body: body === undefined ? undefined : JSON.stringify(body) })
  if (!res.ok) {
    let err: ApiErrorBody = { error: res.statusText, code: 'internal' }
    try {
      err = await res.json()
    } catch {
      /* non-JSON error */
    }
    throw new ApiError(res.status, err)
  }
  const text = await res.text()
  return (text ? JSON.parse(text) : undefined) as T
}

export const artifactsApi = {
  exportBackup: (id: string, backupId: string) => req<Device>('POST', `/devices/${id}/backups/${backupId}/export`),
  createBackup: (id: string, name: string, exportOffNode?: boolean) =>
    req<Device>('POST', `/devices/${id}/backups`, { name, export: exportOffNode }),
  deleteBackup: (id: string, backupId: string, keepExport: boolean) =>
    req<Device>('DELETE', `/devices/${id}/backups/${backupId}${keepExport ? '?keep_export=true' : ''}`),
  setBackupSchedule: (id: string, interval_hours: number, keep: number, exportOffNode?: boolean) =>
    req<Device>('PUT', `/devices/${id}/backup-schedule`, { interval_hours, keep, export: exportOffNode }),
  saveAsTemplate: (id: string, r: SaveTemplateRequest) => req<UserTemplate>('POST', `/devices/${id}/save-as-template`, r),
  resize: (id: string, r: ResizeRequest) => req<Device>('POST', `/devices/${id}/resize`, r),
  move: (id: string, node_id?: string) => req<Move>('POST', `/devices/${id}/move`, node_id ? { node_id } : {}),

  backups: (all?: boolean) => req<OffNodeBackup[]>('GET', all ? '/backups?all=true' : '/backups'),
  renameBackup: (id: string, name: string) => req<OffNodeBackup>('PATCH', `/backups/${id}`, { name }),
  deleteOffNodeBackup: (id: string) => req<void>('DELETE', `/backups/${id}`),
  restoreBackup: (id: string, r: RestoreBackupRequest) => req<Device>('POST', `/backups/${id}/restore`, r),
  backupDownloadUrl: (id: string) => `/api/backups/${id}/download`,

  userTemplates: (all?: boolean) => req<UserTemplate[]>('GET', all ? '/user-templates?all=true' : '/user-templates'),
  updateUserTemplate: (id: string, r: { name?: string; description?: string; shared?: boolean }) =>
    req<UserTemplate>('PATCH', `/user-templates/${id}`, r),
  deleteUserTemplate: (id: string) => req<void>('DELETE', `/user-templates/${id}`),

  moves: (node?: string) => req<Move[]>('GET', node ? `/moves?node=${node}` : '/moves'),
  cancelMove: (id: string) => req<Move>('POST', `/moves/${id}/cancel`),
  drainStatus: (node: string) => req<DrainStatus>('GET', `/nodes/${node}/drain`),
  drain: (node: string) => req<DrainStatus>('POST', `/nodes/${node}/drain`),
  undrain: (node: string) => req<DrainStatus>('POST', `/nodes/${node}/undrain`),
}

export const qkA = {
  backups: (all: boolean) => ['offnode-backups', all] as const,
  userTemplates: (all: boolean) => ['user-templates', all] as const,
  drain: (node: string) => ['drain', node] as const,
}

export const useOffNodeBackups = (all: boolean) =>
  useQuery({ queryKey: qkA.backups(all), queryFn: () => artifactsApi.backups(all), refetchInterval: 15_000 })
export const useUserTemplates = (all: boolean) =>
  useQuery({ queryKey: qkA.userTemplates(all), queryFn: () => artifactsApi.userTemplates(all), refetchInterval: 15_000 })
export const useDrainStatus = (node: string) =>
  useQuery({ queryKey: qkA.drain(node), queryFn: () => artifactsApi.drainStatus(node), refetchInterval: 5_000 })

export function fmtBytes(n: number): string {
  if (n >= 1 << 30) return `${(n / (1 << 30)).toFixed(1)} GB`
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`
  if (n >= 1 << 10) return `${(n / (1 << 10)).toFixed(0)} KB`
  return `${n} B`
}

export function progress(done: number, total: number): string {
  return total > 0 ? ` ${Math.min(100, Math.round((done * 100) / total))}%` : done > 0 ? ` ${fmtBytes(done)}` : ''
}
