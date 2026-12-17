import { useState } from 'react'
import type { KeyboardEvent } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { AlertTriangle, ArrowDown, ArrowUp, FolderCog, Loader2, Plus, Trash2, X } from 'lucide-react'
import { api } from '../api/client'
import { qk, useFolders, useMe } from '../api/hooks'
import type { Device, Folder, FolderRef, Preemption, Priority } from '../api/types'
import { PRIORITIES } from '../api/types'
import { errorMessage, fmtMB } from '../util'
import { Badge, Confirm, Field, Modal, useToast } from './ui'

const prioTone: Record<Priority, string> = { low: 'neutral', normal: 'neutral', high: 'info', critical: 'error' }

/** Priority badge; normal priority is the default and only shown when asked. */
export function PriorityBadge({ priority, always }: { priority: Priority; always?: boolean }) {
  if (priority === 'normal' && !always) return null
  return <Badge tone={prioTone[priority]}>{priority} priority</Badge>
}

export function FolderChip({ folder }: { folder: FolderRef }) {
  return (
    <span className="folder-chip" title={`Folder ${folder.name}`}>
      <span className="folder-dot" style={{ background: folder.color || 'var(--text-muted)' }} aria-hidden="true" />
      {folder.name}
    </span>
  )
}

export function TagChips({ tags, onPick, active }: { tags: string[]; onPick?: (t: string) => void; active?: string[] }) {
  if (tags.length === 0) return null
  return (
    <span className="tag-list">
      {tags.map((t) =>
        onPick ? (
          <button key={t} type="button" className={`tag tag-btn ${active?.includes(t) ? 'tag-on' : ''}`} aria-pressed={active?.includes(t)} onClick={() => onPick(t)}>
            {t}
          </button>
        ) : (
          <span key={t} className="tag">
            {t}
          </span>
        ),
      )}
    </span>
  )
}

/** Priority of a device or folder; only admins can pick critical. */
export function PrioritySelect({
  value,
  onChange,
  inheritLabel,
  disabled,
}: {
  value: Priority | ''
  onChange: (v: Priority | '') => void
  /** Label of the empty choice ("inherit" for devices, "none" for folders). */
  inheritLabel: string
  disabled?: boolean
}) {
  const me = useMe()
  const admin = me.data?.role === 'admin'
  return (
    <select value={value} disabled={disabled} onChange={(e) => onChange(e.target.value as Priority | '')}>
      <option value="">{inheritLabel}</option>
      {PRIORITIES.filter((p) => p !== 'critical' || admin || value === 'critical').map((p) => (
        <option key={p} value={p} disabled={p === 'critical' && !admin}>
          {p}
          {p === 'critical' ? ' (never stopped automatically)' : ''}
        </option>
      ))}
    </select>
  )
}

/** Folder of the caller's own; "" = none. */
export function FolderSelect({ value, onChange, disabled, ownerId }: { value: string; onChange: (id: string) => void; disabled?: boolean; ownerId?: string }) {
  const me = useMe()
  // Admins editing somebody else's device pick among the owner's folders.
  const folders = useFolders(me.data?.role === 'admin' && !!ownerId && ownerId !== me.data.id)
  const list = (folders.data ?? []).filter((f) => !ownerId || f.owner.id === ownerId)
  return (
    <select value={value} disabled={disabled} onChange={(e) => onChange(e.target.value)}>
      <option value="">No folder</option>
      {list.map((f) => (
        <option key={f.id} value={f.id}>
          {f.name}
          {f.priority ? ` (${f.priority} priority)` : ''}
        </option>
      ))}
    </select>
  )
}

/** Free-form tags: Enter or comma adds one, Backspace on an empty input removes the last. */
export function TagInput({ value, onChange }: { value: string[]; onChange: (v: string[]) => void }) {
  const [text, setText] = useState('')
  const add = (raw: string) => {
    const t = raw.trim().toLowerCase()
    if (t && !value.includes(t) && value.length < 20) onChange([...value, t])
    setText('')
  }
  const onKey = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Enter' || e.key === ',') {
      e.preventDefault()
      add(text)
    } else if (e.key === 'Backspace' && !text && value.length) onChange(value.slice(0, -1))
  }
  return (
    <div className="tag-input">
      {value.map((t) => (
        <span key={t} className="tag">
          {t}
          <button type="button" className="tag-x" aria-label={`Remove tag ${t}`} onClick={() => onChange(value.filter((x) => x !== t))}>
            <X size={12} />
          </button>
        </span>
      ))}
      <input
        value={text}
        maxLength={32}
        placeholder={value.length ? '' : 'Add a tag (Enter)'}
        aria-label="Add a tag"
        onChange={(e) => setText(e.target.value.replace(/[^a-zA-Z0-9 ._-]/g, ''))}
        onKeyDown={onKey}
        onBlur={() => add(text)}
      />
    </div>
  )
}

/** Confirmation of a preemption: lists the running devices that would be stopped. */
export function PreemptDialog({
  offer,
  title = 'Stop other devices to make room?',
  busy,
  onConfirm,
  onClose,
}: {
  offer: Preemption
  title?: string
  busy?: boolean
  onConfirm: () => void
  onClose: () => void
}) {
  return (
    <Modal
      title={title}
      onClose={onClose}
      footer={
        <>
          <button className="btn" onClick={onClose}>
            Cancel
          </button>
          <button className="btn btn-danger" disabled={busy} onClick={onConfirm}>
            {busy && <Loader2 size={14} className="spin" />} Stop {offer.candidates.length} device{offer.candidates.length === 1 ? '' : 's'} and continue
          </button>
        </>
      }
    >
      <p className="row gap-xs">
        <AlertTriangle size={16} aria-hidden="true" />
        <span>
          {offer.node ? `Node ${offer.node.name} has` : 'There is'} not enough free RAM. These running devices have a lower priority and would be shut down gracefully (like switching
          them off):
        </span>
      </p>
      <table className="table">
        <thead>
          <tr>
            <th>Device</th>
            <th>Owner</th>
            <th>Priority</th>
            <th>RAM</th>
          </tr>
        </thead>
        <tbody>
          {offer.candidates.map((c) => (
            <tr key={c.id}>
              <td>{c.name}</td>
              <td>{c.owner.username}</td>
              <td>
                <PriorityBadge priority={c.priority} always />
              </td>
              <td>{fmtMB(c.ram_mb)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <p className="muted small">
        Together {fmtMB(offer.freed_ram_mb)} are freed. Stopped devices keep their disks and can be started again; the action continues once they have shut down.
      </p>
    </Modal>
  )
}

/** Manage the caller's folders: create, rename, colour, default priority, order, delete. */
export function FolderManagerButton() {
  const [open, setOpen] = useState(false)
  return (
    <>
      <button className="btn btn-sm" onClick={() => setOpen(true)}>
        <FolderCog size={14} /> Folders
      </button>
      {open && <FolderManager onClose={() => setOpen(false)} />}
    </>
  )
}

function FolderManager({ onClose }: { onClose: () => void }) {
  const folders = useFolders()
  const qc = useQueryClient()
  const toast = useToast()
  const [name, setName] = useState('')
  const [color, setColor] = useState('')
  const [prio, setPrio] = useState<Priority | ''>('')
  const [del, setDel] = useState<Folder | null>(null)
  const [busy, setBusy] = useState(false)
  const refresh = () => {
    qc.invalidateQueries({ queryKey: qk.folders })
    qc.invalidateQueries({ queryKey: qk.devices })
  }
  const run = async (fn: () => Promise<unknown>) => {
    setBusy(true)
    try {
      await fn()
      refresh()
    } catch (e) {
      toast(errorMessage(e), 'error')
    } finally {
      setBusy(false)
    }
  }
  const list = folders.data ?? []
  const move = (i: number, dir: -1 | 1) => {
    const a = list[i]
    const b = list[i + dir]
    if (!a || !b) return
    // Renumber so the order is explicit and stable.
    run(async () => {
      const next = list.slice()
      next[i] = b
      next[i + dir] = a
      await Promise.all(next.map((f, idx) => (f.sort_order === idx ? null : api.patchFolder(f.id, { sort_order: idx }))))
    })
  }
  return (
    <Modal title="Folders" onClose={onClose} wide footer={<button className="btn btn-primary" onClick={onClose}>Done</button>}>
      <p className="muted small">
        Folders group your devices (a device is in at most one). A folder can give its devices a default priority: low, normal or high decide which devices are stopped first
        when a node runs out of RAM.
      </p>
      {list.length > 0 && (
        <div className="folder-rows">
          {list.map((f, i) => (
            <FolderRow key={f.id + f.name + f.color + f.priority} f={f} busy={busy} onSave={(req) => run(() => api.patchFolder(f.id, req))} onDelete={() => setDel(f)} onUp={i > 0 ? () => move(i, -1) : undefined} onDown={i < list.length - 1 ? () => move(i, 1) : undefined} />
          ))}
        </div>
      )}
      <form
        className="folder-add"
        onSubmit={(e) => {
          e.preventDefault()
          run(async () => {
            await api.createFolder({ name: name.trim(), color, priority: prio, sort_order: list.length })
            setName('')
            setColor('')
            setPrio('')
          })
        }}
      >
        <Field label="New folder">
          <input value={name} onChange={(e) => setName(e.target.value)} placeholder="e.g. build & test" maxLength={64} required />
        </Field>
        <Field label="Colour">
          <input type="color" value={color || '#7a8699'} onChange={(e) => setColor(e.target.value)} aria-label="Folder colour" />
        </Field>
        <Field label="Default priority">
          <PrioritySelect value={prio} onChange={setPrio} inheritLabel="none (normal)" />
        </Field>
        <button className="btn btn-primary" disabled={busy || !name.trim()}>
          <Plus size={14} /> Add
        </button>
      </form>
      {del && (
        <Confirm
          title="Delete folder?"
          danger
          confirmLabel="Delete folder"
          busy={busy}
          text={`${del.name} is deleted. Its ${del.devices} device(s) stay, but are no longer in a folder and lose the folder's default priority.`}
          onClose={() => setDel(null)}
          onConfirm={() => run(() => api.deleteFolder(del.id)).then(() => setDel(null))}
        />
      )}
    </Modal>
  )
}

function FolderRow({
  f,
  busy,
  onSave,
  onDelete,
  onUp,
  onDown,
}: {
  f: Folder
  busy: boolean
  onSave: (req: { name?: string; color?: string; priority?: Priority | '' }) => void
  onDelete: () => void
  onUp?: () => void
  onDown?: () => void
}) {
  const [name, setName] = useState(f.name)
  return (
    <div className="folder-row">
      <input
        type="color"
        value={f.color || '#7a8699'}
        aria-label={`Colour of ${f.name}`}
        disabled={busy}
        onChange={(e) => onSave({ color: e.target.value })}
      />
      <input
        value={name}
        maxLength={64}
        aria-label={`Name of folder ${f.name}`}
        onChange={(e) => setName(e.target.value)}
        onBlur={() => name.trim() && name.trim() !== f.name && onSave({ name: name.trim() })}
        onKeyDown={(e) => e.key === 'Enter' && (e.target as HTMLInputElement).blur()}
      />
      <PrioritySelect value={f.priority ?? ''} onChange={(p) => onSave({ priority: p })} inheritLabel="none (normal)" disabled={busy} />
      <span className="muted small">{f.devices} device{f.devices === 1 ? '' : 's'}</span>
      <button className="icon-btn" aria-label={`Move ${f.name} up`} disabled={!onUp || busy} onClick={onUp}>
        <ArrowUp size={14} />
      </button>
      <button className="icon-btn" aria-label={`Move ${f.name} down`} disabled={!onDown || busy} onClick={onDown}>
        <ArrowDown size={14} />
      </button>
      <button className="icon-btn" aria-label={`Delete folder ${f.name}`} disabled={busy} onClick={onDelete}>
        <Trash2 size={14} />
      </button>
    </div>
  )
}

/** Banner for a device that was stopped by preemption or waits for room. */
export function PreemptionNotice({ device }: { device: Device }) {
  if (device.start_pending) {
    return (
      <p className="small row gap-xs notice notice-info">
        <Loader2 size={14} className="spin" />
        Waiting for the devices stopped to make room to shut down, then this device starts.
      </p>
    )
  }
  if (device.preempted && device.power === 'stopped') {
    return (
      <p className="small row gap-xs notice notice-warn">
        <AlertTriangle size={14} aria-hidden="true" />
        Stopped by preemption on {new Date(device.preempted.at).toLocaleString()}: {device.preempted.reason}. Switch it on to start it again.
      </p>
    )
  }
  return null
}
