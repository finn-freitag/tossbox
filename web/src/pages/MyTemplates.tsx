import { useState } from 'react'
import { Link } from 'react-router'
import { useQueryClient } from '@tanstack/react-query'
import { LayoutTemplate, Loader2, Pencil, Plus, Trash2 } from 'lucide-react'
import { artifactsApi, fmtBytes, progress, useUserTemplates } from '../api/artifacts'
import type { UserTemplate } from '../api/artifacts'
import { qk, useMe } from '../api/hooks'
import { CheckRow } from '../components/CheckRow'
import { Badge, Confirm, Empty, ErrorBox, Field, Loading, Modal, OsIcon, useToast } from '../components/ui'
import { errorMessage, fmtDate } from '../util'

/** Personal templates made with "Save as template". */
export function MyTemplatesPage() {
  const me = useMe()
  const admin = me.data?.role === 'admin'
  const [all, setAll] = useState(false)
  const q = useUserTemplates(all && admin)
  return (
    <div className="page">
      <div className="page-head">
        <div>
          <h1>My templates</h1>
          <p className="muted">Images saved from your devices. Create new devices from them like from any template.</p>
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
        <Empty icon={<LayoutTemplate size={32} />} title="No personal templates">
          Open a device and choose “Save as template”.
        </Empty>
      ) : (
        <div className="card table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th>Template</th>
                <th>Based on</th>
                <th>Size</th>
                <th>State</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {q.data.map((t) => (
                <TemplateLine key={t.id} t={t} admin={admin} me={me.data?.id ?? ''} />
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

function TemplateLine({ t, admin, me }: { t: UserTemplate; admin: boolean; me: string }) {
  const [ask, setAsk] = useState<'delete' | 'edit' | null>(null)
  const [busy, setBusy] = useState(false)
  const qc = useQueryClient()
  const toast = useToast()
  const mine = t.owner.id === me
  const refresh = () => {
    qc.invalidateQueries({ queryKey: ['user-templates'] })
    qc.invalidateQueries({ queryKey: qk.createOptions })
    qc.invalidateQueries({ queryKey: qk.templates })
  }
  const del = async () => {
    setBusy(true)
    try {
      await artifactsApi.deleteUserTemplate(t.id)
      refresh()
      toast('Template deleted')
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
          <OsIcon family={t.family} size={20} />
          <span>
            <strong>{t.name}</strong> {t.shared && <Badge tone="info">shared</Badge>}
            {!mine && <span className="muted small"> · {t.owner.username}</span>}
            {t.description && <span className="block muted small">{t.description}</span>}
            <span className="block muted small">
              {fmtDate(t.created_at)} · {t.driver}/{t.arch || '?'} · min. {t.min_storage_gb} GB{t.generalized ? ' · generalized' : ''}
            </span>
          </span>
        </div>
      </td>
      <td>{t.based_on.name || t.based_on.id}</td>
      <td>{t.state === 'ready' ? fmtBytes(t.size_bytes) : '—'}</td>
      <td>
        {t.state === 'ready' && <Badge tone="ok">ready</Badge>}
        {t.state === 'capturing' && (
          <Badge tone="info">
            <Loader2 size={12} className="spin" /> {t.message || 'capturing'}
            {progress(t.done_bytes, t.total_bytes)}
          </Badge>
        )}
        {t.state === 'failed' && <Badge tone="error">failed</Badge>}
        {t.error && <span className="block small text-error">{t.error}</span>}
      </td>
      <td className="actions">
        {t.state === 'ready' && (
          <Link className="btn btn-sm" to={`/devices/new?template=${encodeURIComponent(t.template_id)}`}>
            <Plus size={14} /> Create device
          </Link>
        )}
        {(mine || admin) && (
          <>
            <button className="btn btn-sm" onClick={() => setAsk('edit')} aria-label={`Edit ${t.name}`}>
              <Pencil size={14} />
            </button>
            <button className="btn btn-sm btn-danger-ghost" onClick={() => setAsk('delete')} aria-label={`Delete ${t.name}`}>
              <Trash2 size={14} />
            </button>
          </>
        )}
        {ask === 'delete' && (
          <Confirm
            title="Delete template?"
            danger
            confirmLabel="Delete"
            busy={busy}
            text={
              <>
                “{t.name}” and its image are deleted{t.state === 'capturing' ? ' and the capture is cancelled' : ''}. Devices created from it keep
                working.
              </>
            }
            onClose={() => setAsk(null)}
            onConfirm={del}
          />
        )}
        {ask === 'edit' && <EditTemplate t={t} admin={admin} onClose={() => setAsk(null)} onSaved={refresh} />}
      </td>
    </tr>
  )
}

function EditTemplate({ t, admin, onClose, onSaved }: { t: UserTemplate; admin: boolean; onClose: () => void; onSaved: () => void }) {
  const [name, setName] = useState(t.name)
  const [description, setDescription] = useState(t.description)
  const [shared, setShared] = useState(t.shared)
  const [busy, setBusy] = useState(false)
  const toast = useToast()
  const save = async () => {
    setBusy(true)
    try {
      await artifactsApi.updateUserTemplate(t.id, { name: name.trim(), description, ...(admin ? { shared } : {}) })
      onSaved()
      toast('Saved')
      onClose()
    } catch (e) {
      toast(errorMessage(e), 'error')
      setBusy(false)
    }
  }
  return (
    <Modal
      title="Edit template"
      onClose={onClose}
      footer={
        <>
          <button className="btn" onClick={onClose}>
            Cancel
          </button>
          <button className="btn btn-primary" disabled={busy || !name.trim()} onClick={save}>
            Save
          </button>
        </>
      }
    >
      <Field label="Name">
        <input value={name} maxLength={100} onChange={(e) => setName(e.target.value)} />
      </Field>
      <Field label="Description">
        <textarea rows={2} value={description} maxLength={1000} onChange={(e) => setDescription(e.target.value)} />
      </Field>
      {admin && <CheckRow checked={shared} onChange={setShared} label="Share with all users" hint="Everyone can create devices from it." />}
    </Modal>
  )
}
