import type { ReactNode } from 'react'
import { ActionIcon, Anchor, Badge, Button, Card, CloseButton, Group, Progress, SimpleGrid, Skeleton, Stack, Text, Tooltip } from '@mantine/core'
import { useLocalStorage } from '@mantine/hooks'
import { IconArrowRight, IconCircleCheck, IconDatabase, IconPlus, IconRefresh } from '@tabler/icons-react'
import { Link } from 'react-router-dom'
import { useAuth, useIsAdmin } from '../App'
import { useApi, type Asset, type Downloads, type Repo, type Stats } from '../api'
import { formatInfo, FormatIcon } from '../formats'
import { EmptyState, formatBytes, LoadError, PageHeader, plural, StatStrip, StatusBadge, timeAgo, useAutoRefresh } from '../util'
import { assetLink } from '../links'
import { DayChart } from '../usage'

function Panel({ title, link, children }: { title: string; link?: { to: string; label: string }; children: ReactNode }) {
  return (
    <Card padding="lg">
      <Group justify="space-between" mb="md" wrap="nowrap">
        <Text fw={600}>{title}</Text>
        {link && <Anchor component={Link} to={link.to} size="sm" style={{ whiteSpace: 'nowrap' }}>{link.label} <IconArrowRight size={14} style={{ verticalAlign: -2 }} /></Anchor>}
      </Group>
      {children}
    </Card>
  )
}

function AssetList({ title, assets, metric, empty }: { title: string; assets?: Asset[]; metric: (a: Asset) => string; empty: string }) {
  return (
    <Panel title={title}>
      {!assets ? <Stack gap="sm">{Array.from({ length: 3 }, (_, i) => <Skeleton key={i} h={34} />)}</Stack>
        : assets.length === 0 ? <Text c="dimmed" size="sm">{empty}</Text> : (
        <Stack gap="sm">
          {assets.map((a) => {
            const file = a.path.split('/').pop()
            return (
              <Group key={a.id} justify="space-between" wrap="nowrap">
                <div style={{ minWidth: 0 }}>
                  <Anchor component={Link} to={assetLink(a)} size="sm" fw={500} c="var(--mantine-color-text)" truncate="end" display="block">
                    {a.component || file}{a.version && <Text span c="dimmed" size="sm"> {a.version}</Text>}
                  </Anchor>
                  {/* the file name tells apart the jar, pom and sources of one version */}
                  <Text size="xs" c="dimmed" truncate="end">{a.repo}{a.component && ` · ${file}`}</Text>
                </div>
                <Text size="xs" c="dimmed" style={{ whiteSpace: 'nowrap' }}>{metric(a)}</Text>
              </Group>
            )
          })}
        </Stack>
      )}
    </Panel>
  )
}

const checklist = [
  { key: 'passwordChanged', label: 'Choose your own admin password', hint: 'The admin account still uses its first-run password, which is also stored in a file on the server.', to: '/account', cta: 'Change password' },
  { key: 'baseUrl', label: 'Set the public base URL', hint: 'Needed behind a reverse proxy so clients get correct links.', to: '/settings', cta: 'Open settings' },
  { key: 'token', label: 'Create an API token', hint: 'Tokens are safer than passwords in build tools and CI.', to: '/account?new=1', cta: 'Create token' },
  { key: 'clientConnected', label: 'Connect your first client', hint: 'Each repository has copy-paste setup for its build tools and package managers.', to: '/repositories', cta: 'Pick a repository' },
  { key: 'teamInvited', label: 'Invite your team', hint: 'Add users with viewer, developer or admin roles.', to: '/users', cta: 'Add users' },
  { key: 'notifications', label: 'Get notified about problems', hint: 'Send a push message through your Gotify server when an upstream goes down or a quota fills up.', to: '/notifications', cta: 'Set up notifications' },
] as const

/** Only the steps still to do: finished ones are a count, not a list to read past. */
function GettingStarted({ setup }: { setup: Stats['setup'] }) {
  const [hidden, setHidden] = useLocalStorage({ key: 'rm-hide-getting-started', defaultValue: false })
  const open = checklist.filter((c) => !setup[c.key])
  const done = checklist.length - open.length
  if (hidden || !open.length) return null
  return (
    <Card padding="lg" mb="md">
      <Group justify="space-between" mb="md" wrap="nowrap">
        <Group gap="md">
          <Text fw={600}>Finish setting up RepoMan</Text>
          <Group gap="xs" wrap="nowrap">
            <Progress value={(done / checklist.length) * 100} w={96} size="sm" aria-label="Setup progress" />
            <Text size="sm" c="dimmed">{done} of {checklist.length} done</Text>
          </Group>
        </Group>
        <CloseButton aria-label="Hide checklist" onClick={() => setHidden(true)} />
      </Group>
      <SimpleGrid cols={{ base: 1, sm: 2, lg: open.length === 4 ? 4 : 3 }} spacing="xl" verticalSpacing="lg">
        {open.map((c) => (
          <Stack key={c.key} gap={4} align="flex-start">
            <Text size="sm" fw={500}>{c.label}</Text>
            <Text size="sm" c="dimmed" style={{ flex: 1 }} visibleFrom="xs">{c.hint}</Text>
            <Button component={Link} to={c.to} size="xs" variant="light" mt={6}>{c.cta}</Button>
          </Stack>
        ))}
      </SimpleGrid>
    </Card>
  )
}

/** Downloads a proxy is fetching right now. Every client asking for the file meanwhile is served from the same download. */
function LiveDownloads() {
  const { data, error, reload } = useApi<Downloads>('/system/downloads')
  const active = data?.active ?? []
  useAutoRefresh(reload, active.length ? 2000 : 5000)
  const t = data?.totals
  return (
    <Panel title="Proxy downloads">
      {!data ? (error ? <Text size="sm" c="dimmed">Couldn't load the current downloads. Trying again every few seconds.</Text> : <Skeleton h={48} />) : active.length === 0 ? (
        <Text size="sm" c="dimmed">No proxy is fetching anything right now. Files being cached from an upstream appear here with their progress.</Text>
      ) : (
        <Stack gap="md" aria-live="polite">
          {active.map((d) => {
            const pct = d.total > 0 ? Math.min(100, (d.bytes / d.total) * 100) : 0
            return (
              <div key={d.repo + d.path}>
                <Group justify="space-between" wrap="nowrap" gap="xs" mb={4}>
                  <Tooltip label={`${d.repo}/${d.path}`} openDelay={400} withinPortal>
                    <Text size="sm" fw={500} truncate="end" style={{ minWidth: 0 }}>{d.path.split('/').pop()}</Text>
                  </Tooltip>
                  <Text size="xs" c="dimmed" style={{ whiteSpace: 'nowrap' }}>
                    {d.headersReceived ? <>{formatBytes(d.bytes)}{d.total > 0 && <> of {formatBytes(d.total)}</>}</> : 'connecting…'}
                  </Text>
                </Group>
                <Progress value={d.total > 0 ? pct : 100} animated={d.total <= 0 || pct < 100} size="sm" color={d.headersReceived ? 'brand' : 'gray'} />
                <Text size="xs" c="dimmed" mt={4}>{d.repo} · {plural(d.clients, 'client')} receiving it</Text>
              </div>
            )
          })}
        </Stack>
      )}
      {t && (t.started > 0 || t.failed > 0) && (
        <Text size="xs" c="dimmed" mt="md">
          Since the server started: {plural(t.started, 'download')}, {formatBytes(t.bytes)} received
          {t.joined > 0 && <>, {plural(t.joined, 'request')} served by a download already running</>}
          {t.failed > 0 && <>, <Text span c="var(--mantine-color-orange-light-color)" size="xs">{t.failed} failed{t.stalled > 0 && ` (${t.stalled} stalled)`}</Text></>}.
        </Text>
      )}
    </Panel>
  )
}

const statuses = [['online', 'teal', 'online'], ['degraded', 'orange', 'remote unavailable'], ['offline', 'gray', 'offline']] as const

function Health({ s }: { s?: Stats }) {
  const quota = (r: Repo) => Math.round(((r.size ?? 0) / (r.quotaMb * 1048576)) * 100)
  return (
    <Panel title="Repository health" link={{ to: '/repositories', label: 'All' }}>
      {!s ? <Stack gap="sm"><Skeleton h={22} /><Skeleton h={34} /></Stack> : <>
        <Group gap="md" mb="md">
          {statuses.filter(([k]) => s.statuses?.[k] || k === 'online').map(([k, color, label]) => (
            <span key={k} className="status"><span className="dot" style={{ background: `var(--mantine-color-${color}-6)` }} />{s.statuses?.[k] ?? 0} {label}</span>
          ))}
        </Group>
        {!s.attention?.length ? (
          <Group gap="xs" wrap="nowrap"><IconCircleCheck size={18} color="var(--mantine-color-teal-6)" /><Text size="sm" c="dimmed">Nothing needs your attention.</Text></Group>
        ) : (
          <Stack gap="sm">
            {s.attention.map((r) => (
              <div key={r.name}>
                <Group justify="space-between" wrap="nowrap" gap="sm">
                  <Anchor component={Link} to={`/repositories/${r.name}`} size="sm" fw={500} c="var(--mantine-color-text)" truncate="end" display="block">{r.name}</Anchor>
                  {r.status === 'degraded' || r.status === 'offline' ? <StatusBadge repo={r} />
                    : <span className="status"><span className="dot" style={{ background: 'var(--mantine-color-red-6)' }} />{quota(r) >= 100 ? 'Quota full' : `${quota(r)}% full`}</span>}
                </Group>
                <Text size="xs" c="dimmed" lineClamp={2} style={{ overflowWrap: 'anywhere' }}>
                  {r.status === 'degraded' ? r.health?.lastError : r.status === 'offline' ? 'Clients get errors until it is back online' : `Using ${formatBytes(r.size)} of its ${formatBytes(r.quotaMb * 1048576)} quota`}
                </Text>
              </div>
            ))}
          </Stack>
        )}
      </>}
    </Panel>
  )
}

/** Hosted (published here) against cached (copied by proxies), as one split bar with a legend. */
function StorageSplit({ s }: { s: Stats }) {
  const total = Math.max(1, s.hostedBytes + s.cachedBytes)
  const parts = [
    { label: 'Hosted', hint: 'published here', bytes: s.hostedBytes, color: 'var(--mantine-color-brand-5)' },
    { label: 'Cached', hint: 'copied by proxies', bytes: s.cachedBytes, color: 'var(--mantine-color-cyan-5)' },
  ]
  return (
    <div>
      <div className="bar-track" style={{ display: 'flex', height: 8, gap: 2 }} role="img"
        aria-label={parts.map((p) => `${p.label} ${formatBytes(p.bytes)}`).join(', ')}>
        {parts.filter((p) => p.bytes > 0).map((p) => (
          <div key={p.label} className="bar-fill" style={{ width: `${Math.max(2, (p.bytes / total) * 100)}%`, background: p.color }} />
        ))}
      </div>
      <Group gap="lg" mt="xs">
        {parts.map((p) => (
          <Group key={p.label} gap={7} wrap="nowrap">
            <span className="dot" style={{ background: p.color }} />
            <Text size="sm">{p.label} <b>{formatBytes(p.bytes)}</b> <Text span size="xs" c="dimmed">{p.hint}</Text></Text>
          </Group>
        ))}
      </Group>
    </div>
  )
}

function StoragePanel({ s, isAdmin }: { s?: Stats; isAdmin: boolean }) {
  const used = (s?.formats ?? []).filter((f) => f.repos > 0).sort((a, b) => b.bytes - a.bytes || b.assets - a.assets)
  const filled = used.filter((f) => f.assets > 0)
  const empty = used.filter((f) => f.assets === 0)
  const maxBytes = Math.max(1, ...filled.map((f) => f.bytes))
  return (
    <Panel title="Storage" link={isAdmin ? { to: '/storage', label: 'Details' } : undefined}>
      {!s ? <Stack gap="md">{Array.from({ length: 4 }, (_, i) => <Skeleton key={i} h={28} />)}</Stack>
        : !used.length ? <EmptyState icon={<IconDatabase />} title="No repositories yet" /> : <>
          <StorageSplit s={s} />
          {!filled.length && <Text size="sm" c="dimmed" mt="lg">Nothing stored yet.</Text>}
          <SimpleGrid cols={{ base: 1, sm: 2 }} spacing="xl" verticalSpacing="md" mt="lg">
            {filled.map((f) => (
              <div key={f.format}>
                <Group justify="space-between" mb={6} wrap="nowrap">
                  <Group gap={8} wrap="nowrap" style={{ minWidth: 0 }}>
                    <FormatIcon format={f.format} size={16} />
                    <Text size="sm" fw={500} truncate="end">{formatInfo(f.format).label}</Text>
                    <Text size="xs" c="dimmed" style={{ whiteSpace: 'nowrap' }}>{plural(f.assets, 'artifact')}</Text>
                  </Group>
                  <Text size="sm" style={{ whiteSpace: 'nowrap' }}>{formatBytes(f.bytes)}</Text>
                </Group>
                <div className="bar-track">
                  <div className="bar-fill" style={{ width: f.bytes ? `${Math.max(1, (f.bytes / maxBytes) * 100)}%` : 0, background: `var(--mantine-color-${formatInfo(f.format).color}-5)` }} />
                </div>
              </div>
            ))}
          </SimpleGrid>
          {empty.length > 0 && (
            <Group gap={6} mt="lg">
              <Text size="xs" c="dimmed">Set up, still empty:</Text>
              {empty.map((f) => (
                <Badge key={f.format} variant="default" leftSection={<FormatIcon format={f.format} size={12} />}>{formatInfo(f.format).label}</Badge>
              ))}
            </Group>
          )}
        </>}
    </Panel>
  )
}

export default function Dashboard() {
  const { user } = useAuth()
  const isAdmin = useIsAdmin()
  const { data: s, error, loading, reload } = useApi<Stats>('/stats')
  useAutoRefresh(reload, 60_000)
  const hour = new Date().getHours()
  const greeting = hour < 12 ? 'Good morning' : hour < 18 ? 'Good afternoon' : 'Good evening'
  const formats = s?.formats.filter((f) => f.assets > 0).length ?? 0
  const recentDownloads = s?.downloadsDaily?.reduce((n, d) => n + d.n, 0) ?? 0
  const typeMix = (['hosted', 'proxy', 'group'] as const).filter((t) => s?.types?.[t]).map((t) => `${s!.types[t]} ${t}`).join(' · ')
  const proxies = isAdmin && !!s?.types?.proxy

  return (
    <>
      <PageHeader title={`${greeting}, ${user.username}`}
        action={
          <Group gap="xs" wrap="nowrap">
            <Tooltip label="Refresh (updates itself every minute)"><ActionIcon variant="default" size={36} aria-label="Refresh dashboard" onClick={reload} loading={loading && !!s}><IconRefresh size={18} /></ActionIcon></Tooltip>
            {isAdmin && <Button component={Link} to="/repositories/new" leftSection={<IconPlus size={16} />} flex={{ base: 1, xs: 'none' }}>Create repository</Button>}
          </Group>} />
      <LoadError error={error} retry={reload} />
      {isAdmin && s && <GettingStarted setup={s.setup} />}

      <StatStrip stats={[
        { label: 'Repositories', value: s?.repositories.toLocaleString(), hint: typeMix, to: '/repositories' },
        { label: 'Artifacts', value: s?.assets.toLocaleString(), hint: formats ? `in ${plural(formats, 'format')}` : undefined, to: '/search' },
        { label: 'Storage on disk', value: s && formatBytes(s.storageBytes), to: isAdmin ? '/storage' : undefined,
          hint: s && s.logicalBytes > s.storageBytes ? `${formatBytes(s.logicalBytes - s.storageBytes)} saved by deduplication` : undefined },
        { label: 'Downloads', value: s?.downloads.toLocaleString(), hint: s && `${recentDownloads.toLocaleString()} in the last 30 days` },
      ]} />

      <Stack gap="md">
        <div className="split">
          <Panel title="Downloads, last 30 days">
            {!s ? <Skeleton h={190} /> : recentDownloads === 0
              ? <Text size="sm" c="dimmed">No downloads in the last 30 days. Point a client at a repository (its Setup tab shows how) and they show up here.</Text>
              : <DayChart days={s.downloadsDaily} height={170} />}
          </Panel>
          <Health s={s} />
        </div>
        <div className={proxies ? 'split' : undefined}>
          <StoragePanel s={s} isAdmin={isAdmin} />
          {proxies && <LiveDownloads />}
        </div>
        <SimpleGrid cols={{ base: 1, md: 2 }} spacing="md">
          <AssetList title="Recently published" assets={s?.recent} metric={(a) => timeAgo(a.createdAt)} empty="Nothing published yet. Open a hosted repository's Setup tab to publish your first artifact." />
          <AssetList title="Most downloaded" assets={s?.popular} metric={(a) => plural(a.downloads, 'download')} empty="No downloads yet." />
        </SimpleGrid>
      </Stack>
    </>
  )
}
