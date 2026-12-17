import type {
  ApiErrorBody,
  ApiToken,
  ChannelRequest,
  DeviceShare,
  NotificationChannel,
  NotificationSettings,
  ShareRole,
  CreateDeviceRequest,
  CreateOptions,
  CreateUserRequest,
  CreatedToken,
  Device,
  Folder,
  FolderRequest,
  Preemption,
  Info,
  Node,
  NodeEnrollment,
  PatchDeviceRequest,
  PatchUserRequest,
  ReloadResult,
  Settings,
  Template,
  User,
} from './types'

export const MOCK = import.meta.env.VITE_MOCK === '1'

export class ApiError extends Error {
  status: number
  code: string
  /** On 409 no_capacity: the running devices that could be stopped to make room. */
  preemption?: Preemption
  constructor(status: number, body: ApiErrorBody) {
    super(body.error || `Request failed (${status})`)
    this.status = status
    this.code = body.code || 'internal'
    this.preemption = body.preemption
  }
}

/** The preemption offer of an error, if stopping other devices would help. */
export function preemptionOffer(e: unknown): Preemption | null {
  return e instanceof ApiError && e.code === 'no_capacity' && e.preemption?.possible ? e.preemption : null
}

type Method = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'

let unauthorizedHandler: (() => void) | null = null
/** Called on any 401 (except the login call itself). */
export function onUnauthorized(fn: () => void) {
  unauthorizedHandler = fn
}

async function request<T>(method: Method, path: string, body?: unknown): Promise<T> {
  if (MOCK) {
    const { mockRequest } = await import('./mock')
    return mockRequest<T>(method, path, body)
  }
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (method !== 'GET') headers['X-Tossbox-CSRF'] = '1'
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  const res = await fetch('/api' + path, {
    method,
    headers,
    credentials: 'same-origin',
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (res.status === 401 && path !== '/auth/login') unauthorizedHandler?.()
  if (!res.ok) {
    let err: ApiErrorBody = { error: res.statusText, code: 'internal' }
    try {
      err = await res.json()
    } catch {
      /* non-JSON error */
    }
    throw new ApiError(res.status, err)
  }
  if (res.status === 204 || res.status === 202) {
    const text = await res.text()
    return (text ? JSON.parse(text) : undefined) as T
  }
  return (await res.json()) as T
}

/** Downloads a file endpoint (rdp, ssh-config) through the browser. */
export function downloadUrl(path: string): string {
  return '/api' + path
}

const channelBase = (global: boolean) => (global ? '/notification-channels' : '/me/notification-channels')

/** Browser navigation that starts single sign-on. */
export function ssoLoginUrl(redirect = '/'): string {
  return '/api/auth/oidc/login?redirect=' + encodeURIComponent(redirect)
}

export const api = {
  info: () => request<Info>('GET', '/info'),

  login: (username: string, password: string) =>
    request<User>('POST', '/auth/login', { username, password }),
  logout: () => request<void>('POST', '/auth/logout'),
  me: () => request<User>('GET', '/auth/me'),
  setSshKeys: (ssh_keys: string[]) => request<User>('PUT', '/me/ssh-keys', { ssh_keys }),
  setAdbKeys: (adb_keys: string[]) => request<User>('PUT', '/me/adb-keys', { adb_keys }),
  changePassword: (current_password: string, new_password: string) =>
    request<void>('POST', '/me/password', { current_password, new_password }),
  tokens: () => request<ApiToken[]>('GET', '/me/tokens'),
  createToken: (name: string, expires_in_days: number) =>
    request<CreatedToken>('POST', '/me/tokens', { name, expires_in_days }),
  deleteToken: (id: string) => request<void>('DELETE', `/me/tokens/${id}`),

  templates: () => request<Template[]>('GET', '/templates'),
  reloadTemplates: () => request<ReloadResult>('POST', '/templates/reload'),
  createOptions: () => request<CreateOptions>('GET', '/create-options'),

  devices: (all?: boolean) => request<Device[]>('GET', all === false ? '/devices?all=false' : '/devices'),
  folders: (all?: boolean) => request<Folder[]>('GET', all ? '/folders?all=true' : '/folders'),
  createFolder: (req: FolderRequest) => request<Folder>('POST', '/folders', req),
  patchFolder: (id: string, req: FolderRequest) => request<Folder>('PATCH', `/folders/${id}`, req),
  deleteFolder: (id: string) => request<void>('DELETE', `/folders/${id}`),
  device: (id: string) => request<Device>('GET', `/devices/${id}`),
  createDevice: (req: CreateDeviceRequest) => request<Device>('POST', '/devices', req),
  patchDevice: (id: string, req: PatchDeviceRequest) => request<Device>('PATCH', `/devices/${id}`, req),
  deleteDevice: (id: string) => request<void>('DELETE', `/devices/${id}`),
  resetDevicePassword: (id: string) => request<Device>('POST', `/devices/${id}/reset-password`),
  createBackup: (id: string, name: string) => request<Device>('POST', `/devices/${id}/backups`, { name }),
  deleteBackup: (id: string, backupId: string) => request<Device>('DELETE', `/devices/${id}/backups/${backupId}`),
  restoreBackup: (id: string, backupId: string) => request<Device>('POST', `/devices/${id}/backups/${backupId}/restore`),
  setBackupSchedule: (id: string, interval_hours: number, keep: number) =>
    request<Device>('PUT', `/devices/${id}/backup-schedule`, { interval_hours, keep }),
  extendDevice: (id: string, hours: number) => request<Device>('POST', `/devices/${id}/extend`, { hours }),
  shares: (id: string) => request<DeviceShare[]>('GET', `/devices/${id}/shares`),
  shareDevice: (id: string, username: string, role: ShareRole) =>
    request<DeviceShare[]>('POST', `/devices/${id}/shares`, { username, role }),
  unshareDevice: (id: string, userId: string) => request<void>('DELETE', `/devices/${id}/shares/${userId}`),

  notificationSettings: () => request<NotificationSettings>('GET', '/me/notification-settings'),
  putNotificationSettings: (expiry_lead_minutes: number) =>
    request<NotificationSettings>('PUT', '/me/notification-settings', { expiry_lead_minutes }),
  channels: (global: boolean) => request<NotificationChannel[]>('GET', channelBase(global)),
  createChannel: (global: boolean, req: ChannelRequest) => request<NotificationChannel>('POST', channelBase(global), req),
  patchChannel: (global: boolean, id: string, req: ChannelRequest) =>
    request<NotificationChannel>('PATCH', `${channelBase(global)}/${id}`, req),
  deleteChannel: (global: boolean, id: string) => request<void>('DELETE', `${channelBase(global)}/${id}`),
  testChannel: (global: boolean, id: string) => request<NotificationChannel>('POST', `${channelBase(global)}/${id}/test`),

  guacamole: (id: string, service?: string) =>
    request<{ url: string }>('POST', `/devices/${id}/guacamole`, service ? { service } : {}),

  nodes: () => request<Node[]>('GET', '/nodes'),
  node: (id: string) => request<Node>('GET', `/nodes/${id}`),
  createNode: (name: string, address: string) => request<NodeEnrollment>('POST', '/nodes', { name, address }),
  patchNode: (id: string, req: { name?: string; address?: string; ram_overcommit?: number | null }) => request<Node>('PATCH', `/nodes/${id}`, req),
  regenerateNodeToken: (id: string) => request<NodeEnrollment>('POST', `/nodes/${id}/token`),
  deleteNode: (id: string) => request<void>('DELETE', `/nodes/${id}`),

  users: () => request<User[]>('GET', '/users'),
  createUser: (req: CreateUserRequest) => request<User>('POST', '/users', req),
  patchUser: (id: string, req: PatchUserRequest) => request<User>('PATCH', `/users/${id}`, req),
  deleteUser: (id: string) => request<void>('DELETE', `/users/${id}`),

  settings: () => request<Settings>('GET', '/settings'),
  putSettings: (s: Partial<Settings>) => request<Settings>('PUT', '/settings', s),
}
