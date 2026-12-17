import { useMemo, useState } from 'react'
import { Link } from 'react-router'
import { MonitorSmartphone, Plus, Search } from 'lucide-react'
import { useDevices, useFolders, useMe } from '../api/hooks'
import type { Device } from '../api/types'
import { DeviceActions, Expiry, PowerSwitch, ResourceLine, ServiceRows } from '../components/DeviceParts'
import { FolderChip, FolderManagerButton, PreemptionNotice, PriorityBadge, TagChips } from '../components/Org'
import { Empty, ErrorBox, Loading, OsIcon, StateBadge } from '../components/ui'
import { ExtendButtons } from '../components/Extend'
import { SharedBadge } from '../components/Sharing'
import { Quotas } from '../components/Quotas'
import { driverLabel } from '../util'

export function DevicesPage() {
  const devices = useDevices()
  const me = useMe()
  const [q, setQ] = useState('')
  const [onlyMine, setOnlyMine] = useState(false)
  const [folder, setFolder] = useState('') // '' = all, 'none' = unfiled, else a folder name
  const [tags, setTags] = useState<string[]>([])
  const [grouped, setGrouped] = useState(() => localStorage.getItem('tb.groupByFolder') !== '0')
  const folders = useFolders()
  const admin = me.data?.role === 'admin'

  // Folders and tags that exist on the devices shown (shared devices bring the owner's folder name).
  const folderNames = useMemo(() => {
    const names = new Set<string>((folders.data ?? []).map((f) => f.name))
    for (const d of devices.data ?? []) if (d.folder) names.add(d.folder.name)
    return [...names].sort((a, b) => a.localeCompare(b))
  }, [folders.data, devices.data])
  const allTags = useMemo(() => [...new Set((devices.data ?? []).flatMap((d) => d.tags ?? []))].sort(), [devices.data])

  const list = useMemo(() => {
    let l = devices.data ?? []
    if (onlyMine && me.data) l = l.filter((d) => d.owner.id === me.data!.id)
    if (folder === 'none') l = l.filter((d) => !d.folder)
    else if (folder) l = l.filter((d) => d.folder?.name === folder)
    if (tags.length) l = l.filter((d) => tags.every((t) => d.tags?.includes(t)))
    const s = q.trim().toLowerCase()
    if (s)
      l = l.filter((d) =>
        [d.name, d.hostname, d.template.name, d.node?.name ?? '', d.owner.username, d.driver, ...(d.tags ?? []), d.folder?.name ?? ''].some((x) => x.toLowerCase().includes(s)),
      )
    return [...l].sort((a, b) => b.created_at.localeCompare(a.created_at))
  }, [devices.data, q, onlyMine, folder, tags, me.data])

  // Groups in the order of the folders (sort order, then name); unfiled devices last.
  const groups = useMemo(() => {
    const order = new Map((folders.data ?? []).map((f, i) => [f.name, i]))
    const m = new Map<string, Device[]>()
    for (const d of list) {
      const k = d.folder?.name ?? ''
      m.set(k, [...(m.get(k) ?? []), d])
    }
    return [...m.entries()].sort(([a], [b]) => (a === '' ? 1 : b === '' ? -1 : (order.get(a) ?? 1e6) - (order.get(b) ?? 1e6) || a.localeCompare(b)))
  }, [list, folders.data])
  const showGroups = grouped && folderNames.length > 0
  const colorOf = (name: string) => (folders.data ?? []).find((f) => f.name === name)?.color

  return (
    <div className="page">
      <div className="page-head">
        <div>
          <h1>Devices</h1>
          {me.data && <Quotas quota={me.data.quota} usage={me.data.usage} />}
        </div>
        <Link to="/devices/new" className="btn btn-primary">
          <Plus size={16} /> Create device
        </Link>
      </div>

      {(devices.data?.length ?? 0) > 0 && (
        <div className="toolbar">
          <label className="search">
            <Search size={16} aria-hidden="true" />
            <input placeholder="Search devices" aria-label="Search devices" value={q} onChange={(e) => setQ(e.target.value)} />
          </label>
          {folderNames.length > 0 && (
            <select className="filter-select" aria-label="Filter by folder" value={folder} onChange={(e) => setFolder(e.target.value)}>
              <option value="">All folders</option>
              <option value="none">No folder</option>
              {folderNames.map((n) => (
                <option key={n} value={n}>
                  {n}
                </option>
              ))}
            </select>
          )}
          {folderNames.length > 0 && (
            <label className="check">
              <input
                type="checkbox"
                checked={grouped}
                onChange={(e) => {
                  setGrouped(e.target.checked)
                  localStorage.setItem('tb.groupByFolder', e.target.checked ? '1' : '0')
                }}
              />{' '}
              Group by folder
            </label>
          )}
          {admin && (
            <label className="check">
              <input type="checkbox" checked={onlyMine} onChange={(e) => setOnlyMine(e.target.checked)} /> Only my devices
            </label>
          )}
          <FolderManagerButton />
        </div>
      )}
      {allTags.length > 0 && (
        <div className="row gap-xs wrap" role="group" aria-label="Filter by tag">
          <span className="muted small">Tags:</span>
          <TagChips tags={allTags} active={tags} onPick={(t) => setTags((x) => (x.includes(t) ? x.filter((y) => y !== t) : [...x, t]))} />
        </div>
      )}

      {devices.isPending ? (
        <Loading />
      ) : devices.isError ? (
        <ErrorBox error={devices.error} retry={() => devices.refetch()} />
      ) : list.length === 0 ? (
        devices.data.length === 0 ? (
          <Empty icon={<MonitorSmartphone size={40} />} title="No devices yet">
            <p className="muted">Create a throwaway Linux, Windows, Android or macOS device in a few clicks.</p>
            <Link to="/devices/new" className="btn btn-primary">
              <Plus size={16} /> Create device
            </Link>
          </Empty>
        ) : (
          <Empty title="No matching devices" />
        )
      ) : (
        showGroups ? (
          groups.map(([name, devs]) => (
            <section key={name || '-'} aria-label={name || 'No folder'}>
              <h2 className="group-head">
                {name ? <FolderChip folder={{ name, color: colorOf(name) }} /> : <span className="muted">No folder</span>}
                <span className="count">{devs.length}</span>
              </h2>
              <div className="device-list">
                {devs.map((d) => (
                  <DeviceCard key={d.id} d={d} showOwner={(admin || !!d.shared) && d.owner.id !== me.data?.id} hideFolder />
                ))}
              </div>
            </section>
          ))
        ) : (
          <div className="device-list">
            {list.map((d) => (
              <DeviceCard key={d.id} d={d} showOwner={(admin || !!d.shared) && d.owner.id !== me.data?.id} />
            ))}
          </div>
        )
      )}
    </div>
  )
}

function DeviceCard({ d, showOwner, hideFolder }: { d: Device; showOwner: boolean; hideFolder?: boolean }) {
  return (
    <article className={`card device ${d.state === 'destroying' ? 'is-dim' : ''}`}>
      <header className="device-head">
        <OsIcon family={d.template.family} />
        <div className="device-title">
          <Link to={`/devices/${d.id}`} className="device-name">
            {d.name}
          </Link>
          <span className="muted small truncate">
            {d.fqdn}
          </span>
        </div>
        <PowerSwitch device={d} />
      </header>
      <div className="device-meta">
        <StateBadge state={d.state} ready={d.ready} />
        <SharedBadge device={d} />
        <PriorityBadge priority={d.effective_priority ?? 'normal'} />
        {d.status_message && <span className="muted small truncate">{d.status_message}</span>}
      </div>
      <PreemptionNotice device={d} />
      {((!hideFolder && d.folder) || (d.tags?.length ?? 0) > 0) && (
        <div className="device-badges">
          {!hideFolder && d.folder && <FolderChip folder={d.folder} />}
          <TagChips tags={d.tags ?? []} />
        </div>
      )}
      <div className="device-sub muted small">
        {d.template.name} · {driverLabel(d.driver)} on {d.node?.name ?? 'unscheduled'}
        {showOwner && <> · owner {d.owner.username}</>}
      </div>
      <ServiceRows device={d} />
      <footer className="device-foot">
        <div className="col gap-xs">
          <ResourceLine device={d} />
          <span className="row gap-sm">
            <Expiry device={d} />
            <ExtendButtons device={d} compact />
          </span>
        </div>
        <DeviceActions device={d} compact />
      </footer>
    </article>
  )
}
