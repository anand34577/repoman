import { Alert, Box, Button, Card, Group, Progress, SimpleGrid, Stack, Stepper, Table, Text, ThemeIcon } from '@mantine/core'
import { IconArrowLeft, IconArrowRight, IconCheck, IconInfoCircle } from '@tabler/icons-react'
import { useEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useAuth } from '../App'
import { api, useApi, type Format, type Repo, type RepoType } from '../api'
import { FORMATS, formatInfo, TYPES } from '../formats'
import { FormatBadge, LoadError, notifyError, notifyOk, PageHeader, TypeBadge, useUnsavedGuard } from '../util'
import { repoProblems, RepoSettingsFields } from './RepoConfig'

const blank: Repo = {
  name: '', format: 'maven', type: 'hosted', metadataTtl: 60, allowRedeploy: false, cleanupDays: 0, retainVersions: 0, quotaMb: 0,
  offline: false, private: false, createdAt: 0, members: [], remoteUrl: '',
}

const STEPS = ['Format', 'Type', 'Configure', 'Review']

/** Why a format can't be used with a repository type. */
const unavailable = (format: Format, label: string) =>
  format === 'lfs' ? 'Git LFS objects live on this server only, so only a hosted repository makes sense.'
    : format === 'conda' ? 'Public channel indexes are too large to merge. List several channels in .condarc instead.'
      : `${label} indexes are signed per repository and can't be merged. Configure clients with several sources instead.`

export default function RepoWizard() {
  const navigate = useNavigate()
  const { reloadRepos } = useAuth()
  const repos = useApi<Repo[]>('/repositories')
  const [step, setStep] = useState(0)
  const [reached, setReached] = useState(0) // the furthest step seen: earlier choices are marked as chosen, not before
  const [tried, setTried] = useState(false)
  const body = useRef<HTMLDivElement>(null)
  const [r, setR] = useState<Repo>(blank)
  const [busy, setBusy] = useState(false)
  const set = (p: Partial<Repo>) => setR((cur) => ({ ...cur, ...p }))
  const all = repos.data ?? []
  const f = formatInfo(r.format)

  const go = (n: number) => { setStep(n); setReached((x) => Math.max(x, n)) }
  // each step starts at the top, and keyboard focus moves along with it
  const first = useRef(true)
  useEffect(() => {
    if (first.current) { first.current = false; return }
    window.scrollTo({ top: 0 })
    body.current?.focus({ preventScroll: true })
  }, [step])

  const pickFormat = (format: Format) => {
    if (format !== r.format) setReached(1)
    set({ format })
    setStep(1)
    setReached((x) => Math.max(x, 1))
  }
  const pickType = (type: RepoType) => {
    if (reached >= 2 && type === r.type) return go(2) // going back to look must not wipe what was typed
    setTried(false)
    const fi = formatInfo(r.format)
    const suggested = `${r.format}-${type}`
    const taken = all.some((x) => x.name === suggested)
    const sameFormat = all.filter((x) => x.format === r.format && x.type !== 'group')
    set({
      type,
      name: taken ? '' : suggested,
      remoteUrl: type === 'proxy' ? fi.presets[0]?.url ?? '' : '',
      allowRedeploy: type === 'hosted' && (r.format === 'docker' || r.format === 'raw'),
      distribution: r.format === 'apt' && type === 'hosted' ? 'stable' : undefined,
      // sensible default: hosted members first, then proxies
      members: type === 'group' ? [...sameFormat.filter((x) => x.type === 'hosted'), ...sameFormat.filter((x) => x.type === 'proxy')].map((x) => x.name) : [],
    })
    go(2)
  }

  const review = () => {
    if (Object.values(repoProblems(r, all)).some(Boolean)) {
      setTried(true)
      setTimeout(() => body.current?.querySelector<HTMLElement>('[aria-invalid=true]')?.focus())
    } else go(3)
  }

  // from the configuration step on there is typed input to lose
  const leaveFreely = useUnsavedGuard(step >= 2)
  const create = () => {
    setBusy(true)
    api<Repo>('/repositories', { body: r })
      .then((saved) => {
        notifyOk(`Repository ${saved.name} is ready. Follow the steps below to connect a client.`, 'Repository created')
        reloadRepos()
        leaveFreely()
        navigate(`/repositories/${saved.name}/setup`)
      })
      .catch(notifyError)
      .finally(() => setBusy(false))
  }

  const summary: [string, React.ReactNode][] = [
    ['Name', <Text fw={600}>{r.name}</Text>],
    ['Format', <FormatBadge format={r.format} />],
    ['Type', <TypeBadge type={r.type} />],
    ...(r.type === 'proxy' ? [['Remote', r.remoteUrl], ['Metadata cache', r.metadataTtl ? `${r.metadataTtl} minutes` : 'Always re-check'], ['Remote credentials', r.remoteUsername ? r.remoteUsername : 'None']] as [string, string][] : []),
    ...(r.type === 'group' ? [['Members (in order)', r.members?.join(' → ')]] as [string, string][] : []),
    ...(r.type === 'hosted' ? [['Redeploy', r.allowRedeploy ? 'Allowed' : 'Disabled'], ['Quota', r.quotaMb ? `${r.quotaMb} MB` : 'Unlimited']] as [string, string][] : []),
    ...(r.format === 'apt' && r.type === 'hosted' ? [['Distribution', r.distribution]] as [string, string | undefined][] : []),
    ...(r.type !== 'group' ? [['Cleanup', [r.cleanupDays && `unused for ${r.cleanupDays} days`, r.retainVersions && `keep latest ${r.retainVersions} versions`].filter(Boolean).join(', ') || 'Off']] as [string, string][] : []),
    ['Visibility', r.private ? 'Private (sign-in required)' : 'Follows the server setting for anonymous access'],
  ]

  return (
    <>
      <PageHeader title="Create repository" description="Pick a format and a type; the rest comes with sensible defaults." />
      <Stepper active={step} onStepClick={(s) => s < step && setStep(s)} allowNextStepsSelect={false} mb="xl" size="sm" visibleFrom="sm">
        <Stepper.Step label="Format" description={step > 0 ? f.label : 'What will you store?'} />
        <Stepper.Step label="Type" description={step > 1 ? TYPES[r.type].label : 'Host, cache or combine'} />
        <Stepper.Step label="Configure" description="Name and options" />
        <Stepper.Step label="Review" description="Check and create" />
      </Stepper>
      <Box hiddenFrom="sm" mb="md">
        <Text size="sm" fw={500} mb={6}>Step {step + 1} of {STEPS.length}: {STEPS[step]}{step > 0 && <Text span size="sm" c="dimmed" fw={400}> · {f.label}{step > 1 && ` ${r.type}`}</Text>}</Text>
        <Progress value={((step + 1) / STEPS.length) * 100} size="sm" aria-label="Progress" />
      </Box>
      <LoadError error={repos.error} retry={repos.reload} />
      <div ref={body} tabIndex={-1} style={{ outline: 'none' }} role="group" aria-label={`Step ${step + 1}: ${STEPS[step]}`}>

      {step === 0 && (
        <SimpleGrid cols={{ base: 1, xs: 2, lg: 3, xl: 4 }} spacing="sm">
          {FORMATS.map((x) => (
            <Card key={x.id} padding="md" className="select-card" data-selected={(reached > 0 && r.format === x.id) || undefined} onClick={() => pickFormat(x.id)}
              role="button" tabIndex={0} onKeyDown={(e) => (e.key === 'Enter' || e.key === ' ') && (e.preventDefault(), pickFormat(x.id))}>
              <Group wrap="nowrap" align="flex-start" gap="sm">
                <ThemeIcon size={36} radius="md" variant="light" color={x.color}><x.icon size={21} /></ThemeIcon>
                <div style={{ minWidth: 0 }}>
                  <Text fw={600} size="sm">{x.label}</Text>
                  <Text size="sm" c="dimmed">{x.tagline}</Text>
                  <Text size="xs" c="dimmed" mt={4}>{x.clients}</Text>
                </div>
              </Group>
            </Card>
          ))}
        </SimpleGrid>
      )}

      {step === 1 && (
        <Stack>
          <SimpleGrid cols={{ base: 1, md: 3 }}>
            {(['hosted', 'proxy', 'group'] as RepoType[]).map((t) => {
              const ok = f.types.includes(t)
              const help = t === 'hosted' ? f.hostedHelp : t === 'proxy' ? f.proxyHelp : f.groupHelp
              return (
                <Card key={t} padding="lg" className="select-card" data-disabled={!ok || undefined} data-selected={(ok && reached > 1 && r.type === t) || undefined}
                  onClick={() => ok && pickType(t)} role={ok ? 'button' : undefined} tabIndex={ok ? 0 : undefined} style={ok ? undefined : { opacity: 1, background: 'transparent' }}
                  onKeyDown={(e) => ok && (e.key === 'Enter' || e.key === ' ') && (e.preventDefault(), pickType(t))} h="100%">
                  <TypeBadge type={t} />
                  <Text fw={600} mt="sm" c={ok ? undefined : 'dimmed'}>{ok ? TYPES[t].summary : `Not available for ${f.label}`}</Text>
                  <Text size="sm" c="dimmed" mt={4}>{ok ? TYPES[t].detail : unavailable(f.id, f.label)}</Text>
                  {ok && help && <Text size="sm" mt="sm"><b>For {f.label}:</b> {help}</Text>}
                </Card>
              )
            })}
          </SimpleGrid>
          {f.types.length === 3 && <Alert variant="light" color="gray" icon={<IconInfoCircle />}>
            Most teams create all three: a hosted repository for their own artifacts, a proxy for the public registry, and a group combining both that everyone points their tools at.
          </Alert>}
          <Group><Button variant="default" leftSection={<IconArrowLeft size={16} />} onClick={() => setStep(0)}>Back</Button></Group>
        </Stack>
      )}

      {step === 2 && (
        <Stack maw={820}>
          <RepoSettingsFields repo={r} set={set} repos={all} showErrors={tried} />
          <Group justify="space-between">
            <Button variant="default" leftSection={<IconArrowLeft size={16} />} onClick={() => setStep(1)}>Back</Button>
            <Button rightSection={<IconArrowRight size={16} />} onClick={review}>Review</Button>
          </Group>
        </Stack>
      )}

      {step === 3 && (
        <Stack maw={820}>
          <Card padding={0}>
            <Text fw={600} px="lg" pt="lg" pb="xs">Ready to create</Text>
            <Table variant="vertical" layout="fixed" horizontalSpacing="lg">
              <Table.Tbody>
                {summary.map(([k, v]) => <Table.Tr key={k}><Table.Th w={{ base: 140, sm: 200 }}>{k}</Table.Th><Table.Td style={{ overflowWrap: 'anywhere' }}>{v}</Table.Td></Table.Tr>)}
              </Table.Tbody>
            </Table>
            <Text size="sm" c="dimmed" px="lg" py="md" style={{ borderTop: '1px solid var(--rm-border)' }}>Next you'll get copy-paste instructions for {f.clients}.</Text>
          </Card>
          <Group justify="space-between">
            <Button variant="default" leftSection={<IconArrowLeft size={16} />} onClick={() => setStep(2)}>Back</Button>
            <Button leftSection={<IconCheck size={16} />} loading={busy} onClick={create}>Create repository</Button>
          </Group>
        </Stack>
      )}
      </div>
    </>
  )
}
