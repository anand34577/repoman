import { Anchor, Badge, Button, Card, Group, Progress, SegmentedControl, Skeleton, Table, Text, ThemeIcon, Tooltip } from '@mantine/core'
import { IconRecycle, IconCamera } from '@tabler/icons-react'
import { useState, type PointerEvent } from 'react'
import { Link } from 'react-router-dom'
import { api, useApi, type StorageReport } from '../api'
import { formatInfo } from '../formats'
import { confirmCompact, formatBytes, LoadError, notifyError, notifyOk, PageHeader, Pager, StatStrip, usePaging } from '../util'

const day = (d: string) => new Date(d + 'T00:00').toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' })

/** Bytes per day: the area is what is on disk, the dashed line the sum of every repository (before sharing identical files). */
function GrowthChart({ series }: { series: StorageReport['series'] }) {
  const [at, setAt] = useState<number>()
  const w = 640, h = 180, pad = 4
  if (series.length < 2) return <Text size="sm" c="dimmed">The chart appears after RepoMan has recorded usage on two different days. It records once a day; use “Record now” to add today.</Text>
  const max = Math.max(1, ...series.flatMap((s) => [s.bytes, s.logical]))
  const x = (i: number) => (i / (series.length - 1)) * w
  const y = (v: number) => h - (v / max) * (h - pad)
  const line = (f: (s: StorageReport['series'][number]) => number) => series.map((s, i) => `${i ? 'L' : 'M'}${x(i).toFixed(1)},${y(f(s)).toFixed(1)}`).join(' ')
  const shown = series[at ?? series.length - 1] ?? series[series.length - 1]
  const point = (e: PointerEvent<SVGSVGElement>) => {
    const box = e.currentTarget.getBoundingClientRect()
    setAt(Math.max(0, Math.min(series.length - 1, Math.round(((e.clientX - box.left) / box.width) * (series.length - 1)))))
  }
  return (
    <div>
      <Group gap="lg" mb="xs">
        <Text size="sm" c="dimmed">{day(shown.day)}</Text>
        <span className="status"><span className="dot" style={{ background: 'var(--mantine-color-brand-5)' }} />{formatBytes(shown.bytes)} on disk</span>
        <span className="status"><span className="dot" style={{ background: 'var(--mantine-color-gray-5)' }} />{formatBytes(shown.logical)} counting every copy</span>
      </Group>
      <svg viewBox={`0 0 ${w} ${h}`} width="100%" height={h} role="img" aria-label={`Storage went from ${formatBytes(series[0].bytes)} to ${formatBytes(series[series.length - 1].bytes)}`} preserveAspectRatio="none"
        onPointerMove={point} onPointerLeave={() => setAt(undefined)} style={{ display: 'block', borderBottom: '1px solid var(--rm-border)' }}>
        <path d={`${line((s) => s.bytes)} L${w},${h} L0,${h} Z`} fill="var(--rm-accent-subtle)" />
        <path d={line((s) => s.logical)} fill="none" stroke="var(--mantine-color-gray-5)" strokeWidth={1.5} strokeDasharray="4 3" vectorEffect="non-scaling-stroke" />
        <path d={line((s) => s.bytes)} fill="none" stroke="var(--mantine-color-brand-5)" strokeWidth={2} vectorEffect="non-scaling-stroke" />
        {at !== undefined && <line x1={x(at)} x2={x(at)} y1={0} y2={h} stroke="var(--mantine-color-dimmed)" vectorEffect="non-scaling-stroke" />}
      </svg>
      <Group justify="space-between" mt={4}><Text size="xs" c="dimmed">{day(series[0].day)}</Text><Text size="xs" c="dimmed">{day(series[series.length - 1].day)}</Text></Group>
    </div>
  )
}

export default function Storage() {
  const [days, setDays] = useState('90')
  const [scan, setScan] = useState(false)
  const { data, error, loading, reload } = useApi<StorageReport>(`/storage?days=${days}${scan ? '&scan=1' : ''}`)
  const run = (id: string, msg: string) => api(`/tasks/${id}/run`, { method: 'POST' }).then(() => { notifyOk(msg); setTimeout(reload, 1200) }).catch(notifyError)
  const paging = usePaging()
  const total = Math.max(1, data?.logical ?? 1)
  const saved = data ? Math.max(0, data.logical - data.physical) : 0

  return (
    <>
      <PageHeader title="Storage" description="Where the space goes and how it grows. Identical files are stored only once."
        action={<Group gap="xs">
          <Button variant="default" leftSection={<IconCamera size={16} />} onClick={() => run('storage-snapshot', 'Recorded today’s usage')}>Record now</Button>
          <Button variant="default" leftSection={<IconRecycle size={16} />} onClick={() => confirmCompact(() => run('blob-compact', 'Started. The result appears under Scheduled tasks.'))}>Delete unused files</Button>
        </Group>} />
      <LoadError error={error} retry={reload} />
      <StatStrip stats={[
        { label: 'On disk', value: data && formatBytes(data.physical) },
        { label: 'With all copies', value: data && formatBytes(data.logical) },
        { label: 'Saved by sharing', value: data && formatBytes(saved) },
        data?.reclaimable === undefined
          ? { label: 'Unused files', value: <Button size="compact-sm" variant="light" aria-label="Scan for unused files" loading={loading && scan} onClick={() => setScan(true)}>Scan</Button> }
          : { label: 'Unused files', value: formatBytes(data.reclaimable), hint: `in ${(data.orphans ?? 0).toLocaleString()} files` },
      ]} />

      <Card padding="md" mb="md">
        <Group justify="space-between" mb="xs">
          <Text fw={600}>Growth</Text>
          <SegmentedControl size="xs" value={days} onChange={setDays} data={[{ value: '30', label: '30 days' }, { value: '90', label: '90 days' }, { value: '365', label: '1 year' }]} aria-label="Period" />
        </Group>
        {data ? <GrowthChart series={data.series ?? []} /> : <Skeleton h={180} />}
      </Card>

      <Card padding={0}>
        <Table.ScrollContainer minWidth={0}>
          <Table highlightOnHover verticalSpacing="xs" horizontalSpacing="md">
            <Table.Thead><Table.Tr><Table.Th>Repository</Table.Th><Table.Th w={200} visibleFrom="md">Share</Table.Th><Table.Th ta="right">Size</Table.Th><Table.Th ta="right" visibleFrom="sm">Artifacts</Table.Th><Table.Th ta="right" visibleFrom="sm">Change ({days}d)</Table.Th><Table.Th ta="right">Quota</Table.Th></Table.Tr></Table.Thead>
            <Table.Tbody>
              {!data && !error && Array.from({ length: 6 }, (_, i) => <Table.Tr key={i}><Table.Td colSpan={6}><Skeleton h={24} /></Table.Td></Table.Tr>)}
              {data?.repos.slice(paging.offset, paging.offset + paging.size).map((r) => {
                const f = formatInfo(r.format)
                const pct = r.quotaMb ? (r.bytes / (r.quotaMb * 1048576)) * 100 : 0
                return (
                  <Table.Tr key={r.name}>
                    <Table.Td><Group gap="sm" wrap="nowrap"><Tooltip label={f.label}><ThemeIcon variant="light" color={f.color} size={28}><f.icon size={16} aria-label={f.label} /></ThemeIcon></Tooltip><Anchor component={Link} to={`/repositories/${r.name}`} size="sm" fw={500} c="var(--mantine-color-text)">{r.name}</Anchor><Text size="xs" c="dimmed">{r.type}</Text></Group></Table.Td>
                    <Table.Td visibleFrom="md"><Progress value={(r.bytes / total) * 100} size="sm" aria-label={`${r.name} share of storage`} /></Table.Td>
                    <Table.Td ta="right"><Text size="sm" style={{ whiteSpace: 'nowrap' }}>{formatBytes(r.bytes)}</Text></Table.Td>
                    <Table.Td ta="right" visibleFrom="sm">{r.assets.toLocaleString()}</Table.Td>
                    <Table.Td ta="right" visibleFrom="sm"><Text size="sm" c={r.growth > 0 ? undefined : 'dimmed'}>{r.growth ? `${r.growth > 0 ? '+' : '−'}${formatBytes(Math.abs(r.growth))}` : '—'}</Text></Table.Td>
                    <Table.Td ta="right">{r.quotaMb ? <Badge variant="light" color={pct > 90 ? 'red' : pct > 75 ? 'orange' : 'teal'}>{pct.toFixed(0)}% of {formatBytes(r.quotaMb * 1048576)}</Badge> : <Text size="sm" c="dimmed">none</Text>}</Table.Td>
                  </Table.Tr>
                )
              })}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
        <Pager paging={paging} total={data?.repos.length} noun="repositories" />
      </Card>
      <Text size="xs" c="dimmed" mt="sm">Unused files are removed daily by the “Compact blob store” task. Groups store nothing themselves and are not listed. <Anchor component={Link} to="/tasks" size="xs" underline="always">Scheduled tasks</Anchor></Text>
    </>
  )
}
