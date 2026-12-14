import { useState } from 'react'
import { useNavigate } from 'react-router'
import { useQueryClient } from '@tanstack/react-query'
import { ArrowRightLeft, LayoutTemplate, Loader2, Maximize2, Truck, X } from 'lucide-react'
import { api } from '../api/client'
import { artifactsApi } from '../api/artifacts'
import type { ResizeApply } from '../api/artifacts'
import { upsertDevice, useBackupAction, useMe, useNodes } from '../api/hooks'
import type { Device } from '../api/types'
import { errorMessage, fmtMB } from '../util'
import { CheckRow } from './CheckRow'
import { Field, Modal, useToast } from './ui'

/** Banner while the device is being moved to another node. */
export function MoveBanner({ device }: { device: Device }) {
  const m = device.move
  const me = useMe()
  const qc = useQueryClient()
  const toast = useToast()
  const [busy, setBusy] = useState(false)
  if (!m) return null
  const label =
    m.state === 'queued' ? 'Waiting to start' : m.state === 'exporting' ? 'Stopping and backing up on the current node' : 'Restoring on the new node'
  return (
    <p className="small row gap-xs notice notice-info">
      <Loader2 size={14} className="spin" />
      Moving to node {m.target.name ?? m.target.id}: {m.message || label}. The device is unavailable until the move is done.
      {me.data?.role === 'admin' && (
        <button
          className="btn btn-sm"
          disabled={busy}
          onClick={async () => {
            setBusy(true)
            try {
              await artifactsApi.cancelMove(m.id)
              qc.invalidateQueries({ queryKey: ['devices', device.id] })
              toast('Move cancelled')
            } catch (e) {
              toast(errorMessage(e), 'error')
            } finally {
              setBusy(false)
            }
          }}
        >
          <X size={14} /> Cancel move
        </button>
      )}
    </p>
  )
}

/** Applied vs. requested resources, shown in the details list. */
export function ResizeState({ device }: { device: Device }) {
  const r = device.resize
  if (!r) return null
  const a = r.applied
  const differs =
    a && (a.vcpus !== device.resources.vcpus || a.ram_mb !== device.resources.ram_mb || a.storage_gb !== device.resources.storage_gb)
  return (
    <>
      {(r.pending || r.restart_pending) && (
        <span className="block small muted">
          {r.restart_pending ? 'Restarting to apply the new size…' : 'Applies at the next restart.'}
          {differs && a && ` Now: ${a.vcpus} vCPU, ${fmtMB(a.ram_mb)} RAM, ${a.storage_gb} GB disk.`}
        </span>
      )}
      {r.error && <span className="block small text-error">{r.error}</span>}
    </>
  )
}

export function ResizeButton({ device }: { device: Device }) {
  const [open, setOpen] = useState(false)
  const c = device.resize?.capabilities
  if (!c || (!c.cpu_ram && !c.disk) || device.state === 'destroying' || device.move) return null
  return (
    <>
      <button className="btn btn-sm" onClick={() => setOpen(true)}>
        <Maximize2 size={14} /> Resize
      </button>
      {open && <ResizeModal device={device} onClose={() => setOpen(false)} />}
    </>
  )
}

function ResizeModal({ device, onClose }: { device: Device; onClose: () => void }) {
  const c = device.resize!.capabilities
  const [vcpus, setVcpus] = useState(device.resources.vcpus)
  const [ram, setRam] = useState(device.resources.ram_mb)
  const [disk, setDisk] = useState(device.resources.storage_gb)
  const [restartNow, setRestartNow] = useState(false)
  const toast = useToast()
  const running = device.power === 'running'
  const cpuChanged = vcpus !== device.resources.vcpus || ram !== device.resources.ram_mb
  const diskChanged = disk !== device.resources.storage_gb
  const needsStop = running && ((cpuChanged && !c.cpu_ram_live) || (diskChanged && !c.disk_live))
  const apply: ResizeApply = needsStop ? (restartNow ? 'restart' : 'next_restart') : 'auto'
  const resize = useBackupAction(() => artifactsApi.resize(device.id, { vcpus, ram_mb: ram, storage_gb: disk, apply }))
  const submit = () =>
    resize.mutate(undefined, {
      onSuccess: () => {
        toast(needsStop && !restartNow ? 'Saved; applies at the next restart' : 'Resizing')
        onClose()
      },
      onError: (e) => toast(errorMessage(e), 'error'),
    })
  return (
    <Modal
      title="Resize device"
      onClose={onClose}
      footer={
        <>
          <button className="btn" onClick={onClose}>
            Cancel
          </button>
          <button className="btn btn-primary" disabled={resize.isPending || (!cpuChanged && !diskChanged) || disk < device.resources.storage_gb} onClick={submit}>
            {resize.isPending && <Loader2 size={14} className="spin" />} Resize
          </button>
        </>
      }
    >
      {c.cpu_ram && (
        <>
          <Field label="vCPUs">
            <input type="number" min={1} value={vcpus} onChange={(e) => setVcpus(Math.max(1, Number(e.target.value) || 1))} />
          </Field>
          <Field label="RAM (MB)">
            <input type="number" min={128} step={256} value={ram} onChange={(e) => setRam(Math.max(128, Number(e.target.value) || 128))} />
          </Field>
        </>
      )}
      {c.disk && (
        <Field label="Disk (GB)" hint="Disks can only grow. The guest grows its partition at the next boot (cloud-init).">
          <input type="number" min={device.resources.storage_gb} value={disk} onChange={(e) => setDisk(Number(e.target.value) || 0)} />
        </Field>
      )}
      {needsStop && (
        <>
          <p className="muted small">The {device.driver} driver can't apply this while the device is running.</p>
          <CheckRow
            checked={restartNow}
            onChange={setRestartNow}
            label="Restart the device now to apply it"
            hint="Otherwise the change is applied the next time the device is stopped."
          />
        </>
      )}
    </Modal>
  )
}

export function SaveAsTemplateButton({ device }: { device: Device }) {
  const [open, setOpen] = useState(false)
  if (!device.image_capture || device.move) return null
  return (
    <>
      <button className="btn btn-sm" onClick={() => setOpen(true)}>
        <LayoutTemplate size={14} /> Save as template
      </button>
      {open && <SaveTemplateModal device={device} onClose={() => setOpen(false)} />}
    </>
  )
}

function SaveTemplateModal({ device, onClose }: { device: Device; onClose: () => void }) {
  const [name, setName] = useState(device.name)
  const [description, setDescription] = useState('')
  const [generalize, setGeneralize] = useState(true)
  const [backup, setBackup] = useState('')
  const [busy, setBusy] = useState(false)
  const toast = useToast()
  const navigate = useNavigate()
  const ready = (device.backups?.items ?? []).filter((b) => b.state === 'ready')
  const submit = async () => {
    setBusy(true)
    try {
      await artifactsApi.saveAsTemplate(device.id, { name: name.trim(), description, generalize, backup_id: backup || undefined })
      toast('Saving as template')
      navigate('/templates')
    } catch (e) {
      toast(errorMessage(e), 'error')
      setBusy(false)
    }
  }
  return (
    <Modal
      title="Save as template"
      onClose={onClose}
      footer={
        <>
          <button className="btn" onClick={onClose}>
            Cancel
          </button>
          <button className="btn btn-primary" disabled={busy || !name.trim()} onClick={submit}>
            {busy && <Loader2 size={14} className="spin" />} Save as template
          </button>
        </>
      }
    >
      <Field label="Template name">
        <input value={name} maxLength={100} onChange={(e) => setName(e.target.value)} />
      </Field>
      <Field label="Description (optional)">
        <textarea rows={2} value={description} maxLength={1000} onChange={(e) => setDescription(e.target.value)} />
      </Field>
      {ready.length > 0 && (
        <Field label="Source">
          <select value={backup} onChange={(e) => setBackup(e.target.value)}>
            <option value="">Current disks</option>
            {ready.map((b) => (
              <option key={b.id} value={b.id}>
                Backup {b.name || (b.scheduled ? 'Scheduled' : 'Backup')}
              </option>
            ))}
          </select>
        </Field>
      )}
      <CheckRow
        checked={generalize}
        onChange={setGeneralize}
        label="Generalize"
        hint="Removes the machine identity (machine-id, SSH host keys, cloud-init state, logs) so every new device gets its own. Windows can't be generalized here: run sysprep in the guest first."
      />
      {device.state === 'running' && !backup && (
        <p className="muted small">The device keeps running (it is paused briefly). For a clean image, stop it first.</p>
      )}
      <p className="muted small">The new template appears under Templates and in Create device, for you only.</p>
    </Modal>
  )
}

/** Admin: move the device to another node. */
export function MoveButton({ device }: { device: Device }) {
  const me = useMe()
  const [open, setOpen] = useState(false)
  if (me.data?.role !== 'admin' || device.move || device.state === 'destroying' || !device.backups?.export_supported) return null
  return (
    <>
      <button className="btn btn-sm" onClick={() => setOpen(true)}>
        <Truck size={14} /> Move to node
      </button>
      {open && <MoveModal device={device} onClose={() => setOpen(false)} />}
    </>
  )
}

function MoveModal({ device, onClose }: { device: Device; onClose: () => void }) {
  const nodes = useNodes()
  const [target, setTarget] = useState('')
  const [busy, setBusy] = useState(false)
  const qc = useQueryClient()
  const toast = useToast()
  const candidates = (nodes.data ?? []).filter(
    (n) => n.id !== device.node?.id && n.status === 'online' && !n.draining && n.capabilities?.drivers.some((d) => d.name === device.driver && d.backup_artifacts),
  )
  const submit = async () => {
    setBusy(true)
    try {
      await artifactsApi.move(device.id, target || undefined)
      upsertDevice(qc, await api.device(device.id))
      toast('Moving device')
      onClose()
    } catch (e) {
      toast(errorMessage(e), 'error')
      setBusy(false)
    }
  }
  return (
    <Modal
      title="Move device to another node"
      onClose={onClose}
      footer={
        <>
          <button className="btn" onClick={onClose}>
            Cancel
          </button>
          <button className="btn btn-primary" disabled={busy} onClick={submit}>
            {busy ? <Loader2 size={14} className="spin" /> : <ArrowRightLeft size={14} />} Move
          </button>
        </>
      }
    >
      <Field label="Target node" hint="Automatic picks a node with the same driver and architecture and enough capacity.">
        <select value={target} onChange={(e) => setTarget(e.target.value)}>
          <option value="">Automatic</option>
          {candidates.map((n) => (
            <option key={n.id} value={n.id}>
              {n.name}
            </option>
          ))}
        </select>
      </Field>
      <p className="muted small">
        The device is stopped, backed up and restored on the target with the same hostname, ports and password, then deleted on{' '}
        {device.node?.name}. It is unavailable meanwhile. If anything fails it stays on {device.node?.name}.
      </p>
    </Modal>
  )
}
