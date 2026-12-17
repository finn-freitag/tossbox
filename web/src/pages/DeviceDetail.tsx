import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { ArrowLeft, Pencil } from 'lucide-react'
import { useDevice, useMe, usePatchDevice } from '../api/hooks'
import type { Device, Priority } from '../api/types'
import { Backups } from '../components/Backups'
import { MoveBanner, MoveButton, ResizeButton, ResizeState, SaveAsTemplateButton } from '../components/DeviceExtras'
import { DeviceActions, Expiry, PasswordReset, PowerSwitch, ServiceRows } from '../components/DeviceParts'
import { FolderChip, FolderSelect, PreemptionNotice, PriorityBadge, PrioritySelect, TagChips, TagInput } from '../components/Org'
import { ExtendButtons } from '../components/Extend'
import { ShareButton, SharedBadge } from '../components/Sharing'
import { ErrorBox, Field, Loading, Modal, OsIcon, StateBadge, useToast } from '../components/ui'
import { can, driverLabel, errorMessage, fmtDate, fmtMB } from '../util'

export function DeviceDetailPage() {
  const { id = '' } = useParams()
  const q = useDevice(id)
  const navigate = useNavigate()
  if (q.isPending) return <Loading />
  if (q.isError) return <ErrorBox error={q.error} retry={() => q.refetch()} />
  const d = q.data
  return (
    <div className="page">
      <div className="page-head">
        <div>
          <Link to="/" className="back">
            <ArrowLeft size={16} /> Devices
          </Link>
          <div className="row gap-sm">
            <OsIcon family={d.template.family} size={36} />
            <div>
              <h1>{d.name}</h1>
              <span className="muted small">{d.fqdn}</span>
            </div>
          </div>
        </div>
        <div className="row gap-sm">
          <SharedBadge device={d} />
          <StateBadge state={d.state} ready={d.ready} />
          <PowerSwitch device={d} />
        </div>
      </div>
      {d.status_message && <p className="muted">{d.status_message}</p>}
      <MoveBanner device={d} />
      <PreemptionNotice device={d} />

      <div className="detail-grid">
        <section className="card section">
          <h2 className="section-title">Connect</h2>
          <ServiceRows device={d} />
          <PasswordReset device={d} />
          <DeviceActions device={d} onDeleted={() => navigate('/')} />
        </section>

        <section className="card section">
          <h2 className="section-title">Details</h2>
          <dl className="dl">
            <dt>Template</dt>
            <dd>{d.template.name}</dd>
            <dt>Driver</dt>
            <dd>{driverLabel(d.driver)}</dd>
            <dt>Node</dt>
            <dd>{d.node?.name ?? 'unscheduled'}</dd>
            <dt>Owner</dt>
            <dd>{d.owner.username}</dd>
            <dt>Folder</dt>
            <dd>{d.folder ? <FolderChip folder={d.folder} /> : <span className="muted">none</span>}</dd>
            <dt>Priority</dt>
            <dd>
              <PriorityBadge priority={d.effective_priority ?? 'normal'} always />
              {!d.priority && d.effective_priority !== 'normal' && <span className="muted small"> (from its folder)</span>}
              {d.priority && d.folder && <span className="muted small"> (own setting)</span>}
            </dd>
            <dt>Tags</dt>
            <dd>{(d.tags?.length ?? 0) > 0 ? <TagChips tags={d.tags} /> : <span className="muted">none</span>}</dd>
            <dt>Resources</dt>
            <dd>
              {d.resources.vcpus} vCPU{d.resources.cpu_cap_percent ? ` (cap ${d.resources.cpu_cap_percent}% of node)` : ''}, {fmtMB(d.resources.ram_mb)} RAM,{' '}
              {d.resources.storage_gb} GB disk{d.gpu ? ', GPU' : ''}
              <ResizeState device={d} />
            </dd>
            {d.usage && (d.state === 'running' || d.usage.storage_used_mb > 0) && (
              <>
                <dt>Measured usage</dt>
                <dd>
                  {d.state === 'running' && (
                    <>
                      {fmtMB(d.usage.memory_used_mb)} RAM, {d.usage.cpu_cores} cores ({d.usage.cpu_percent}% of the node),{' '}
                    </>
                  )}
                  {fmtMB(d.usage.storage_used_mb)} disk
                </dd>
              </>
            )}
            <dt>Network</dt>
            <dd>{d.network_policy === 'offline' ? 'offline (no outbound traffic)' : 'internet (no access to private networks)'}</dd>
            <dt>Internal IP</dt>
            <dd>{d.internal_ip || '—'}</dd>
            <dt>Exposure</dt>
            <dd>
              {d.exposure === 'none' ? 'internal only' : d.exposure}
              {d.allowlist.length > 0 && <> · allow {d.allowlist.join(', ')}</>}
            </dd>
            <dt>License</dt>
            <dd>{d.license.mode === 'pool' ? `pool ${d.license.pool}` : d.license.mode === 'user_key' ? 'own key' : 'none'}</dd>
            <dt>Lifetime</dt>
            <dd>
              <Expiry device={d} />
              <ExtendButtons device={d} />
            </dd>
            <dt>Created</dt>
            <dd>{fmtDate(d.created_at)}</dd>
          </dl>
          <div className="row gap-xs wrap">
            {can(d, 'manager') && <EditButton device={d} />}
            {can(d, 'owner') && <ResizeButton device={d} />}
            {can(d, 'owner') && <SaveAsTemplateButton device={d} />}
            <MoveButton device={d} />
            <ShareButton device={d} />
          </div>
        </section>
      </div>
      <Backups device={d} />
    </div>
  )
}

function EditButton({ device }: { device: Device }) {
  const [open, setOpen] = useState(false)
  const [name, setName] = useState(device.name)
  const [ttl, setTtl] = useState(device.ttl_hours)
  const [allow, setAllow] = useState(device.allowlist.join('\n'))
  const [tags, setTags] = useState(device.tags ?? [])
  const [folderId, setFolderId] = useState(device.folder?.id ?? '')
  const [priority, setPriority] = useState<Priority | ''>(device.priority ?? '')
  const patch = usePatchDevice()
  const toast = useToast()
  const isAdmin = useMe().data?.role === 'admin'
  const save = () =>
    patch.mutate(
      {
        id: device.id,
        req: {
          name: name.trim(),
          ...(can(device, 'owner')
            ? {
                ttl_hours: ttl,
                tags,
                ...(folderId !== (device.folder?.id ?? '') ? { folder_id: folderId } : {}),
                ...(priority !== (device.priority ?? '') ? { priority } : {}),
              }
            : { tags }),
          allowlist: allow
            .split(/[\s,]+/)
            .map((s) => s.trim())
            .filter(Boolean),
        },
      },
      {
        onSuccess: () => {
          toast('Saved')
          setOpen(false)
        },
        onError: (e) => toast(errorMessage(e), 'error'),
      },
    )
  return (
    <>
      <button
        className="btn btn-sm"
        onClick={() => {
          setName(device.name)
          setTtl(device.ttl_hours)
          setAllow(device.allowlist.join('\n'))
          setTags(device.tags ?? [])
          setFolderId(device.folder?.id ?? '')
          setPriority(device.priority ?? '')
          setOpen(true)
        }}
      >
        <Pencil size={14} /> Edit
      </button>
      {open && (
        <Modal
          title="Edit device"
          onClose={() => setOpen(false)}
          footer={
            <>
              <button className="btn" onClick={() => setOpen(false)}>
                Cancel
              </button>
              <button className="btn btn-primary" disabled={patch.isPending || !name.trim()} onClick={save}>
                Save
              </button>
            </>
          }
        >
          <Field label="Display name" hint={`The hostname stays ${device.hostname}.`}>
            <input value={name} onChange={(e) => setName(e.target.value)} />
          </Field>
          {can(device, 'owner') && (
            <Field label="Auto-delete after (hours from creation, 0 = never)">
              <input type="number" min={0} value={ttl} onChange={(e) => setTtl(Math.max(0, Number(e.target.value) || 0))} />
            </Field>
          )}
          {can(device, 'owner') && (
            <>
              <Field label="Folder">
                <FolderSelect value={folderId} onChange={setFolderId} ownerId={device.owner.id} />
              </Field>
              <Field
                label="Priority"
                hint="Low devices are stopped first when a node runs out of RAM; a device only makes room for lower priorities. Critical (admins only) is never stopped automatically."
              >
                <PrioritySelect value={priority} onChange={setPriority} inheritLabel="from the folder (else normal)" disabled={device.priority === 'critical' && !isAdmin} />
              </Field>
            </>
          )}
          <Field label="Tags" hint="Free-form labels (a-z, 0-9, space, - _ .), at most 20.">
            <TagInput value={tags} onChange={setTags} />
          </Field>
          {device.exposure !== 'none' && (
            <Field label="IP allowlist" hint="CIDRs, one per line. Empty = everyone.">
              <textarea rows={3} value={allow} onChange={(e) => setAllow(e.target.value)} />
            </Field>
          )}
        </Modal>
      )}
    </>
  )
}
