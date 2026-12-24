import {
  ActionIcon, Alert, Box, Button, Chip, Collapse, Group, NumberInput, Paper, PasswordInput, SegmentedControl, Select, SimpleGrid, Stack,
  Switch, Text, TextInput, Textarea, Tooltip,
} from '@mantine/core'
import { IconInfoCircle, IconArrowDown, IconArrowUp, IconCircleCheck, IconCircleX, IconPlugConnected, IconX } from '@tabler/icons-react'
import { useState } from 'react'
import { api, type Repo, type RemoteTest } from '../api'
import { formatInfo } from '../formats'
import { HelpLabel, notifyError, Section, TypeBadge } from '../util'

export const NAME_RE = /^[a-z0-9][a-z0-9._-]{0,63}$/

const ttlPresets = [
  { value: '0', label: 'Always check' }, { value: '5', label: '5 min' }, { value: '60', label: '1 hour' }, { value: '1440', label: '1 day' },
]

/** What stops a repository from being saved, per field. The server checks the same rules. */
export function repoProblems(r: Repo, repos: Repo[], editing = false) {
  return {
    name: editing ? undefined : !r.name ? 'Choose a name'
      : !NAME_RE.test(r.name) ? 'Use lowercase letters, digits, ".", "_" or "-" (start with a letter or digit)'
        : repos.some((x) => x.name === r.name) ? 'A repository with this name already exists' : undefined,
    remoteUrl: r.type !== 'proxy' ? undefined : !r.remoteUrl ? 'Enter the address of the upstream repository'
      : !/^https?:\/\/[^/\s]+/i.test(r.remoteUrl) ? 'Start with http:// or https://' : undefined,
    members: r.type === 'group' && !r.members?.length ? 'Add at least one member' : undefined,
  }
}

/** Configuration sections for a repository; `editing` hides immutable fields. Empty required fields are flagged once `showErrors` is set. */
export function RepoSettingsFields({ repo: r, set, repos, editing, showErrors }: {
  repo: Repo; set: (p: Partial<Repo>) => void; repos: Repo[]; editing?: boolean; showErrors?: boolean
}) {
  const f = formatInfo(r.format)
  const problems = repoProblems(r, repos, editing)

  return (
    <Stack>
      <Section title="General" description={editing ? 'What people see in the repository list.' : 'How this repository is identified. The name becomes part of its URL.'}>
        {!editing && (
          <TextInput label="Name" required placeholder={`${r.format}-${r.type}`} value={r.name} error={(showErrors || r.name) && problems.name}
            description={`Clients will use …/${r.format === 'docker' ? '' : 'repository/'}${r.name || `${r.format}-${r.type}`}`}
            autoComplete="off" autoCapitalize="none" spellCheck={false}
            onChange={(e) => set({ name: e.currentTarget.value.toLowerCase().replace(/\s+/g, '-') })} />
        )}
        <Textarea label="Description" placeholder="What is this repository for? Who owns it?" autosize minRows={1}
          value={r.description ?? ''} onChange={(e) => set({ description: e.currentTarget.value })} />
      </Section>

      {r.type === 'proxy' && <RemoteSection repo={r} set={set} error={showErrors || r.remoteUrl ? problems.remoteUrl : undefined} />}
      {r.type === 'group' && <MembersSection repo={r} set={set} repos={repos} error={showErrors || editing ? problems.members : undefined} />}

      {r.type === 'hosted' && (
        <Section title="Deployment policy" description="What happens when someone uploads a file that already exists.">
          <SegmentedControl value={r.allowRedeploy ? 'allow' : 'deny'} onChange={(v) => set({ allowRedeploy: v === 'allow' })} aria-label="Deployment policy" maw={{ xs: 360 }} data={[
            { value: 'deny', label: 'Disable redeploy' },
            { value: 'allow', label: 'Allow redeploy' },
          ]} />
          <Text size="sm" c="dimmed">
            {r.allowRedeploy
              ? 'Existing files, versions and tags can be overwritten. Convenient for snapshots, latest tags and scratch repositories.'
              : 'Published versions can never change, so builds stay reproducible. Recommended for releases.'}
            {r.format === 'maven' && ' Maven SNAPSHOTs and maven-metadata.xml can always be updated.'}
          </Text>
          {r.format === 'apt' && (
            <TextInput label={<HelpLabel label="Distribution" help="The suite name clients put in their sources line, e.g. stable, bookworm or jammy." />}
              value={r.distribution ?? 'stable'} onChange={(e) => set({ distribution: e.currentTarget.value })} />
          )}
        </Section>
      )}

      {r.type !== 'group' && (
        <Section title="Storage & cleanup" description={r.type === 'proxy'
          ? 'Keep the cache lean by removing artifacts nobody uses anymore. They are re-downloaded on demand.'
          : 'Control how much this repository can grow and remove what you no longer need.'}>
          {r.type === 'hosted' && (
            <NumberInput label={<HelpLabel label="Storage quota (MB)" help="Uploads are refused once the repository reaches this size. 0 means unlimited." />}
              maw={{ xs: 360 }} min={0} thousandSeparator value={r.quotaMb} onChange={(v) => set({ quotaMb: Number(v) || 0 })} placeholder="0 = unlimited" />
          )}
          <SimpleGrid cols={{ base: 1, xs: 2 }}>
            <NumberInput label={<HelpLabel label="Delete if unused for (days)" help="Artifacts that haven't been downloaded or updated in this many days are deleted by the hourly cleanup task. 0 disables." />}
              min={0} value={r.cleanupDays} onChange={(v) => set({ cleanupDays: Number(v) || 0 })} />
            <NumberInput label={<HelpLabel label="Keep latest versions" help="Keep only the newest N versions of each component (e.g. each npm package, Maven artifact or Docker image). 0 keeps all." />}
              min={0} value={r.retainVersions} onChange={(v) => set({ retainVersions: Number(v) || 0 })} />
          </SimpleGrid>
          {(r.cleanupDays > 0 || r.retainVersions > 0) && (
            <Text size="xs" c="dimmed">Use “Preview cleanup” in the repository's Actions menu to see what would be removed before it happens.</Text>
          )}
        </Section>
      )}

      <Section title="Access & availability">
        <Switch checked={r.private} onChange={(e) => set({ private: e.currentTarget.checked })} label="Private repository"
          description="Its own address always asks for sign-in, even when anonymous access is on. A group that contains it and is not private still serves its files to anonymous users." />
        {editing && (
          <Switch checked={r.offline} color="orange" onChange={(e) => set({ offline: e.currentTarget.checked })} label="Offline"
            description="Refuse all client requests (e.g. during maintenance). Groups skip offline members." />
        )}
        <Text size="xs" c="dimmed">Grant individual users more or less access on the repository's Access tab.</Text>
      </Section>
      <Text size="xs" c="dimmed" component="div">
        {f.label}, {r.type}. The format and type can't be changed after creation.
      </Text>
    </Stack>
  )
}

function RemoteSection({ repo: r, set, error }: { repo: Repo; set: (p: Partial<Repo>) => void; error?: string }) {
  const f = formatInfo(r.format)
  const [wantsAuth, setWantsAuth] = useState(false)
  const auth = wantsAuth || !!r.remoteUsername // follows the values, so Discard brings the fields back too
  const [test, setTest] = useState<RemoteTest>()
  const [testing, setTesting] = useState(false)
  const runTest = () => {
    setTesting(true)
    api<RemoteTest>('/repositories/test-remote', { body: r }).then(setTest).catch(notifyError).finally(() => setTesting(false))
  }
  const [customTtl, setCustomTtl] = useState(false)
  const ttl = !customTtl && ttlPresets.some((p) => p.value === String(r.metadataTtl)) ? String(r.metadataTtl) : 'custom'

  return (
    <Section title="Remote" description="The upstream repository this proxy caches. Artifacts are fetched on first request and then served locally.">
      {f.presets.length > 0 && (
        <div>
          <Text size="sm" fw={500} mb={6}>Popular upstreams</Text>
          <Group gap="xs">
            {f.presets.map((p) => (
              <Chip key={p.url} size="sm" checked={r.remoteUrl === p.url} onChange={() => { set({ remoteUrl: p.url }); setTest(undefined) }}>{p.label}</Chip>
            ))}
          </Group>
        </div>
      )}
      <div>
        <TextInput label="Remote URL" required placeholder="https://" value={r.remoteUrl ?? ''} error={error} inputMode="url" autoCapitalize="none" spellCheck={false}
          description={r.format === 'yum' ? 'A baseurl containing repodata/ (mirrorlists and metalinks are not supported).' : r.format === 'apt' ? 'The archive root containing dists/ and pool/.' : r.format === 'conda' ? 'The channel URL that contains noarch/, e.g. https://conda.anaconda.org/conda-forge' : r.format === 'cargo' ? 'The sparse index URL that serves config.json, e.g. https://index.crates.io' : r.format === 'pub' ? 'A pub server root, e.g. https://pub.dev' : r.format === 'huggingface' ? 'e.g. https://huggingface.co (public repositories only).' : r.format === 'alpine' ? 'The mirror root that contains the v3.x folders, e.g. https://dl-cdn.alpinelinux.org/alpine' : undefined}
          onChange={(e) => { set({ remoteUrl: e.currentTarget.value.trim() }); setTest(undefined) }} />
        <Button mt="sm" size="xs" variant="default" leftSection={<IconPlugConnected size={14} />} onClick={runTest} loading={testing} disabled={!r.remoteUrl || !!error}>Test connection</Button>
      </div>
      {test && (
        <Alert color={test.ok ? 'teal' : 'red'} variant="light" icon={test.ok ? <IconCircleCheck /> : <IconCircleX />} py="xs" role="status" style={{ overflowWrap: 'anywhere' }}>
          {test.message} {test.status && <Text span size="xs" c="dimmed">({test.status}, {test.latencyMs} ms)</Text>}
        </Alert>
      )}
      <Switch checked={auth} onChange={(e) => { setWantsAuth(e.currentTarget.checked); if (!e.currentTarget.checked) set({ remoteUsername: '', remotePassword: '' }) }}
        label="The remote requires authentication" description="e.g. a private registry, GitHub Packages, or Docker Hub with a paid account to avoid rate limits." />
      <Collapse expanded={auth}>
        <SimpleGrid cols={{ base: 1, xs: 2 }}>
          <TextInput label="Username" autoComplete="off" value={r.remoteUsername ?? ''} onChange={(e) => set({ remoteUsername: e.currentTarget.value })} />
          <PasswordInput label="Password or token" placeholder={r.createdAt ? 'Leave blank to keep the saved one' : ''} value={r.remotePassword ?? ''} autoComplete="new-password"
            onChange={(e) => set({ remotePassword: e.currentTarget.value })} />
        </SimpleGrid>
      </Collapse>
      <div>
        <Text size="sm" fw={500}><HelpLabel label="Metadata cache time" help="Indexes, tag lists and package listings change upstream. They are re-checked after this long. Artifact files never change and are cached permanently." /></Text>
        <Group mt={6} gap="sm">
          <SegmentedControl size="xs" value={ttl} aria-label="Metadata cache time" w={{ base: '100%', xs: 'auto' }}
            onChange={(v) => { setCustomTtl(v === 'custom'); if (v !== 'custom') set({ metadataTtl: Number(v) }) }}
            data={[...ttlPresets, { value: 'custom', label: 'Custom' }]} />
          {ttl === 'custom' && <NumberInput w={140} size="xs" min={0} suffix=" min" value={r.metadataTtl} onChange={(v) => { setCustomTtl(true); set({ metadataTtl: Number(v) || 0 }) }} aria-label="Metadata cache minutes" />}
        </Group>
      </div>
    </Section>
  )
}

function MembersSection({ repo: r, set, repos, error }: { repo: Repo; set: (p: Partial<Repo>) => void; repos: Repo[]; error?: string }) {
  const members = r.members ?? []
  // the server checks access to the group, not to each member
  const exposed = members.filter((m) => repos.find((x) => x.name === m)?.private)
  const available = repos.filter((x) => x.format === r.format && x.name !== r.name && !members.includes(x.name))
  const move = (i: number, d: number) => {
    const m = [...members]
    ;[m[i], m[i + d]] = [m[i + d], m[i]]
    set({ members: m })
  }
  return (
    <Section title="Members" description="Requests are tried against members from top to bottom; the first one that has the artifact wins. Put hosted repositories first so your own packages take priority.">
      <Select aria-label="Add a member" limit={100} error={error} placeholder={available.length ? 'Add a repository…' : `No other ${formatInfo(r.format).label} repositories to add`} data={available.map((x) => ({ value: x.name, label: `${x.name} (${x.type})` }))}
        value={null} onChange={(v) => v && set({ members: [...members, v] })} searchable disabled={!available.length} />
      {members.length === 0 ? (
        !error && <Text size="sm" c="dimmed">No members yet.</Text>
      ) : (
        <Stack gap={6}>
          {members.map((m, i) => {
            const mr = repos.find((x) => x.name === m)
            return (
              <Paper key={m} withBorder p="xs" radius="md">
                <Group justify="space-between" wrap="nowrap">
                  <Group gap="sm" wrap="nowrap" style={{ minWidth: 0 }}>
                    <Text size="sm" c="dimmed" w={18} ta="right" style={{ flexShrink: 0 }}>{i + 1}</Text>
                    <Text size="sm" fw={500} style={{ overflowWrap: 'anywhere' }}>{m}</Text>
                    {mr && <Box visibleFrom="xs"><TypeBadge type={mr.type} /></Box>}
                  </Group>
                  <Group gap={2} wrap="nowrap">
                    <Tooltip label="Move up"><ActionIcon variant="subtle" color="gray" disabled={i === 0} onClick={() => move(i, -1)} aria-label={`Move ${m} up`}><IconArrowUp size={16} /></ActionIcon></Tooltip>
                    <Tooltip label="Move down"><ActionIcon variant="subtle" color="gray" disabled={i === members.length - 1} onClick={() => move(i, 1)} aria-label={`Move ${m} down`}><IconArrowDown size={16} /></ActionIcon></Tooltip>
                    <Tooltip label="Remove"><ActionIcon variant="subtle" color="gray" onClick={() => set({ members: members.filter((x) => x !== m) })} aria-label={`Remove ${m}`}><IconX size={16} /></ActionIcon></Tooltip>
                  </Group>
                </Group>
              </Paper>
            )
          })}
        </Stack>
      )}
      {!r.private && exposed.length > 0 && (
        <Alert color="gray" variant="light" icon={<IconInfoCircle />} title="This group also serves private members">
          {exposed.join(', ')} {exposed.length === 1 ? 'is' : 'are'} private, and {exposed.length === 1 ? 'its' : 'their'} files can be read through this group by anyone who can read the group. To require sign-in here too, mark the group private.
        </Alert>
      )}
    </Section>
  )
}
