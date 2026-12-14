import { useEffect, useRef, useState } from 'react'
import { AlertTriangle, ArchiveRestore, CalendarClock, CloudUpload, Loader2, Plus, RotateCw, Save, Trash2 } from 'lucide-react'
import { api } from '../api/client'
import { artifactsApi, fmtBytes, progress } from '../api/artifacts'
import { CheckRow } from './CheckRow'
import { useBackupAction } from '../api/hooks'
import type { Device, DeviceBackup } from '../api/types'
import { can, errorMessage, fmtDate, fmtMB, fmtRelative } from '../util'
import { Badge, Confirm, Field, Modal, useToast } from './ui'

const INTERVALS: { hours: number; label: string }[] = [
  { hours: 0, label: 'Off' },
  { hours: 1, label: 'Every hour' },
  { hours: 6, label: 'Every 6 hours' },
  { hours: 12, label: 'Every 12 hours' },
  { hours: 24, label: 'Every day' },
  { hours: 168, label: 'Every week' },
]

function intervalLabel(h: number): string {
  return INTERVALS.find((i) => i.hours === h)?.label ?? `Every ${h} hours`
}

function firstIn(h: number): string {
  if (h === 1) return 'in an hour'
  if (h % 24 === 0) return h === 24 ? 'in a day' : `in ${h / 24} days`
  return `in ${h} hours`
}

function backupTitle(b: DeviceBackup): string {
  return b.name || (b.scheduled ? 'Scheduled' : 'Backup')
}

/** Backups section of the device page: create, list, restore, delete, schedule. */
export function Backups({ device }: { device: Device }) {
  const bk = device.backups
  const [creating, setCreating] = useState(false)
  if (!bk) return null
  const deleting = device.state === 'destroying'
  const busy = bk.items.some((b) => b.state === 'pending' || b.state === 'creating')
  const restoring = bk.restore.pending ? bk.items.find((b) => b.id === bk.restore.backup_id) : undefined
  const failedRestore = !bk.restore.pending && bk.restore.error
  const items = [...bk.items].reverse() // newest first
  const total = bk.items.reduce((s, b) => s + b.size_mb, 0)

  return (
    <section className="card section backups">
      <div className="backups-head">
        <h2 className="section-title">Backups</h2>
        {bk.supported && (
          <button className="btn btn-sm btn-primary" onClick={() => setCreating(true)} disabled={deleting}>
            <Plus size={14} /> Create backup
          </button>
        )}
      </div>
      {!bk.supported && !deleting && can(device, 'manager') && (
        <p className="muted small">The {device.driver} driver on this device's node can't create backups.</p>
      )}

      {bk.restore.pending && (
        <p className="small row gap-xs notice notice-info">
          <Loader2 size={14} className="spin" />
          {device.state === 'offline'
            ? 'Restore requested; the node applies it when it is back online.'
            : `Resetting the device to ${restoring ? `“${backupTitle(restoring)}” from ${fmtDate(restoring.captured_at ?? restoring.created_at)}` : 'the backup'}…`}
        </p>
      )}
      {failedRestore && (
        <p className="small row gap-xs notice notice-error">
          <AlertTriangle size={14} /> The last restore failed: {bk.restore.error}
        </p>
      )}

      {items.length === 0 ? (
        <p className="muted small">No backups yet.{bk.supported && ' A backup saves the whole disk of the device so you can go back to this state later.'}</p>
      ) : (
        <ul className="backup-list">
          {items.map((b) => (
            <BackupRow key={b.id} device={device} b={b} restoreBusy={bk.restore.pending} />
          ))}
        </ul>
      )}
      {items.length > 0 && (
        <p className="muted small">
          {items.length} backup{items.length === 1 ? '' : 's'}
          {total > 0 && ` · ${fmtMB(total)} on node ${device.node?.name ?? '—'}`}
          {busy && ' · a running device is paused for a moment while its backup is taken'}
        </p>
      )}

      <Schedule device={device} />
      {creating && <CreateBackupModal device={device} onClose={() => setCreating(false)} />}
    </section>
  )
}

function BackupRow({ device, b, restoreBusy }: { device: Device; b: DeviceBackup; restoreBusy: boolean }) {
  const [ask, setAsk] = useState<'restore' | 'delete' | null>(null)
  const toast = useToast()
  const restore = useBackupAction((id: string) => api.restoreBackup(device.id, id))
  const [keepExport, setKeepExport] = useState(true)
  const del = useBackupAction((id: string) => artifactsApi.deleteBackup(device.id, id, keepExport && b.export?.state === 'ready'))
  const exp = useBackupAction((id: string) => artifactsApi.exportBackup(device.id, id))
  const when = b.captured_at ?? b.created_at
  const ex = b.export
  const canExport = can(device, 'manager') && device.backups?.export_supported && b.state === 'ready' && (!ex || ex.state === 'failed')
  const restoringThis = restoreBusy && device.backups?.restore.backup_id === b.id

  return (
    <li className="backup">
      <div className="backup-main">
        <span className="backup-name">
          {backupTitle(b)}
          {b.scheduled && b.name !== 'Scheduled' && <Badge>scheduled</Badge>}
        </span>
        <span className="muted small" title={fmtDate(when)}>
          {fmtDate(when)} · {fmtRelative(when)}
          {b.state === 'ready' && ` · ${fmtMB(b.size_mb)}`}
        </span>
        {b.state === 'failed' && <span className="small text-error">{b.error || 'Failed'}</span>}
        {ex?.state === 'failed' && <span className="small text-error">Storing off the node failed: {ex.error || 'unknown error'}</span>}
      </div>
      <span className="backup-state">
        {b.state === 'pending' && (
          <Badge tone="neutral">
            <Loader2 size={12} className="spin" /> {device.state === 'offline' ? 'waiting for node' : 'queued'}
          </Badge>
        )}
        {b.state === 'creating' && (
          <Badge tone="info">
            <Loader2 size={12} className="spin" /> {b.message || 'creating'}
          </Badge>
        )}
        {b.state === 'failed' && <Badge tone="error">failed</Badge>}
        {ex?.state === 'ready' && (
          <Badge tone="ok">
            <CloudUpload size={12} /> off-node · {fmtBytes(ex.size_bytes)}
          </Badge>
        )}
        {ex?.state === 'pending' && b.state === 'ready' && (
          <Badge tone="info">
            <Loader2 size={12} className="spin" /> {ex.message || 'storing off the node'}
            {progress(ex.done_bytes, ex.total_bytes)}
          </Badge>
        )}
        {restoringThis && (
          <Badge tone="info">
            <Loader2 size={12} className="spin" /> restoring
          </Badge>
        )}
      </span>
      <span className="actions">
        {b.state === 'ready' && device.backups?.supported && (
          <button className="btn btn-sm" onClick={() => setAsk('restore')} disabled={restoreBusy || device.state === 'destroying'}>
            <ArchiveRestore size={14} /> Load backup
          </button>
        )}
        {canExport && (
          <button
            className="btn btn-sm"
            disabled={exp.isPending}
            title="Store a copy off the node (survives deleting the device)"
            onClick={() =>
              exp.mutate(b.id, {
                onSuccess: () => toast(ex ? 'Retrying' : 'Storing the backup off the node'),
                onError: (e) => toast(errorMessage(e), 'error'),
              })
            }
          >
            {ex ? <RotateCw size={14} /> : <CloudUpload size={14} />} {ex ? 'Retry' : 'Store off-node'}
          </button>
        )}
        {can(device, 'manager') && (
          <button
            className="btn btn-sm btn-danger-ghost"
            onClick={() => setAsk('delete')}
            disabled={restoringThis || del.isPending}
            aria-label={`Delete backup ${backupTitle(b)}`}
            title="Delete backup"
          >
            <Trash2 size={14} />
          </button>
        )}
      </span>
      {ask === 'restore' && (
        <Confirm
          title="Load this backup?"
          danger
          confirmLabel="Reset device to this backup"
          busy={restore.isPending}
          text={
            <>
              <strong>{device.name}</strong> is powered off and its disk is replaced with “{backupTitle(b)}” from {fmtDate(when)}. Everything
              changed on the device since then is lost (create a backup first to keep it). The device starts again afterwards
              {device.power === 'stopped' ? ' when you turn it on' : ''}.
            </>
          }
          onClose={() => setAsk(null)}
          onConfirm={() =>
            restore.mutate(b.id, {
              onSuccess: () => {
                toast('Restoring backup')
                setAsk(null)
              },
              onError: (e) => toast(errorMessage(e), 'error'),
            })
          }
        />
      )}
      {ask === 'delete' && (
        <Confirm
          title="Delete backup?"
          danger
          confirmLabel="Delete"
          busy={del.isPending}
          text={
            <>
              “{backupTitle(b)}” from {fmtDate(when)} is deleted from node {device.node?.name ?? '—'}. This can't be undone.
              {ex?.state === 'ready' && (
                <CheckRow checked={keepExport} onChange={setKeepExport} label="Keep the off-node copy (under My backups)" />
              )}
            </>
          }
          onClose={() => setAsk(null)}
          onConfirm={() =>
            del.mutate(b.id, {
              onSuccess: () => {
                toast('Backup deleted')
                setAsk(null)
              },
              onError: (e) => toast(errorMessage(e), 'error'),
            })
          }
        />
      )}
    </li>
  )
}

function CreateBackupModal({ device, onClose }: { device: Device; onClose: () => void }) {
  const [name, setName] = useState('')
  const bk = device.backups!
  const forced = bk.export_policy === 'forced'
  const [offNode, setOffNode] = useState(bk.export_policy === 'default' || forced)
  const input = useRef<HTMLInputElement>(null)
  // The dialog focuses its close button when it opens; focus the name field after that.
  useEffect(() => {
    const t = requestAnimationFrame(() => input.current?.focus())
    return () => cancelAnimationFrame(t)
  }, [])
  const toast = useToast()
  const create = useBackupAction((n: string) =>
    bk.export_supported ? artifactsApi.createBackup(device.id, n, offNode || forced) : api.createBackup(device.id, n),
  )
  const submit = () =>
    create.mutate(name.trim(), {
      onSuccess: () => {
        toast('Creating backup')
        onClose()
      },
      onError: (e) => toast(errorMessage(e), 'error'),
    })
  return (
    <Modal
      title="Create backup"
      onClose={onClose}
      footer={
        <>
          <button className="btn" onClick={onClose}>
            Cancel
          </button>
          <button className="btn btn-primary" disabled={create.isPending || name.trim().length > 64} onClick={submit}>
            {create.isPending ? <Loader2 size={14} className="spin" /> : <Save size={14} />} Create backup
          </button>
        </>
      }
    >
      <Field label="Name (optional)" hint="For example “before upgrade”.">
        <input
          ref={input}
          value={name}
          maxLength={64}
          onChange={(e) => setName(e.target.value)}
          onKeyDown={(e) => e.key === 'Enter' && submit()}
        />
      </Field>
      {bk.export_supported && (
        <CheckRow
          checked={offNode || forced}
          onChange={setOffNode}
          disabled={forced}
          label="Also store it off the node"
          hint={forced ? 'Required by the administrator.' : 'A copy in the dashboard storage survives deleting the device and can be downloaded or restored as a new device.'}
        />
      )}
      <p className="muted small">
        The node saves the device's disk{device.state === 'running' ? '; the device is paused while that happens (usually seconds to a few minutes)' : ''}.
        You can load the backup later to reset the device to this state.
      </p>
    </Modal>
  )
}

function Schedule({ device }: { device: Device }) {
  const s = device.backups!.schedule
  const supported = device.backups!.supported
  const [open, setOpen] = useState(false)
  const [hours, setHours] = useState(s.interval_hours || 24)
  const [keep, setKeep] = useState(s.keep || 7)
  const bk = device.backups!
  const forced = bk.export_policy === 'forced'
  const [offNode, setOffNode] = useState(s.interval_hours ? !!s.export : bk.export_policy !== 'optional')
  const toast = useToast()
  const save = useBackupAction((req: { h: number; k: number }) =>
    bk.export_supported ? artifactsApi.setBackupSchedule(device.id, req.h, req.k, offNode || forced) : api.setBackupSchedule(device.id, req.h, req.k),
  )
  if (!supported && s.interval_hours === 0) return null
  const submit = () =>
    save.mutate(
      { h: hours, k: keep },
      {
        onSuccess: () => {
          toast(hours ? 'Backup schedule saved' : 'Scheduled backups turned off')
          setOpen(false)
        },
        onError: (e) => toast(errorMessage(e), 'error'),
      },
    )
  return (
    <div className="backup-schedule">
      <CalendarClock size={16} className="muted" />
      <span className="small">
        {s.interval_hours ? (
          <>
            Automatic: <strong>{intervalLabel(s.interval_hours).toLowerCase()}</strong>, keeping the newest {s.keep}
            {s.export && ', also off the node'}
            {s.next_at && <span className="muted"> · next {fmtRelative(s.next_at)}</span>}
          </>
        ) : (
          <span className="muted">No automatic backups</span>
        )}
      </span>
      <button
        className="btn btn-sm"
        disabled={device.state === 'destroying'}
        hidden={!can(device, 'manager')}
        onClick={() => {
          setHours(s.interval_hours || 24)
          setKeep(s.keep || 7)
          setOpen(true)
        }}
      >
        {s.interval_hours ? 'Change' : 'Schedule backups'}
      </button>
      {open && (
        <Modal
          title="Automatic backups"
          onClose={() => setOpen(false)}
          footer={
            <>
              <button className="btn" onClick={() => setOpen(false)}>
                Cancel
              </button>
              <button className="btn btn-primary" disabled={save.isPending} onClick={submit}>
                {save.isPending && <Loader2 size={14} className="spin" />} Save
              </button>
            </>
          }
        >
          <Field label="Create a backup">
            <select value={hours} onChange={(e) => setHours(Number(e.target.value))}>
              {INTERVALS.map((i) => (
                <option key={i.hours} value={i.hours}>
                  {i.label}
                </option>
              ))}
              {!INTERVALS.some((i) => i.hours === hours) && <option value={hours}>{intervalLabel(hours)}</option>}
            </select>
          </Field>
          {hours > 0 && (
            <Field label="Keep the newest" hint="Older scheduled backups are deleted automatically. Manual backups are never deleted by the schedule.">
              <input type="number" min={1} max={30} value={keep} onChange={(e) => setKeep(Math.min(30, Math.max(1, Number(e.target.value) || 1)))} />
            </Field>
          )}
          {hours > 0 && bk.export_supported && (
            <CheckRow
              checked={offNode || forced}
              onChange={setOffNode}
              disabled={forced}
              label="Also store them off the node"
              hint={forced ? 'Required by the administrator.' : 'Off-node copies rotate like the local ones.'}
            />
          )}
          {hours > 0 && s.interval_hours !== hours && <p className="muted small">The first automatic backup is made {firstIn(hours)}.</p>}
        </Modal>
      )}
    </div>
  )
}
