import { useState } from 'react'
import { Link } from 'react-router'
import { useQueryClient } from '@tanstack/react-query'
import { ArrowDownToLine, Loader2, Play, X } from 'lucide-react'
import { artifactsApi, progress, useDrainStatus } from '../api/artifacts'
import type { Move } from '../api/artifacts'
import { qk } from '../api/hooks'
import type { Node } from '../api/types'
import { errorMessage, fmtRelative } from '../util'
import { Badge, Confirm, Modal, useToast } from './ui'

const moveTone: Record<Move['state'], string> = {
  queued: 'neutral',
  exporting: 'info',
  restoring: 'info',
  done: 'ok',
  failed: 'error',
  cancelled: 'neutral',
}

/** Drain / undrain buttons and the drain status dialog of a node (admin). */
export function NodeDrainControls({ n }: { n: Node }) {
  const [ask, setAsk] = useState(false)
  const [show, setShow] = useState(false)
  const [busy, setBusy] = useState(false)
  const qc = useQueryClient()
  const toast = useToast()
  const run = async (fn: () => Promise<unknown>, msg: string) => {
    setBusy(true)
    try {
      await fn()
      qc.invalidateQueries({ queryKey: qk.nodes })
      qc.invalidateQueries({ queryKey: ['drain', n.id] })
      toast(msg)
      return true
    } catch (e) {
      toast(errorMessage(e), 'error')
      return false
    } finally {
      setBusy(false)
    }
  }
  return (
    <>
      {n.draining ? (
        <>
          <button className="btn btn-sm" onClick={() => setShow(true)}>
            <ArrowDownToLine size={14} /> Drain status
          </button>
          <button className="btn btn-sm" disabled={busy} onClick={() => run(() => artifactsApi.undrain(n.id), 'Node accepts new devices again')}>
            <Play size={14} /> Undrain
          </button>
        </>
      ) : (
        <button className="btn btn-sm" onClick={() => setAsk(true)} disabled={n.status === 'pending'}>
          <ArrowDownToLine size={14} /> Drain
        </button>
      )}
      {ask && (
        <Confirm
          title={`Drain ${n.name}?`}
          confirmLabel="Drain node"
          busy={busy}
          text={
            <>
              No new devices are placed on {n.name}, and every device that can be moved is moved to other nodes (each is stopped, backed up
              and restored elsewhere with the same hostname and ports; it is unavailable meanwhile). Devices that can't be moved are listed.
            </>
          }
          onClose={() => setAsk(false)}
          onConfirm={async () => {
            if (await run(() => artifactsApi.drain(n.id), 'Draining node')) {
              setAsk(false)
              setShow(true)
            }
          }}
        />
      )}
      {show && <DrainModal node={n} onClose={() => setShow(false)} />}
    </>
  )
}

function DrainModal({ node, onClose }: { node: Node; onClose: () => void }) {
  const q = useDrainStatus(node.id)
  const toast = useToast()
  const qc = useQueryClient()
  return (
    <Modal title={`Drain ${node.name}`} onClose={onClose} wide>
      {q.isPending ? (
        <Loader2 className="spin" />
      ) : q.isError ? (
        <p className="text-error">{errorMessage(q.error)}</p>
      ) : (
        <>
          <h3>Moves</h3>
          {q.data.moves.length === 0 ? (
            <p className="muted small">No moves.</p>
          ) : (
            <ul className="backup-list">
              {q.data.moves.map((m) => (
                <li key={m.id} className="backup">
                  <div className="backup-main">
                    <span className="backup-name">
                      <Link to={`/devices/${m.device.id}`}>{m.device.name ?? m.device.id}</Link> → {m.target.name}
                    </span>
                    <span className="muted small">
                      {m.owner.username} · {fmtRelative(m.updated_at)}
                      {m.message && ` · ${m.message}`}
                      {m.state === 'exporting' && progress(m.done_bytes, m.total_bytes)}
                    </span>
                    {m.error && <span className="small text-error">{m.error}</span>}
                  </div>
                  <span className="backup-state">
                    <Badge tone={moveTone[m.state]}>{m.state}</Badge>
                  </span>
                  <span className="actions">
                    {(m.state === 'queued' || m.state === 'exporting' || m.state === 'restoring') && (
                      <button
                        className="btn btn-sm"
                        aria-label="Cancel move"
                        onClick={async () => {
                          try {
                            await artifactsApi.cancelMove(m.id)
                            qc.invalidateQueries({ queryKey: ['drain', node.id] })
                          } catch (e) {
                            toast(errorMessage(e), 'error')
                          }
                        }}
                      >
                        <X size={14} />
                      </button>
                    )}
                  </span>
                </li>
              ))}
            </ul>
          )}
          <h3>Still on this node</h3>
          {q.data.unmovable.length === 0 ? (
            <p className="muted small">Nothing left: the node can be removed once all moves are done.</p>
          ) : (
            <ul className="backup-list">
              {q.data.unmovable.map((u) => (
                <li key={u.device.id} className="backup">
                  <div className="backup-main">
                    <span className="backup-name">
                      <Link to={`/devices/${u.device.id}`}>{u.device.name ?? u.device.id}</Link> <Badge>{u.driver}</Badge>
                    </span>
                    <span className="muted small">
                      {u.owner.username} · {u.reason}
                    </span>
                  </div>
                </li>
              ))}
            </ul>
          )}
        </>
      )}
    </Modal>
  )
}
