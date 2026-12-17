import { useEffect, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Loader2 } from 'lucide-react'
import { api } from '../../api/client'
import { qk, useSettings } from '../../api/hooks'
import type { ServiceName, Settings } from '../../api/types'
import { ALL_SERVICES, emptyQuota } from '../../api/types'
import { NotificationChannels } from '../../components/Notifications'
import { ChipSelect, ErrorBox, Field, Loading, Switch, useToast } from '../../components/ui'
import { errorMessage } from '../../util'

export function SettingsPage() {
  const q = useSettings()
  if (q.isPending) return <Loading />
  if (q.isError) return <ErrorBox error={q.error} retry={() => q.refetch()} />
  return <SettingsForm initial={q.data} />
}

function Toggle({ label, hint, checked, onChange }: { label: string; hint?: string; checked: boolean; onChange: (v: boolean) => void }) {
  return (
    <div className="toggle-row">
      <div>
        <div className="field-label">{label}</div>
        {hint && <div className="field-hint">{hint}</div>}
      </div>
      <Switch checked={checked} onChange={onChange} label={label} />
    </div>
  )
}

function SettingsForm({ initial }: { initial: Settings }) {
  const [s, setS] = useState<Settings>(initial)
  const [busy, setBusy] = useState(false)
  const qc = useQueryClient()
  const toast = useToast()
  useEffect(() => setS(initial), [initial])
  const set = <K extends keyof Settings>(k: K, v: Settings[K]) => setS((x) => ({ ...x, [k]: v }))
  const dirty = JSON.stringify(s) !== JSON.stringify(initial)
  const invalid =
    s.password_length < 20 ||
    s.ram_overcommit_ratio < 1 ||
    s.cpu_overcommit_ratio < 1 ||
    (!!s.memory_shedding && !((s.memory_shed_threshold_percent ?? 95) >= 50 && (s.memory_shed_threshold_percent ?? 95) <= 100))

  const save = async () => {
    setBusy(true)
    try {
      const saved = await api.putSettings(s)
      qc.setQueryData(qk.settings, saved)
      toast('Settings saved')
    } catch (e) {
      toast(errorMessage(e), 'error')
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="page">
      <div className="page-head">
        <div>
          <h1>Settings</h1>
          <p className="muted">Global behaviour. Domain, ports and secrets are configured via environment variables.</p>
        </div>
        <div className="row gap-sm">
          <button className="btn" disabled={!dirty || busy} onClick={() => setS(initial)}>
            Reset
          </button>
          <button className="btn btn-primary" disabled={!dirty || busy || invalid} onClick={save}>
            {busy && <Loader2 size={16} className="spin" />} Save
          </button>
        </div>
      </div>

      <div className="stack">
        <section className="card section">
          <h2 className="section-title">Capacity</h2>
          <Toggle label="RAM overcommit" hint="Allow allocating more RAM than a node's limit." checked={s.overcommit_ram} onChange={(v) => set('overcommit_ram', v)} />
          {s.overcommit_ram && (
            <Field label="RAM overcommit ratio" error={s.ram_overcommit_ratio < 1 ? 'Must be at least 1' : undefined}>
              <input type="number" step={0.1} min={1} value={s.ram_overcommit_ratio} onChange={(e) => set('ram_overcommit_ratio', Number(e.target.value))} />
            </Field>
          )}
          <Toggle label="CPU overcommit" hint="Allow CPU caps to add up to more than a node's CPU limit." checked={s.overcommit_cpu} onChange={(v) => set('overcommit_cpu', v)} />
          {s.overcommit_cpu && (
            <Field label="CPU overcommit ratio" error={s.cpu_overcommit_ratio < 1 ? 'Must be at least 1' : undefined}>
              <input type="number" step={0.5} min={1} value={s.cpu_overcommit_ratio} onChange={(e) => set('cpu_overcommit_ratio', Number(e.target.value))} />
            </Field>
          )}
          <Field label="Storage accounting" hint="Provisioned counts the full disk size (safe); actual counts real usage of thin disks (efficient).">
            <div className="seg" role="radiogroup" aria-label="Storage accounting">
              {(['provisioned', 'actual'] as const).map((v) => (
                <button key={v} type="button" role="radio" aria-checked={s.storage_accounting === v} className={s.storage_accounting === v ? 'on' : ''} onClick={() => set('storage_accounting', v)}>
                  {v}
                </button>
              ))}
            </div>
          </Field>
          <p className="muted small">
            Only running devices count for a node's RAM and CPU and for a user's vCPU and RAM quota; stopped devices still count for storage and the machine quota. Starting a stopped
            device checks that room again. A node can have its own RAM overcommit ratio (Nodes page); the ratio above is the default for the others.
          </p>
        </section>

        <section className="card section">
          <h2 className="section-title">Priorities and preemption</h2>
          <p className="muted small">
            When a node lacks RAM to start, create or resize a device, running devices with a lower priority can be stopped. Critical devices are never stopped automatically. Users can
            always preempt their own lower-priority devices; admins can preempt anything below critical.
          </p>
          <Toggle
            label="Preempt devices of other users"
            hint="Starting a device may also stop running devices of other users that have a strictly lower priority."
            checked={!!s.cross_user_preemption}
            onChange={(v) => set('cross_user_preemption', v)}
          />
          <Toggle
            label="Stop devices under host memory pressure"
            hint="If a node's host RAM stays above the threshold for 60 s, its lowest-priority device is stopped (one at a time, with a pause), until it is below again."
            checked={!!s.memory_shedding}
            onChange={(v) => set('memory_shedding', v)}
          />
          {s.memory_shedding && (
            <Field label="Threshold (% of the host's RAM)">
              <input
                type="number"
                min={50}
                max={100}
                value={s.memory_shed_threshold_percent ?? 95}
                onChange={(e) => set('memory_shed_threshold_percent', Number(e.target.value))}
              />
            </Field>
          )}
        </section>

        <section className="card section">
          <h2 className="section-title">Devices</h2>
          <Field label="Default services" hint="Pre-selected when creating a device (only where the template supports them).">
            <ChipSelect options={ALL_SERVICES} value={s.default_services} onChange={(v) => set('default_services', v as ServiceName[])} />
          </Field>
          <Field label="Generated password length" error={s.password_length < 20 ? 'Must be at least 20' : undefined}>
            <input type="number" min={20} value={s.password_length} onChange={(e) => set('password_length', Number(e.target.value))} />
          </Field>
          <Field label="Default TTL (hours, 0 = never)">
            <input type="number" min={0} value={s.default_ttl_hours} onChange={(e) => set('default_ttl_hours', Math.max(0, Number(e.target.value) || 0))} />
          </Field>
          <Toggle label="API-created devices require a TTL" hint="Devices created with an API token must set ttl_hours." checked={s.api_requires_ttl} onChange={(v) => set('api_requires_ttl', v)} />
          <Toggle label="Allow public VNC" hint="VNC is unencrypted. When off, VNC can only be exposed via Tailscale or internally." checked={s.public_vnc_allowed} onChange={(v) => set('public_vnc_allowed', v)} />
          <Field label="Off-node backups" hint="Store backups in the dashboard's artifact storage as well, so they survive deleting the device or node.">
            <select value={s.backup_export ?? 'optional'} onChange={(e) => set('backup_export', e.target.value as Settings['backup_export'])}>
              <option value="optional">Optional (users choose, off by default)</option>
              <option value="default">Default (on unless users turn it off)</option>
              <option value="forced">Forced (always)</option>
            </select>
          </Field>
          <Field label="Keep off-node backups of deleted devices (days)" hint="0 = until the user deletes them.">
            <input type="number" min={0} max={3650} value={s.orphan_backup_retention_days ?? 0} onChange={(e) => set('orphan_backup_retention_days', Math.max(0, Number(e.target.value) || 0))} />
          </Field>
          <Toggle label="Allow public ADB" hint="adb has no authentication and gives a root shell on Android devices. When off, ADB can only be exposed via Tailscale or internally." checked={s.public_adb_allowed} onChange={(v) => set('public_adb_allowed', v)} />
        </section>

        <section className="card section">
          <h2 className="section-title">Accounts and notifications</h2>
          <Toggle
            label="Block private notification targets"
            hint="Refuse webhook and ntfy deliveries to loopback and private networks (SSRF protection). On by default; turn off only if all users are trusted and need internal targets. Cloud metadata addresses are always refused."
            checked={!!s.notify_block_private_targets}
            onChange={(v) => set('notify_block_private_targets', v)}
          />
          <h3 className="group-title">Quota of new single sign-on users</h3>
          <p className="muted small">Users created on their first single sign-on login get these limits (0 = unlimited). Admins can change them per user later.</p>
          <div className="grid-3">
            {(
              [
                ['max_machines', 'Max machines'],
                ['max_vcpus', 'Max vCPUs (total)'],
                ['max_ram_mb', 'Max RAM (MB, total)'],
                ['max_storage_gb', 'Max storage (GB, total)'],
                ['max_gpus', 'Max devices with GPU'],
                ['max_ttl_hours', 'Max TTL (hours)'],
              ] as const
            ).map(([k, label]) => (
              <Field key={k} label={label}>
                <input
                  type="number"
                  min={0}
                  value={(s.new_user_quota ?? emptyQuota())[k]}
                  onChange={(e) => set('new_user_quota', { ...(s.new_user_quota ?? emptyQuota()), [k]: Math.max(0, Number(e.target.value) || 0) })}
                />
              </Field>
            ))}
          </div>
        </section>

        <NotificationChannels global />
      </div>
    </div>
  )
}
