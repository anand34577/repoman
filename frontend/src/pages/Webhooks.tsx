import { VisuallyHidden,
  ActionIcon, Badge, Box, Button, Card, Code, Group, Modal, MultiSelect, PasswordInput, SimpleGrid, Skeleton, Stack, Switch, Table, Text, TextInput, Tooltip,
} from '@mantine/core'
import { IconPencil, IconPlus, IconRefresh, IconSend, IconTrash, IconWebhook } from '@tabler/icons-react'
import { useState } from 'react'
import { api, useApi, type Repo, type Webhook } from '../api'
import { WEBHOOK_EVENT_GROUPS } from '../events'
import { confirmAction, Copy, EmptyState, LoadError, notifyError, notifyOk, PageHeader, useValidation } from '../util'
import { Delivery } from './Notifications'

const verifyExample = `// Node.js: verify a delivery
const crypto = require('crypto')
const expected = 'sha256=' + crypto.createHmac('sha256', SECRET).update(rawBody).digest('hex')
if (!crypto.timingSafeEqual(Buffer.from(expected), Buffer.from(req.headers['x-repoman-signature']))) {
  return res.status(401).end()
}`

const payloadExample = `{
  "event": "docker.push",
  "actor": "alice",
  "target": "docker-hosted/team/api:1.4.0",
  "detail": "",
  "timestamp": 1760000000
}`

export default function Webhooks() {
  const { data, error, reload } = useApi<Webhook[]>('/webhooks')
  const [editing, setEditing] = useState<Webhook | 'new' | null>(null)
  const [testing, setTesting] = useState<number>()

  const test = (h: Webhook) => {
    setTesting(h.id)
    api<{ status: string }>(`/webhooks/${h.id}/test`, { method: 'POST' })
      .then((r) => { (r.status.startsWith('2') ? notifyOk : (m: string) => notifyError(new Error(m)))(`Test delivery: ${r.status}`); reload() })
      .catch(notifyError).finally(() => setTesting(undefined))
  }
  const remove = (h: Webhook) => confirmAction({
    title: `Delete webhook ${h.name}?`, danger: true, label: 'Delete', body: 'No further events will be sent to this URL.',
    onConfirm: () => api(`/webhooks/${h.id}`, { method: 'DELETE' }).then(() => { notifyOk('Webhook deleted'); reload() }).catch(notifyError),
  })

  const identity = (h: Webhook) => (
    <div style={{ minWidth: 0 }}>
      <Group gap="xs"><Text size="sm" fw={500} c={h.enabled ? undefined : 'dimmed'} style={{ overflowWrap: 'anywhere' }}>{h.name}</Text>{!h.enabled && <Badge variant="light" color="gray">Paused</Badge>}</Group>
      <Text size="xs" c="dimmed" ff="monospace" truncate="end" title={h.url}>{h.url}</Text>
    </div>
  )
  const scope = (h: Webhook) => `${h.events.length ? h.events.join(', ') : 'All events'} · ${h.repos.length ? h.repos.join(', ') : 'all repositories'}`
  const actions = (h: Webhook) => (
    <Group gap={4} justify="flex-end" wrap="nowrap">
      <Tooltip label="Send test event"><ActionIcon variant="subtle" color="gray" loading={testing === h.id} onClick={() => test(h)} aria-label={`Send a test event to ${h.name}`}><IconSend size={16} /></ActionIcon></Tooltip>
      <Tooltip label="Edit"><ActionIcon variant="subtle" color="gray" onClick={() => setEditing(h)} aria-label={`Edit ${h.name}`}><IconPencil size={16} /></ActionIcon></Tooltip>
      <Tooltip label="Delete"><ActionIcon variant="subtle" color="gray" onClick={() => remove(h)} aria-label={`Delete ${h.name}`}><IconTrash size={16} /></ActionIcon></Tooltip>
    </Group>
  )

  return (
    <>
      <PageHeader title="Webhooks" description="Tell other systems when something happens, for example to trigger a deployment when an image is pushed. For messages to people, use Notifications."
        action={<Button leftSection={<IconPlus size={16} />} onClick={() => setEditing('new')}>Add webhook</Button>} />
      <LoadError error={error} retry={reload} />
      {!data && !error && <Card mb="lg" aria-busy="true"><Stack>{Array.from({ length: 3 }, (_, i) => <Skeleton key={i} h={36} />)}</Stack></Card>}
      {data && <Card padding={0} mb="lg">
        {data.length === 0 ? (
          <EmptyState icon={<IconWebhook />} title="No webhooks yet" action={<Button variant="default" onClick={() => setEditing('new')}>Add your first webhook</Button>}>
            RepoMan POSTs a JSON event to your URL, signed with HMAC-SHA256 so you can verify it came from here.
          </EmptyState>
        ) : (<>
          <Box hiddenFrom="sm">
            {data.map((h, i) => (
              <Stack key={h.id} gap="xs" p="md" style={{ borderTop: i ? '1px solid var(--rm-border)' : undefined }}>
                <Group justify="space-between" wrap="nowrap" align="flex-start">{identity(h)}{actions(h)}</Group>
                <Text size="sm" lineClamp={3}>{scope(h)}</Text>
                <Delivery status={h.lastStatus} at={h.lastDelivery} />
              </Stack>
            ))}
          </Box>
          <Box visibleFrom="sm">
            <Table.ScrollContainer minWidth={800}>
              <Table horizontalSpacing="md">
                <Table.Thead><Table.Tr><Table.Th>Name</Table.Th><Table.Th>Events</Table.Th><Table.Th>Repositories</Table.Th><Table.Th>Last delivery</Table.Th><Table.Th w={120}><VisuallyHidden>Actions</VisuallyHidden></Table.Th></Table.Tr></Table.Thead>
                <Table.Tbody>
                  {data.map((h) => (
                    <Table.Tr key={h.id}>
                      <Table.Td maw={320}>{identity(h)}</Table.Td>
                      <Table.Td maw={260}><Text size="sm" lineClamp={2}>{h.events.length ? h.events.join(', ') : 'All events'}</Text></Table.Td>
                      <Table.Td maw={200}><Text size="sm" lineClamp={2}>{h.repos.length ? h.repos.join(', ') : 'All repositories'}</Text></Table.Td>
                      <Table.Td maw={280}><Delivery status={h.lastStatus} at={h.lastDelivery} /></Table.Td>
                      <Table.Td>{actions(h)}</Table.Td>
                    </Table.Tr>
                  ))}
                </Table.Tbody>
              </Table>
            </Table.ScrollContainer>
          </Box>
        </>)}
      </Card>}
      <SimpleGrid cols={{ base: 1, md: 2 }}>
        <Card padding="md"><Text fw={600} size="sm" mb="xs">Example payload</Text><Code block tabIndex={0}>{payloadExample}</Code>
          <Text size="xs" c="dimmed" mt="xs">Headers: X-RepoMan-Event, X-RepoMan-Signature. Failed deliveries are retried twice.</Text></Card>
        <Card padding="md"><Text fw={600} size="sm" mb="xs">Verifying the signature</Text><Code block tabIndex={0}>{verifyExample}</Code></Card>
      </SimpleGrid>
      <Modal opened={!!editing} onClose={() => setEditing(null)} closeOnClickOutside={false} size="lg" title={<Text fw={600}>{editing === 'new' ? 'Add webhook' : 'Edit webhook'}</Text>}>
        {editing && <WebhookForm hook={editing === 'new' ? undefined : editing} onCancel={() => setEditing(null)} onSaved={() => { setEditing(null); reload() }} />}
      </Modal>
    </>
  )
}

function WebhookForm({ hook, onCancel, onSaved }: { hook?: Webhook; onCancel: () => void; onSaved: () => void }) {
  const repos = useApi<Repo[]>('/repositories')
  const [h, setH] = useState({ name: hook?.name ?? '', url: hook?.url ?? '', secret: '', events: hook?.events ?? [], repos: hook?.repos ?? [], enabled: hook?.enabled ?? true })
  const [busy, setBusy] = useState(false)
  const v = useValidation({
    name: !h.name.trim() && 'Name this webhook, e.g. after the system it calls',
    url: !h.url.trim() ? 'Enter the URL that receives the events' : !/^https?:\/\/[^/\s]+/i.test(h.url) && 'Start with http:// or https://',
  })
  const save = () => {
    if (!v.check()) return
    setBusy(true)
    const req = hook ? api(`/webhooks/${hook.id}`, { method: 'PUT', body: h }) : api('/webhooks', { body: h })
    req.then(() => { notifyOk('Webhook saved'); onSaved() }).catch(notifyError).finally(() => setBusy(false))
  }
  const [reveal, setReveal] = useState(false)
  const genSecret = () => { setReveal(true); setH({ ...h, secret: Array.from(crypto.getRandomValues(new Uint8Array(24)), (b) => b.toString(16).padStart(2, '0')).join('') }) }
  return (
    <form noValidate onSubmit={(e) => { e.preventDefault(); save() }}>
      <Stack>
        <TextInput label="Name" withAsterisk maxLength={100} data-autofocus placeholder="e.g. Deploy pipeline" value={h.name} onChange={(e) => setH({ ...h, name: e.currentTarget.value })} error={v.error('name')} />
        <TextInput label="Payload URL" withAsterisk placeholder="https://ci.example.com/hooks/repoman" inputMode="url" autoCapitalize="none" spellCheck={false}
          value={h.url} onChange={(e) => setH({ ...h, url: e.currentTarget.value.trim() })} error={v.error('url')} />
        <Group align="flex-end" gap="xs">
          <PasswordInput style={{ flex: '1 1 240px' }} label="Signing secret" placeholder={hook?.hasSecret ? 'Leave blank to keep the current secret' : 'Recommended'}
            description="Used to compute the X-RepoMan-Signature header." value={h.secret} onChange={(e) => setH({ ...h, secret: e.currentTarget.value })} visible={reveal} onVisibilityChange={setReveal} autoComplete="off" />
          {h.secret && <Copy value={h.secret} label="Copy secret" />}
          <Button variant="default" leftSection={<IconRefresh size={16} />} onClick={genSecret}>Generate</Button>
        </Group>
        <MultiSelect label="Events" placeholder={h.events.length ? '' : 'All events'} data={WEBHOOK_EVENT_GROUPS} value={h.events} onChange={(events) => setH({ ...h, events })} searchable clearable
          description="Leave empty to receive every event." comboboxProps={{ withinPortal: true }} />
        <MultiSelect label="Repositories" placeholder={h.repos.length ? '' : 'All repositories'} data={repos.data?.map((r) => r.name) ?? []} value={h.repos} limit={100} error={repos.error && `The repository list could not be loaded: ${repos.error}`}
          onChange={(rs) => setH({ ...h, repos: rs })} searchable clearable description="Only events about these repositories. Leave empty for all." />
        <Switch label="Active" description="Paused webhooks keep their settings but send nothing." checked={h.enabled} onChange={(e) => setH({ ...h, enabled: e.currentTarget.checked })} />
        <Group justify="flex-end"><Button variant="default" onClick={onCancel} disabled={busy}>Cancel</Button><Button type="submit" loading={busy}>Save webhook</Button></Group>
      </Stack>
    </form>
  )
}
