import { useEffect, useState } from 'react'
import { Download, ExternalLink, KeyRound, Loader2, Trash2 } from 'lucide-react'
import { api, downloadUrl, preemptionOffer } from '../api/client'
import { useDeleteDevice, useInfo, usePatchDevice, useResetDevicePassword } from '../api/hooks'
import type { Device, DeviceService, Preemption } from '../api/types'
import { can, errorMessage, fmtMB, fmtCountdown, serviceLabel } from '../util'
import { PreemptDialog } from './Org'
import { Confirm, CopyButton, Secret, Switch, useToast } from './ui'

export function PowerSwitch({ device }: { device: Device }) {
  const patch = usePatchDevice()
  const toast = useToast()
  const [offer, setOffer] = useState<Preemption | null>(null)
  const busy = patch.isPending
  const waiting = !!device.start_pending
  const disabled = busy || device.state === 'destroying' || device.state === 'destroyed' || !can(device, 'user')
  const run = (on: boolean, preempt: boolean) =>
    patch.mutate(
      { id: device.id, req: { power: on ? 'running' : 'stopped', ...(preempt ? { preempt: true } : {}) } },
      {
        onSuccess: () => setOffer(null),
        onError: (e) => {
          // Not enough room: offer to stop devices with a lower priority.
          const o = on && !preempt ? preemptionOffer(e) : null
          if (o) setOffer(o)
          else {
            setOffer(null)
            toast(errorMessage(e), 'error')
          }
        },
      },
    )
  return (
    <span className="row gap-xs">
      {(busy || waiting) && <Loader2 size={14} className="spin" aria-label={waiting ? 'Waiting for room' : undefined} />}
      <Switch
        checked={device.power === 'running' || waiting}
        disabled={disabled}
        label={device.power === 'running' || waiting ? `Turn ${device.name} off` : `Turn ${device.name} on`}
        onChange={(on) => run(on, false)}
      />
      {offer && <PreemptDialog offer={offer} busy={busy} onClose={() => setOffer(null)} onConfirm={() => run(true, true)} />}
    </span>
  )
}

export function ServiceRows({ device }: { device: Device }) {
  if (device.services.length === 0) return <p className="muted small">No services exposed.</p>
  return (
    <div className="services">
      {device.services.map((s) => (
        <ServiceRow key={s.name} s={s} exposure={device.exposure} />
      ))}
    </div>
  )
}

function ServiceRow({ s, exposure }: { s: DeviceService; exposure: Device['exposure'] }) {
  return (
    <div className="service">
      <span className="service-name">
        {serviceLabel[s.name] ?? s.name}
        {exposure !== 'public' && <small className="muted"> ({exposure === 'none' ? 'internal' : 'tailscale'})</small>}
      </span>
      <span className="service-connect">
        {s.connect ? (
          <>
            <code title={s.connect}>{s.connect}</code>
            <CopyButton value={s.connect} label={`Copy ${s.name} connection`} />
          </>
        ) : (
          <span className="muted small">port {s.port} (shared with you as viewer)</span>
        )}
      </span>
      {s.username && (
        <span className="service-cred">
          <code>{s.username}</code>
          <CopyButton value={s.username} label="Copy username" />
        </span>
      )}
      {s.password && (
        <span className="service-cred">
          <Secret value={s.password} />
        </span>
      )}
    </div>
  )
}

/** Reset button and progress of applying a new device password. */
export function PasswordReset({ device }: { device: Device }) {
  const reset = useResetDevicePassword()
  const toast = useToast()
  const [confirm, setConfirm] = useState(false)
  const pr = device.password_reset
  if (!device.services.some((s) => s.password) || !pr) return null
  const browser = device.template.family === 'browser'
  return (
    <div className="password-reset">
      {pr.pending && !pr.error && (
        <p className="small muted row gap-xs">
          <Loader2 size={14} className="spin" />
          {device.state === 'running' ? 'Applying the new password to the device…' : 'The new password is applied when the device runs.'}
        </p>
      )}
      {pr.pending && pr.error && (
        <p className="small text-error">The node couldn't apply the new password yet (it keeps retrying): {pr.error}</p>
      )}
      {pr.supported && (
        <button className="btn btn-sm" onClick={() => setConfirm(true)} disabled={reset.isPending || device.state === 'destroying'}>
          <KeyRound size={14} /> Reset password
        </button>
      )}
      {confirm && (
        <Confirm
          title="Reset password?"
          confirmLabel="Reset password"
          busy={reset.isPending}
          text={
            <>
              <strong>{device.name}</strong> gets a new random password for{' '}
              {device.services
                .filter((s) => s.password)
                .map((s) => serviceLabel[s.name] ?? s.name)
                .join(', ')}
              . The current password stops working.
              {browser && ' The browser restarts, so its open tabs and session are lost.'}
            </>
          }
          onClose={() => setConfirm(false)}
          onConfirm={() =>
            reset.mutate(device.id, {
              onSuccess: () => {
                toast('New password set')
                setConfirm(false)
              },
              onError: (e) => toast(errorMessage(e), 'error'),
            })
          }
        />
      )}
    </div>
  )
}

export function DeviceActions({ device, onDeleted, compact }: { device: Device; onDeleted?: () => void; compact?: boolean }) {
  const info = useInfo()
  const del = useDeleteDevice()
  const toast = useToast()
  const [confirm, setConfirm] = useState(false)
  const [guacBusy, setGuacBusy] = useState(false)
  const has = (n: string) => device.services.some((s) => s.name === n)
  const guacService = has('rdp') ? 'rdp' : has('vnc') ? 'vnc' : has('ssh') ? 'ssh' : null
  const connect = can(device, 'user')

  const openGuac = async () => {
    // Open the window synchronously (popup blockers), then point it at the URL.
    const w = window.open('', '_blank')
    // Guacamole must not be able to navigate the dashboard tab.
    if (w) w.opener = null
    setGuacBusy(true)
    try {
      const { url } = await api.guacamole(device.id, guacService ?? undefined)
      if (w) w.location.href = url
      else window.location.href = url
    } catch (e) {
      w?.close()
      toast(errorMessage(e), 'error')
    } finally {
      setGuacBusy(false)
    }
  }

  return (
    <div className="actions">
      {connect && info.data?.guacamole_enabled && guacService && (
        <button className="btn btn-sm" onClick={openGuac} disabled={guacBusy || device.state !== 'running'} title="Open in Guacamole">
          {guacBusy ? <Loader2 size={14} className="spin" /> : <ExternalLink size={14} />}
          {!compact && ' Guacamole'}
        </button>
      )}
      {connect && has('rdp') && (
        <a className="btn btn-sm" href={downloadUrl(`/devices/${device.id}/rdp`)} download title="Download .rdp file">
          <Download size={14} /> .rdp
        </a>
      )}
      {connect && has('ssh') && (
        <a className="btn btn-sm" href={downloadUrl(`/devices/${device.id}/ssh-config`)} download title="Download SSH config snippet">
          <Download size={14} /> ssh config
        </a>
      )}
      {can(device, 'owner') && (
        <button
          className="btn btn-sm btn-danger-ghost"
          onClick={() => setConfirm(true)}
          disabled={device.state === 'destroying'}
          aria-label={`Delete ${device.name}`}
          title="Delete device"
        >
          <Trash2 size={14} />
          {!compact && ' Delete'}
        </button>
      )}
      {confirm && (
        <Confirm
          title="Delete device?"
          danger
          confirmLabel="Delete"
          busy={del.isPending}
          text={
            <>
              <strong>{device.name}</strong> and all its data will be destroyed on node {device.node?.name ?? '—'}. This can't be undone.
            </>
          }
          onClose={() => setConfirm(false)}
          onConfirm={() =>
            del.mutate(device.id, {
              onSuccess: () => {
                toast(`Deleting ${device.name}`)
                setConfirm(false)
                onDeleted?.()
              },
              onError: (e) => toast(errorMessage(e), 'error'),
            })
          }
        />
      )}
    </div>
  )
}

export function ResourceLine({ device }: { device: Device }) {
  const r = device.resources
  return (
    <span className="muted small">
      {r.vcpus} vCPU{r.cpu_cap_percent ? ` (cap ${r.cpu_cap_percent}%)` : ''} · {fmtMB(r.ram_mb)} RAM · {r.storage_gb} GB disk
    </span>
  )
}

/** Re-renders every intervalMs and returns the current time. */
export function useNow(intervalMs: number): number {
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), intervalMs)
    return () => window.clearInterval(t)
  }, [intervalMs])
  return now
}

export function Expiry({ device }: { device: Device }) {
  const exp = device.expires_at ? new Date(device.expires_at).getTime() : 0
  // Tick every second in the last hour, otherwise every 30 s.
  const now = useNow(exp && exp - Date.now() < 3_600_000 ? 1000 : 30_000)
  if (!device.expires_at) return <span className="muted small">No expiry</span>
  const left = exp - now
  const created = new Date(device.created_at).getTime()
  const title = `Expires ${new Date(device.expires_at).toLocaleString()} · active for ${fmtCountdown(new Date(now).toISOString(), created)}`
  if (left <= 0) {
    return (
      <span className="small text-warn" title={title}>
        Expired, deleting…
      </span>
    )
  }
  return (
    <span className={`small ${left < 3_600_000 ? 'text-warn' : 'muted'}`} title={title} style={{ fontVariantNumeric: 'tabular-nums' }}>
      Expires in {fmtCountdown(device.expires_at, now)}
    </span>
  )
}
