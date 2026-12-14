import { useState } from 'react'
import type { FormEvent } from 'react'
import { useNavigate } from 'react-router'
import { useQueryClient } from '@tanstack/react-query'
import { LogOut, Share2, Trash2 } from 'lucide-react'
import { api } from '../api/client'
import { qk, removeDevice, useMe } from '../api/hooks'
import type { Device, DeviceShare, ShareRole } from '../api/types'
import { can, errorMessage } from '../util'
import { Badge, Confirm, Field, Modal, useToast } from './ui'

export const shareRoleHelp: Record<ShareRole, string> = {
  viewer: 'sees the device and its status',
  user: 'also credentials, console and power',
  manager: 'also extend, rename, backups and password reset',
}

const ROLES: ShareRole[] = ['viewer', 'user', 'manager']

/** Badge for devices shared with the caller. */
export function SharedBadge({ device }: { device: Device }) {
  if (!device.shared) return null
  return (
    <Badge tone="info">
      <span title={`Shared by ${device.owner.username}: ${shareRoleHelp[device.access as ShareRole] ?? ''}`}>shared · {device.access}</span>
    </Badge>
  )
}

/** Share dialog (owners and admins) or "Leave" (recipients). */
export function ShareButton({ device }: { device: Device }) {
  const [open, setOpen] = useState(false)
  const [leave, setLeave] = useState(false)
  const me = useMe()
  const qc = useQueryClient()
  const toast = useToast()
  const navigate = useNavigate()
  if (device.shared && !can(device, 'owner')) {
    return (
      <>
        <button className="btn btn-sm" onClick={() => setLeave(true)}>
          <LogOut size={14} /> Leave
        </button>
        {leave && (
          <Confirm
            title="Leave device?"
            confirmLabel="Leave"
            text={`${device.name} is shared with you by ${device.owner.username}. After leaving you can't see it any more.`}
            onClose={() => setLeave(false)}
            onConfirm={async () => {
              try {
                await api.unshareDevice(device.id, me.data!.id)
                removeDevice(qc, device.id)
                navigate('/')
              } catch (e) {
                toast(errorMessage(e), 'error')
              }
              setLeave(false)
            }}
          />
        )}
      </>
    )
  }
  if (!can(device, 'owner')) return null
  return (
    <>
      <button className="btn btn-sm" onClick={() => setOpen(true)}>
        <Share2 size={14} /> Share{device.shares && device.shares.length > 0 ? ` (${device.shares.length})` : ''}
      </button>
      {open && <ShareDialog device={device} onClose={() => setOpen(false)} />}
    </>
  )
}

function ShareDialog({ device, onClose }: { device: Device; onClose: () => void }) {
  const [shares, setShares] = useState<DeviceShare[]>(device.shares ?? [])
  const [username, setUsername] = useState('')
  const [role, setRole] = useState<ShareRole>('user')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const qc = useQueryClient()
  const toast = useToast()

  const done = (l: DeviceShare[]) => {
    setShares(l)
    qc.invalidateQueries({ queryKey: qk.device(device.id) })
  }
  const share = async (name: string, r: ShareRole) => {
    setBusy(true)
    setError('')
    try {
      done(await api.shareDevice(device.id, name, r))
      return true
    } catch (e) {
      setError(errorMessage(e))
      return false
    } finally {
      setBusy(false)
    }
  }
  const add = async (e: FormEvent) => {
    e.preventDefault()
    if (await share(username.trim(), role)) {
      toast(`Shared with ${username.trim()}`)
      setUsername('')
    }
  }
  const remove = async (s: DeviceShare) => {
    setBusy(true)
    try {
      await api.unshareDevice(device.id, s.user_id)
      done(shares.filter((x) => x.user_id !== s.user_id))
    } catch (e) {
      setError(errorMessage(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal title={`Share ${device.name}`} onClose={onClose} wide>
      <div className="stack">
        <p className="muted small">
          Shared users see the device in their list. <strong>viewer</strong>: {shareRoleHelp.viewer}; <strong>user</strong>: {shareRoleHelp.user};{' '}
          <strong>manager</strong>: {shareRoleHelp.manager}. Only you (and admins) can delete or share it. It counts against your quota only.
        </p>
        {shares.length === 0 ? (
          <p className="muted small">Not shared with anyone yet.</p>
        ) : (
          <table className="table">
            <tbody>
              {shares.map((s) => (
                <tr key={s.user_id}>
                  <td>
                    <strong>{s.username}</strong>
                  </td>
                  <td>
                    <select
                      value={s.role}
                      disabled={busy}
                      aria-label={`Role of ${s.username}`}
                      onChange={(e) => share(s.username, e.target.value as ShareRole)}
                    >
                      {ROLES.map((r) => (
                        <option key={r} value={r}>
                          {r}
                        </option>
                      ))}
                    </select>
                  </td>
                  <td className="right">
                    <button className="icon-btn" disabled={busy} aria-label={`Stop sharing with ${s.username}`} onClick={() => remove(s)}>
                      <Trash2 size={14} />
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        <form className="row gap-sm share-add" onSubmit={add}>
          <Field label="Username">
            <input value={username} onChange={(e) => setUsername(e.target.value)} required autoComplete="off" />
          </Field>
          <Field label="Role">
            <select value={role} onChange={(e) => setRole(e.target.value as ShareRole)}>
              {ROLES.map((r) => (
                <option key={r} value={r}>
                  {r}
                </option>
              ))}
            </select>
          </Field>
          <button className="btn btn-primary" disabled={busy || !username.trim()}>
            Share
          </button>
        </form>
        {error && (
          <div className="alert alert-error" role="alert">
            {error}
          </div>
        )}
      </div>
    </Modal>
  )
}
