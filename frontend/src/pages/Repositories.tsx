import { VisuallyHidden, Anchor, Badge, Box, Button, Card, Group, SegmentedControl, Select, Skeleton, Stack, Table, Text, TextInput, ThemeIcon, Tooltip, UnstyledButton } from '@mantine/core'
import { IconArrowDown, IconArrowUp, IconDatabaseOff, IconLock, IconPlus, IconSearch } from '@tabler/icons-react'
import { useEffect, useMemo, useState } from 'react'
import { Link, useLocation, useNavigate, useNavigationType, useSearchParams } from 'react-router-dom'
import { useBaseUrl, useIsAdmin } from '../App'
import { useApi, type Repo } from '../api'
import { FORMATS, formatInfo, FormatIcon } from '../formats'
import { repoUrl } from '../setup'
import { Copy, EmptyState, formatBytes, LoadError, PageHeader, Pager, plural, StatusBadge, TypeBadge, usePaging } from '../util'

const sorts: { value: string; label: string; cmp: (a: Repo, b: Repo) => number }[] = [
  { value: 'name', label: 'Name', cmp: (a, b) => a.name.localeCompare(b.name) },
  { value: 'artifacts', label: 'Most artifacts', cmp: (a, b) => (b.assetCount ?? 0) - (a.assetCount ?? 0) },
  { value: 'size', label: 'Largest', cmp: (a, b) => (b.size ?? 0) - (a.size ?? 0) },
  { value: 'downloads', label: 'Most downloaded', cmp: (a, b) => (b.downloads ?? 0) - (a.downloads ?? 0) },
  { value: 'newest', label: 'Newest', cmp: (a, b) => b.createdAt - a.createdAt },
]

/** The filter part of the query string, without paging. */
const filtersOf = (p: URLSearchParams) => { const f = new URLSearchParams(p); f.delete('page'); f.delete('size'); return f.toString() }

export default function Repositories() {
  const isAdmin = useIsAdmin()
  const base = useBaseUrl()
  const { data, error, reload } = useApi<Repo[]>('/repositories')
  // Filters are mirrored to the URL, so Back from a repository returns to the same list and a filtered list can be
  // shared. They are held here because the router applies URL changes a moment later: fast typing would lose letters.
  const [urlParams, setUrlParams] = useSearchParams()
  const [filters, setFilters] = useState(() => filtersOf(urlParams))
  const params = useMemo(() => new URLSearchParams(filters), [filters])
  const { key } = useLocation()
  const arrival = useNavigationType()
  // a link or Back/Forward to this page sets the filters; our own mirroring always replaces
  useEffect(() => { if (arrival !== 'REPLACE') setFilters(filtersOf(urlParams)) }, [key]) // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => {
    if (filtersOf(urlParams) === filters) return
    setUrlParams((p) => {
      const next = new URLSearchParams(filters)
      const size = p.get('size')
      if (size) next.set('size', size)
      return next
    }, { replace: true })
  }, [filters]) // eslint-disable-line react-hooks/exhaustive-deps
  const formats = params.getAll('format')
  const type = params.get('type') ?? 'all'
  const q = params.get('q') ?? ''
  const sort = sorts.find((s) => s.value === params.get('sort')) ?? sorts[0]
  const reversed = params.has('reverse')
  const paging = usePaging()
  const navigate = useNavigate()
  const update = (change: (p: URLSearchParams) => void) => setFilters((cur) => { const p = new URLSearchParams(cur); change(p); return p.toString() })
  const set = (key: string, value: string) => update((p) => { if (value) p.set(key, value); else p.delete(key) })
  const toggleFormat = (id: string) => update((p) => {
    const cur = p.getAll('format')
    p.delete('format')
    for (const f of cur.includes(id) ? cur.filter((x) => x !== id) : [...cur, id]) p.append('format', f)
  })
  const sortBy = (value: string, reverse = false) => update((p) => {
    if (value === 'name') p.delete('sort'); else p.set('sort', value)
    if (reverse) p.set('reverse', '1'); else p.delete('reverse')
  })

  const formatKey = formats.join()
  const rows = useMemo(() => {
    const needle = q.trim().toLowerCase()
    const list = (data ?? []).filter((r) => (!formatKey || formatKey.split(',').includes(r.format)) && (type === 'all' || r.type === type)
      && (r.name.includes(needle) || r.description?.toLowerCase().includes(needle))).sort(sort.cmp)
    return reversed ? list.reverse() : list
  }, [data, formatKey, type, q, sort, reversed])
  const shown = rows.slice(paging.offset, paging.offset + paging.size)
  const present = FORMATS.map((f) => ({ ...f, count: data?.filter((r) => r.format === f.id).length ?? 0 })).filter((f) => f.count > 0)

  const SortTh = ({ value, label, right }: { value: string; label: string; right?: boolean }) => {
    const active = sort.value === value
    const ascending = (value === 'name') !== reversed
    return (
      <Table.Th ta={right ? 'right' : undefined} aria-sort={active ? (ascending ? 'ascending' : 'descending') : undefined}>
        <UnstyledButton className="sort-button" data-active={active || undefined} onClick={() => sortBy(value, active && !reversed)}>
          {label}{active && (ascending ? <IconArrowUp size={12} /> : <IconArrowDown size={12} />)}
        </UnstyledButton>
      </Table.Th>
    )
  }

  return (
    <>
      <PageHeader
        title="Repositories"
        description="Hosted repositories store your artifacts, proxies cache public registries, and groups combine both."
        action={isAdmin && <Button component={Link} to="/repositories/new" leftSection={<IconPlus size={16} />}>Create repository</Button>}
      />
      <LoadError error={error} retry={reload} />
      <Group mb="sm" gap="sm">
        <TextInput placeholder="Filter by name or description" aria-label="Filter repositories" leftSection={<IconSearch size={16} />} value={q}
          onChange={(e) => set('q', e.currentTarget.value)} style={{ flex: '1 1 240px' }} maw={{ sm: 420 }} />
        <SegmentedControl value={type} onChange={(v) => set('type', v === 'all' ? '' : v)} aria-label="Repository type" w={{ base: '100%', xs: 'auto' }}
          data={[{ value: 'all', label: 'All' }, { value: 'hosted', label: 'Hosted' }, { value: 'proxy', label: 'Proxy' }, { value: 'group', label: 'Group' }]} />
        {/* the table sorts by its column headers; cards have none */}
        <Select hiddenFrom="sm" w="100%" aria-label="Sort repositories" allowDeselect={false} value={sort.value} onChange={(v) => sortBy(v ?? 'name')}
          data={sorts.map(({ value, label }) => ({ value, label }))} />
      </Group>
      {present.length > 1 && (
        <div className="filter-pills" role="group" aria-label="Filter by format" style={{ marginBottom: 16 }}>
          {present.map((f) => (
            <UnstyledButton key={f.id} className="filter-pill" aria-pressed={formats.includes(f.id)} onClick={() => toggleFormat(f.id)}>
              <FormatIcon format={f.id} size={15} />{f.label}<small>{f.count}</small>
            </UnstyledButton>
          ))}
        </div>
      )}

      {/* phones: one card per repository instead of a table that scrolls sideways */}
      <Stack gap="xs" hiddenFrom="sm" mb="sm">
        {!data && !error && Array.from({ length: 4 }, (_, i) => <Skeleton key={i} h={96} radius="lg" />)}
        {shown.map((r) => {
          const f = formatInfo(r.format)
          return (
            <Card key={r.name} component={Link} to={`/repositories/${r.name}`} padding="md" className="select-card card-link">
              <Group justify="space-between" wrap="nowrap" align="flex-start" gap="sm">
                <Group gap="sm" wrap="nowrap" style={{ minWidth: 0 }}>
                  <ThemeIcon variant="light" color={f.color} size={36} radius="md"><f.icon size={20} /></ThemeIcon>
                  <div style={{ minWidth: 0 }}>
                    <Group gap={6} wrap="nowrap">
                      <Text fw={600} truncate="end">{r.name}</Text>
                      {r.private && <IconLock size={14} color="var(--mantine-color-dimmed)" aria-label="Private" style={{ flexShrink: 0 }} />}
                    </Group>
                    <Text size="xs" c="dimmed">{f.label} · {r.type}{r.access === 'read' && ' · read-only'}</Text>
                  </div>
                </Group>
                <StatusBadge repo={r} />
              </Group>
              {r.description && <Text size="sm" c="dimmed" lineClamp={2} mt="xs">{r.description}</Text>}
              <Text size="xs" c="dimmed" mt="xs">{plural(r.assetCount ?? 0, 'artifact')} · {formatBytes(r.size)} · {plural(r.downloads ?? 0, 'download')}</Text>
            </Card>
          )
        })}
      </Stack>

      <Card padding={0}>
        <Box visibleFrom="sm">
        <Table.ScrollContainer minWidth={820}>
          <Table verticalSpacing={10} horizontalSpacing="md">
            <Table.Thead>
              <Table.Tr>
                <SortTh value="name" label="Name" /><Table.Th>Type</Table.Th><Table.Th>Status</Table.Th>
                <SortTh value="artifacts" label="Artifacts" right /><SortTh value="size" label="Size" right /><SortTh value="downloads" label="Downloads" right /><Table.Th w={56}><VisuallyHidden>Actions</VisuallyHidden></Table.Th>
              </Table.Tr>
            </Table.Thead>
            <Table.Tbody>
              {!data && !error && Array.from({ length: 8 }, (_, i) => (
                <Table.Tr key={i}><Table.Td colSpan={7}><Skeleton h={36} /></Table.Td></Table.Tr>
              ))}
              {shown.map((r) => {
                const f = formatInfo(r.format)
                const url = repoUrl(base, r)
                return (
                  <Table.Tr key={r.name} className="row-link" onClick={() => navigate(`/repositories/${r.name}`)}>
                    <Table.Td>
                      <Group gap="sm" wrap="nowrap">
                        <Tooltip label={f.label}><ThemeIcon variant="light" color={f.color} size={34} radius="md"><f.icon size={19} aria-label={f.label} /></ThemeIcon></Tooltip>
                        <div style={{ minWidth: 0 }}>
                          <Group gap={6} wrap="nowrap">
                            <Anchor component={Link} to={`/repositories/${r.name}`} size="sm" fw={600} c="var(--mantine-color-text)" style={{ whiteSpace: 'nowrap' }} onClick={(e) => e.stopPropagation()}>{r.name}</Anchor>
                            {r.private && <Tooltip label="Private: sign-in required"><IconLock size={14} color="var(--mantine-color-dimmed)" /></Tooltip>}
                            {r.access === 'read' && <Badge size="sm" variant="light" color="gray">read-only</Badge>}
                          </Group>
                          <Text size="xs" c="dimmed" lineClamp={1} maw={460}>{r.description || f.label}</Text>
                        </div>
                      </Group>
                    </Table.Td>
                    <Table.Td><TypeBadge type={r.type} /></Table.Td>
                    <Table.Td><StatusBadge repo={r} /></Table.Td>
                    <Table.Td ta="right">{(r.assetCount ?? 0).toLocaleString()}</Table.Td>
                    <Table.Td ta="right" style={{ whiteSpace: 'nowrap' }}>{formatBytes(r.size)}</Table.Td>
                    <Table.Td ta="right">{(r.downloads ?? 0).toLocaleString()}</Table.Td>
                    <Table.Td onClick={(e) => e.stopPropagation()}><Copy value={url} label={`Copy ${url}`} /></Table.Td>
                  </Table.Tr>
                )
              })}
            </Table.Tbody>
          </Table>
        </Table.ScrollContainer>
        </Box>
        <Pager paging={paging} total={data && rows.length} noun="repositories" />
        {data && rows.length === 0 && (
          <EmptyState icon={<IconDatabaseOff />} title={data.length ? 'No repositories match your filters' : 'No repositories yet'}
            action={data.length ? <Button variant="light" onClick={() => setFilters('')}>Clear filters</Button>
              : isAdmin && <Button component={Link} to="/repositories/new">Create your first repository</Button>}>
            {data.length ? 'Try another format, type or search text.' : isAdmin ? 'Create one with the guided setup.' : 'Ask an administrator for access.'}
          </EmptyState>
        )}
      </Card>
    </>
  )
}
