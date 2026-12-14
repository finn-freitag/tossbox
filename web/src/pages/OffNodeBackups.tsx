import { useState } from 'react'
import { Link, useNavigate } from 'react-router'
import { useQueryClient } from '@tanstack/react-query'
import { Archive, ArchiveRestore, Download, Loader2, Trash2 } from 'lucide-react'
import { artifactsApi, fmtBytes, progress, qkA, useOffNodeBackups } from '../api/artifacts'
import type { OffNodeBackup } from '../api/artifacts'
import { qk, upsertDevice, useCreateOptions, useMe } from '../api/hooks'
import { Badge, Confirm, Empty, ErrorBox, Field, Loading, Modal, OsIcon, useToast } from '../components/ui'
import { errorMessage, fmtDate, fmtRelative } from '../util'

/** "My backups": backups stored off the nodes, also of deleted devices. */
export function OffNodeBackupsPage() {
  const me = useMe()
  const admin = me.data?.role === 'admin'
  const [all, setAll] = useState(false)
  const q = useOffNodeBackups(all && admin)
  return (
    <div className="page">
      <div className="page-head">
        <div>
          <h1>My backups</h1>
          <p className="muted">
            Backups stored off the nodes. They survive deleting their device: download them or restore them as a new device.
          </p>
        </div>
        {admin && (
          <label className="row gap-xs small">
            <input type="checkbox" checked={all} onChange={(e) => setAll(e.target.checked)} /> All users
          </label>
        )}
      </div>
      {q.isPending ? (
        <Loading />
      ) : q.isError ? (
        <ErrorBox error={q.error} retry={() => q.refetch()} />
      ) : q.data.length === 0 ? (
        <Empty icon={<Archive size={32} />} title="No off-node backups">
          When you create a backup of a device, choose “Also store it off the node”.
        </Empty>
      ) : (
        <div className="card table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th>Backup</th>
                <th>Device</th>
                <th>Size</th>
                <th>State</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {q.data.map((b) => (
                <BackupLine key={b.id} b={b} showOwner={all} />
              ))}
            </tbody>
          </table>
        </div>
      )}
      <p className="muted small">
        A download is the backup as the node wrote it: a tar archive (<code>.tar.zst</code> when zstd-compressed, unpack with{' '}
        <code>zstd -d &lt; file.tar.zst | tar -x</code>) with <code>manifest.json</code> describing the device and <code>data/</code> holding the
        driver's files, e.g. disk images in qcow2 format.
      </p>
    </div>
  )
}

function BackupLine({ b, showOwner }: { b: OffNodeBackup; showOwner: boolean }) {
  const [ask, setAsk] = useState<'delete' | 'restore' | null>(null)
  const qc = useQueryClient()
  const toast = useToast()
  const [busy, setBusy] = useState(false)
  const when = b.captured_at ?? b.created_at
  const del = async () => {
    setBusy(true)
    try {
      await artifactsApi.deleteOffNodeBackup(b.id)
      qc.invalidateQueries({ queryKey: ['offnode-backups'] })
      toast('Backup deleted')
      setAsk(null)
    } catch (e) {
      toast(errorMessage(e), 'error')
    } finally {
      setBusy(false)
    }
  }
  return (
    <tr>
      <td>
        <div className="row gap-xs">
          <OsIcon family={b.template.family} size={20} />
          <span>
            <strong>{b.name}</strong>
            <span className="block muted small" title={fmtDate(when)}>
              {fmtDate(when)} · {fmtRelative(when)}
            </span>
          </span>
        </div>
      </td>
      <td>
        {b.device.exists ? <Link to={`/devices/${b.device.id}`}>{b.device.name}</Link> : <span>{b.device.name}</span>}
        {!b.device.exists && <Badge>deleted</Badge>}
        <span className="block muted small">
          {b.template.name} · {b.driver}/{b.arch || '?'}
          {showOwner && ` · ${b.owner.username}`}
        </span>
        {b.expires_at && <span className="block muted small">Deleted automatically {fmtRelative(b.expires_at)}</span>}
      </td>
      <td>{b.state === 'ready' ? fmtBytes(b.size_bytes) : '—'}</td>
      <td>
        {b.state === 'ready' && <Badge tone="ok">ready</Badge>}
        {b.state === 'pending' && (
          <Badge tone="info">
            <Loader2 size={12} className="spin" /> {b.message || 'uploading'}
            {progress(b.done_bytes, b.total_bytes)}
          </Badge>
        )}
        {b.state === 'failed' && (
          <Badge tone="error" >
            failed
          </Badge>
        )}
        {b.error && <span className="block small text-error">{b.error}</span>}
      </td>
      <td className="actions">
        {b.state === 'ready' && (
          <>
            <a className="btn btn-sm" href={artifactsApi.backupDownloadUrl(b.id)} download title="Download">
              <Download size={14} />
            </a>
            <button className="btn btn-sm" onClick={() => setAsk('restore')}>
              <ArchiveRestore size={14} /> Restore as new device
            </button>
          </>
        )}
        <button className="btn btn-sm btn-danger-ghost" onClick={() => setAsk('delete')} aria-label={`Delete backup ${b.name}`}>
          <Trash2 size={14} />
        </button>
        {ask === 'delete' && (
          <Confirm
            title="Delete backup?"
            danger
            confirmLabel="Delete"
            busy={busy}
            text={<>The off-node backup “{b.name}” is deleted. Local copies on a node (if the device still exists) are kept.</>}
            onClose={() => setAsk(null)}
            onConfirm={del}
          />
        )}
        {ask === 'restore' && <RestoreModal b={b} onClose={() => setAsk(null)} />}
      </td>
    </tr>
  )
}

function RestoreModal({ b, onClose }: { b: OffNodeBackup; onClose: () => void }) {
  const opts = useCreateOptions()
  const [name, setName] = useState(`${b.device.name} restored`)
  const [node, setNode] = useState('')
  const [disk, setDisk] = useState(Math.max(b.resources.storage_gb, b.min_storage_gb))
  const [busy, setBusy] = useState(false)
  const qc = useQueryClient()
  const navigate = useNavigate()
  const toast = useToast()
  const nodes = (opts.data?.nodes ?? []).filter((n) => n.status === 'online' && n.drivers.includes(b.driver))
  const submit = async () => {
    setBusy(true)
    try {
      const d = await artifactsApi.restoreBackup(b.id, { name: name.trim(), node_id: node || undefined, resources: { storage_gb: disk } })
      upsertDevice(qc, d)
      qc.invalidateQueries({ queryKey: qk.me })
      qc.invalidateQueries({ queryKey: qkA.backups(false) })
      toast('Restoring as a new device')
      navigate(`/devices/${d.id}`)
    } catch (e) {
      toast(errorMessage(e), 'error')
      setBusy(false)
    }
  }
  return (
    <Modal
      title="Restore as new device"
      onClose={onClose}
      footer={
        <>
          <button className="btn" onClick={onClose}>
            Cancel
          </button>
          <button className="btn btn-primary" disabled={busy || !name.trim() || disk < b.min_storage_gb} onClick={submit}>
            {busy && <Loader2 size={14} className="spin" />} Restore
          </button>
        </>
      }
    >
      <Field label="Device name">
        <input value={name} maxLength={100} onChange={(e) => setName(e.target.value)} />
      </Field>
      <Field label="Node" hint={`Needs the ${b.driver} driver on ${b.arch || 'the same'} architecture.`}>
        <select value={node} onChange={(e) => setNode(e.target.value)}>
          <option value="">Automatic</option>
          {nodes.map((n) => (
            <option key={n.id} value={n.id}>
              {n.name}
            </option>
          ))}
        </select>
      </Field>
      <Field label="Disk (GB)" hint={`At least ${b.min_storage_gb || b.resources.storage_gb} GB.`}>
        <input type="number" min={b.min_storage_gb} value={disk} onChange={(e) => setDisk(Number(e.target.value) || 0)} />
      </Field>
      <p className="muted small">
        The new device gets {b.resources.vcpus} vCPU and {b.resources.ram_mb} MB RAM like the original, and the original's password and
        users. It counts against your quota like any new device.
      </p>
    </Modal>
  )
}
