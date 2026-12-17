import { useState } from 'react'
import type { FormEvent } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Bell, Loader2, Pencil, Plus, Send, Trash2 } from 'lucide-react'
import { api } from '../api/client'
import type { ChannelType, NotificationChannel, NotificationSettings } from '../api/types'
import { errorMessage, fmtRelative } from '../util'
import { Badge, ChipSelect, Confirm, Empty, ErrorBox, Field, Loading, Modal, Switch, useToast } from './ui'

export const eventLabel: Record<string, string> = {
  'device.expiring': 'expires soon',
  'device.ready': 'ready',
  'device.expired': 'expired',
  'device.deleted': 'deleted',
  'device.failed': 'failed',
  'backup.created': 'backup created',
  'backup.failed': 'backup failed',
  'backup.export_failed': 'off-node copy failed',
  'template.ready': 'template ready',
  'template.failed': 'template failed',
  'device.moved': 'moved',
  'device.move_failed': 'move failed',
  'device.preempted': 'stopped by preemption',
  'device.start_failed': 'start failed',
  'node.offline': 'node offline',
  'node.online': 'node back online',
}

const ADMIN_EVENTS = Object.keys(eventLabel)
const typeLabel: Record<ChannelType, string> = { webhook: 'Webhook', ntfy: 'ntfy', email: 'Email' }

const channelsKey = (global: boolean) => ['notification-channels', global] as const
const settingsKey = ['notification-settings'] as const

export const useNotificationSettings = () => useQuery({ queryKey: settingsKey, queryFn: api.notificationSettings })

/** Notification channels of the caller (global: the admin channels). */
export function NotificationChannels({ global }: { global: boolean }) {
  const q = useQuery({ queryKey: channelsKey(global), queryFn: () => api.channels(global) })
  const st = useNotificationSettings()
  const [editing, setEditing] = useState<NotificationChannel | 'new' | null>(null)
  const [del, setDel] = useState<NotificationChannel | null>(null)
  const [testing, setTesting] = useState('')
  const qc = useQueryClient()
  const toast = useToast()
  const events = global ? ADMIN_EVENTS : (st.data?.events ?? [])
  const refresh = () => qc.invalidateQueries({ queryKey: channelsKey(global) })

  const test = async (c: NotificationChannel) => {
    setTesting(c.id)
    try {
      await api.testChannel(global, c.id)
      toast(`Test sent to ${c.name}`)
    } catch (e) {
      toast(errorMessage(e), 'error')
    } finally {
      setTesting('')
      refresh()
    }
  }
  const toggle = async (c: NotificationChannel, enabled: boolean) => {
    try {
      await api.patchChannel(global, c.id, { enabled })
      refresh()
    } catch (e) {
      toast(errorMessage(e), 'error')
    }
  }

  return (
    <section className="card section">
      <div className="backups-head">
        <h2 className="section-title">{global ? 'Global notification channels' : 'Notifications'}</h2>
        <button className="btn btn-sm btn-primary" onClick={() => setEditing('new')}>
          <Plus size={14} /> Add channel
        </button>
      </div>
      <p className="muted small">
        {global
          ? 'Admin channels get the selected events of all devices, plus node offline / back online.'
          : 'Get told when your devices (and devices shared with you) are about to expire, become ready, fail, or when backups finish.'}
        {st.data && !st.data.links_available && ' Set TOSSBOX_PUBLIC_URL to include links and one-click extend buttons.'}
      </p>
      {!global && <LeadTime />}
      {q.isPending ? (
        <Loading />
      ) : q.isError ? (
        <ErrorBox error={q.error} retry={() => q.refetch()} />
      ) : q.data.length === 0 ? (
        <Empty icon={<Bell size={28} />} title="No channels yet" />
      ) : (
        <div className="table-wrap">
          <table className="table">
            <tbody>
              {q.data.map((c) => (
                <tr key={c.id}>
                  <td>
                    <strong>{c.name}</strong> <Badge>{typeLabel[c.type]}</Badge>
                    <div className="muted small truncate">{c.config.url ?? (c.config.topic ? `${c.config.server}/${c.config.topic}` : c.config.address)}</div>
                  </td>
                  <td className="small">{c.events.map((e) => eventLabel[e] ?? e).join(', ') || 'no events'}</td>
                  <td className="small">
                    {c.last_error ? (
                      <span className="text-error" title={c.last_error}>
                        failed: {c.last_error}
                      </span>
                    ) : c.last_sent_at ? (
                      <span className="muted">sent {fmtRelative(c.last_sent_at)}</span>
                    ) : null}
                  </td>
                  <td className="right nowrap">
                    <Switch checked={c.enabled} onChange={(v) => toggle(c, v)} label={`${c.enabled ? 'Disable' : 'Enable'} ${c.name}`} />
                    <button className="icon-btn" aria-label={`Send a test to ${c.name}`} title="Send test" disabled={testing === c.id} onClick={() => test(c)}>
                      {testing === c.id ? <Loader2 size={14} className="spin" /> : <Send size={14} />}
                    </button>
                    <button className="icon-btn" aria-label={`Edit ${c.name}`} onClick={() => setEditing(c)}>
                      <Pencil size={14} />
                    </button>
                    <button className="icon-btn" aria-label={`Delete ${c.name}`} onClick={() => setDel(c)}>
                      <Trash2 size={14} />
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {editing && (
        <ChannelEditor
          global={global}
          channel={editing === 'new' ? null : editing}
          events={events}
          emailAvailable={st.data?.email_available ?? false}
          onClose={() => setEditing(null)}
          onSaved={refresh}
        />
      )}
      {del && (
        <Confirm
          title="Delete channel?"
          danger
          confirmLabel="Delete"
          text={`${del.name} won't get notifications any more.`}
          onClose={() => setDel(null)}
          onConfirm={async () => {
            try {
              await api.deleteChannel(global, del.id)
              refresh()
            } catch (e) {
              toast(errorMessage(e), 'error')
            }
            setDel(null)
          }}
        />
      )}
    </section>
  )
}

function LeadTime() {
  const st = useNotificationSettings()
  const qc = useQueryClient()
  const toast = useToast()
  const [value, setValue] = useState<number | null>(null)
  if (!st.data) return null
  const v = value ?? st.data.expiry_lead_minutes
  const save = async () => {
    try {
      const s: NotificationSettings = await api.putNotificationSettings(v)
      qc.setQueryData(settingsKey, s)
      setValue(null)
      toast('Saved')
    } catch (e) {
      toast(errorMessage(e), 'error')
    }
  }
  return (
    <div className="row gap-sm lead-time">
      <Field label="Warn before a device expires (minutes, 0 = never)">
        <input type="number" min={0} max={10080} value={v} onChange={(e) => setValue(Math.max(0, Math.floor(Number(e.target.value) || 0)))} />
      </Field>
      <button className="btn btn-sm" disabled={value === null || value === st.data.expiry_lead_minutes} onClick={save}>
        Save
      </button>
    </div>
  )
}

function ChannelEditor({
  global,
  channel,
  events,
  emailAvailable,
  onClose,
  onSaved,
}: {
  global: boolean
  channel: NotificationChannel | null
  events: string[]
  emailAvailable: boolean
  onClose: () => void
  onSaved: () => void
}) {
  const [type, setType] = useState<ChannelType>(channel?.type ?? 'ntfy')
  const [name, setName] = useState(channel?.name ?? '')
  const [config, setConfig] = useState<Record<string, string>>(channel?.config ?? { server: 'https://ntfy.sh' })
  const [secret, setSecret] = useState('')
  const [clearSecret, setClearSecret] = useState(false)
  const [selected, setSelected] = useState<string[]>(channel?.events ?? events.filter((e) => !e.startsWith('node.')))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const set = (k: string) => (e: { target: { value: string } }) => setConfig({ ...config, [k]: e.target.value })

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    const req = {
      name: name.trim(),
      config,
      events: selected,
      ...(secret ? { secret } : clearSecret ? { secret: '' } : {}),
    }
    try {
      if (channel) await api.patchChannel(global, channel.id, req)
      else await api.createChannel(global, { ...req, type })
      onSaved()
      onClose()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Modal title={channel ? `Edit ${channel.name}` : 'Add notification channel'} onClose={onClose} wide>
      <form className="stack" onSubmit={submit}>
        {!channel && (
          <Field label="Type">
            <div className="seg" role="radiogroup" aria-label="Channel type">
              {(['ntfy', 'webhook', 'email'] as const).map((t) => (
                <button
                  key={t}
                  type="button"
                  role="radio"
                  aria-checked={type === t}
                  className={type === t ? 'on' : ''}
                  disabled={t === 'email' && !emailAvailable}
                  title={t === 'email' && !emailAvailable ? 'Email is not configured on this server' : undefined}
                  onClick={() => {
                    setType(t)
                    setConfig(t === 'ntfy' ? { server: 'https://ntfy.sh' } : {})
                  }}
                >
                  {typeLabel[t]}
                </button>
              ))}
            </div>
          </Field>
        )}
        <Field label="Name">
          <input value={name} onChange={(e) => setName(e.target.value)} required maxLength={100} placeholder={type === 'ntfy' ? 'Phone' : ''} />
        </Field>
        {type === 'ntfy' && (
          <div className="grid-3">
            <Field label="Server">
              <input value={config.server ?? ''} onChange={set('server')} placeholder="https://ntfy.sh" />
            </Field>
            <Field label="Topic" hint="Letters, digits, - and _. Pick something hard to guess on public servers.">
              <input value={config.topic ?? ''} onChange={set('topic')} required pattern="[A-Za-z0-9_\-]{1,64}" />
            </Field>
            <Field label="Access token (optional)" hint={channel?.has_secret ? 'A token is set; leave empty to keep it.' : undefined}>
              <input type="password" value={secret} onChange={(e) => setSecret(e.target.value)} autoComplete="off" />
            </Field>
          </div>
        )}
        {type === 'webhook' && (
          <>
            <Field label="URL" hint="Receives a JSON POST per event.">
              <input type="url" value={config.url ?? ''} onChange={set('url')} required placeholder="https://example.com/hooks/tossbox" />
            </Field>
            <Field
              label="Signing secret (optional)"
              hint={
                <>
                  Signs each request: <code>X-Tossbox-Signature: sha256=…</code> (HMAC-SHA256 of the body).
                  {channel?.has_secret && ' A secret is set; leave empty to keep it.'}
                </>
              }
            >
              <input type="password" value={secret} onChange={(e) => setSecret(e.target.value)} autoComplete="off" />
            </Field>
          </>
        )}
        {type === 'email' && (
          <Field label="Email address">
            <input type="email" value={config.address ?? ''} onChange={set('address')} required />
          </Field>
        )}
        {channel?.has_secret && type !== 'email' && (
          <label className="check">
            <input type="checkbox" checked={clearSecret} onChange={(e) => setClearSecret(e.target.checked)} disabled={!!secret} /> Remove the stored{' '}
            {type === 'ntfy' ? 'token' : 'secret'}
          </label>
        )}
        <Field label="Events">
          <ChipSelect options={events} value={selected} onChange={setSelected} />
        </Field>
        <p className="muted small">{selected.map((e) => eventLabel[e] ?? e).join(', ')}</p>
        {error && (
          <div className="alert alert-error" role="alert">
            {error}
          </div>
        )}
        <div className="row gap-sm">
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button className="btn btn-primary" disabled={busy || !name.trim()}>
            {busy && <Loader2 size={14} className="spin" />} Save
          </button>
        </div>
      </form>
    </Modal>
  )
}
