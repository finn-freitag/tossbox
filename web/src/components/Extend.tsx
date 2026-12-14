import { useState } from 'react'
import { Clock, Loader2 } from 'lucide-react'
import { useQueryClient } from '@tanstack/react-query'
import { api } from '../api/client'
import { upsertDevice, useMe } from '../api/hooks'
import type { Device } from '../api/types'
import { can, errorMessage } from '../util'
import { Field, Modal, useToast } from './ui'

/** Hours the device can still be extended by (Infinity = no limit). */
function extendLeft(d: Device, admin: boolean): number {
  const max = d.max_ttl_hours ?? 0
  if (admin || max <= 0) return Infinity
  return Math.max(0, max - d.ttl_hours)
}

/** "Extend" buttons (+1 h, +4 h, custom) for devices that expire. */
export function ExtendButtons({ device, compact }: { device: Device; compact?: boolean }) {
  const me = useMe()
  const qc = useQueryClient()
  const toast = useToast()
  const [busy, setBusy] = useState(false)
  const [custom, setCustom] = useState(false)
  const [hours, setHours] = useState(8)
  if (!device.expires_at || !can(device, 'manager') || device.state === 'destroying') return null
  const left = extendLeft(device, me.data?.role === 'admin')

  const extend = async (h: number) => {
    setBusy(true)
    try {
      const d = await api.extendDevice(device.id, h)
      upsertDevice(qc, d)
      toast(`${device.name} extended by ${h} h`)
      setCustom(false)
    } catch (e) {
      toast(errorMessage(e), 'error')
    } finally {
      setBusy(false)
    }
  }
  const title = left === Infinity ? 'Extend the lifetime' : left === 0 ? "The owner's maximum lifetime is reached" : `Can be extended by up to ${left} h`

  return (
    <span className="row gap-xs extend">
      {busy ? <Loader2 size={14} className="spin" /> : <Clock size={14} className="muted" aria-hidden="true" />}
      <button className="btn btn-sm" disabled={busy || left < 1} onClick={() => extend(1)} title={title} aria-label={`Extend ${device.name} by 1 hour`}>
        +1 h
      </button>
      {!compact && (
        <>
          <button className="btn btn-sm" disabled={busy || left < 4} onClick={() => extend(4)} title={title} aria-label={`Extend ${device.name} by 4 hours`}>
            +4 h
          </button>
          <button className="btn btn-sm" disabled={busy || left < 1} onClick={() => setCustom(true)} title={title}>
            Custom…
          </button>
        </>
      )}
      {custom && (
        <Modal
          title={`Extend ${device.name}`}
          onClose={() => setCustom(false)}
          footer={
            <>
              <button className="btn" onClick={() => setCustom(false)}>
                Cancel
              </button>
              <button className="btn btn-primary" disabled={busy || hours < 1 || hours > Math.min(left, 720)} onClick={() => extend(hours)}>
                {busy && <Loader2 size={14} className="spin" />} Extend
              </button>
            </>
          }
        >
          <Field label="Hours" hint={left === Infinity ? 'Up to 720 hours at once.' : `Up to ${left} hours (the owner's maximum lifetime).`}>
            <input
              type="number"
              min={1}
              max={Math.min(left, 720)}
              value={hours}
              onChange={(e) => setHours(Math.max(0, Math.floor(Number(e.target.value) || 0)))}
            />
          </Field>
        </Modal>
      )}
    </span>
  )
}
