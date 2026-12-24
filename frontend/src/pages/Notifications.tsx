import { VisuallyHidden,
  ActionIcon, Alert, Badge, Box, Button, Card, Code, Group, List, Modal, MultiSelect, PasswordInput, Radio, SimpleGrid, Skeleton, Slider, Stack, Switch, Table, Text, TextInput,
  Tooltip,
} from '@mantine/core'
import { IconBell, IconInfoCircle, IconPencil, IconPlus, IconSend, IconTrash } from '@tabler/icons-react'
import { useState } from 'react'
import { api, useApi, type Notifier, type Repo } from '../api'
import { EVENT_GROUPS, NOTIFY_PRESETS, presetOf } from '../events'
import { confirmAction, EmptyState, HelpLabel, LoadError, notifyError, notifyOk, PageHeader, plural, useValidation, When } from '../util'

/** The outcome of the last delivery; a failure says why, since the reason is what people come to look for. */
export function Delivery({ status, at }: { status: string; at: number }) {
  if (!at) return <Text size="sm" c="dimmed">Nothing sent yet</Text>
  const ok = status.startsWith('2')
  const reason = status.replace(/^error: /, '').replace(/(Post|Get) "[^"]*": /, '') // the URL is already on the row; keep the cause in view
  return (
    <div style={{ minWidth: 0 }}>
      <Group gap={6}>
        <span className="status"><span className="dot" style={{ background: `var(--mantine-color-${ok ? 'teal' : 'red'}-6)` }} />{ok ? 'Delivered' : 'Failed'}</span>
        <When unix={at} />
      </Group>
      {!ok && <Text size="xs" c="dimmed" lineClamp={2} title={status} style={{ overflowWrap: 'anywhere' }}>{reason}</Text>}
    </div>
  )
}

/** How Gotify's apps treat a priority, so people can pick one without reading its docs. */
const priorityHint = (p: number) => (p === 0 ? 'stored, no notification' : p <= 3 ? 'silent notification' : p <= 7 ? 'notification with sound' : 'urgent: sound and pop-up')
const marks = [{ value: 0, label: '0' }, { value: 4, label: '4' }, { value: 8, label: '8' }, { value: 10, label: '10' }]

const exampleMessage = `Upstream unreachable
docker-hub
upstream request failed; cached content is still served: dial tcp: i/o timeout`

export default function Notifications() {
  const { data, error, reload } = useApi<Notifier[]>('/notifiers')
  const [editing, setEditing] = useState<Notifier | 'new' | null>(null)
  const [testing, setTesting] = useState<number>()

  const test = (id: number) => {
    setTesting(id)
    return api<{ ok: boolean; status: string }>(`/notifiers/${id}/test`, { method: 'POST' })
      .then((r) => { if (r.ok) notifyOk('Check your Gotify app: the test message was accepted.', 'Test notification sent'); else notifyError(new Error(r.status)); reload() })
      .catch(notifyError).finally(() => setTesting(undefined))
  }
  const toggle = (n: Notifier) => api(`/notifiers/${n.id}`, { method: 'PUT', body: { ...n, token: '', enabled: !n.enabled } })
    .then(() => { notifyOk(n.enabled ? 'Channel paused' : 'Channel resumed'); reload() }).catch(notifyError)
  const remove = (n: Notifier) => confirmAction({
    title: `Delete channel ${n.name}?`, danger: true, label: 'Delete', body: 'No further notifications will be sent to this server.',
    onConfirm: () => api(`/notifiers/${n.id}`, { method: 'DELETE' }).then(() => { notifyOk('Channel deleted'); reload() }).catch(notifyError),
  })

  const identity = (n: Notifier) => (
    <div style={{ minWidth: 0 }}>
      <Group gap="xs"><Text size="sm" fw={500} c={n.enabled ? undefined : 'dimmed'} style={{ overflowWrap: 'anywhere' }}>{n.name}</Text>
        {!n.hasToken && <Tooltip label="Imported without its token. Edit the channel and enter the application token."><Badge variant="light" color="orange">Token missing</Badge></Tooltip>}
      </Group>
      <Text size="xs" c="dimmed" ff="monospace" truncate="end" title={n.url}>{n.url}</Text>
    </div>
  )
  const sends = (n: Notifier) => NOTIFY_PRESETS.find((p) => p.value === presetOf(n.events))?.label ?? plural(n.events.length, 'selected event')
  const active = (n: Notifier, label = false) => <Switch checked={n.enabled} onChange={() => toggle(n)} label={label ? 'Active' : undefined} aria-label={`${n.enabled ? 'Pause' : 'Resume'} ${n.name}`} />
  const actions = (n: Notifier) => (
    <Group gap={4} justify="flex-end" wrap="nowrap">
      <Tooltip label="Send a test notification"><ActionIcon variant="subtle" color="gray" loading={testing === n.id} onClick={() => test(n.id)} aria-label={`Send a test notification to ${n.name}`}><IconSend size={16} /></ActionIcon></Tooltip>
      <Tooltip label="Edit"><ActionIcon variant="subtle" color="gray" onClick={() => setEditing(n)} aria-label={`Edit ${n.name}`}><IconPencil size={16} /></ActionIcon></Tooltip>
      <Tooltip label="Delete"><ActionIcon variant="subtle" color="gray" onClick={() => remove(n)} aria-label={`Delete ${n.name}`}><IconTrash size={16} /></ActionIcon></Tooltip>
    </Group>
  )

  return (
    <>
      <PageHeader title="Notifications" description="Get a push message on your phone or desktop when something needs attention: an upstream goes down, a quota fills up or a release is published."
        action={<Button leftSection={<IconPlus size={16} />} onClick={() => setEditing('new')}>Add channel</Button>} />
      <LoadError error={error} retry={reload} />
      {!data && !error && <Card mb="lg" aria-busy="true"><Stack>{Array.from({ length: 3 }, (_, i) => <Skeleton key={i} h={36} />)}</Stack></Card>}
      {data && <Card padding={0} mb="lg">
        {data.length === 0 ? (
          <EmptyState icon={<IconBell />} title="No notification channels yet" action={<Button variant="default" onClick={() => setEditing('new')}>Connect a Gotify server</Button>}>
            RepoMan sends messages to your own Gotify server, so nothing leaves your network. You choose which events are worth a notification.
          </EmptyState>
        ) : (<>
          <Box hiddenFrom="sm">
            {data.map((n, i) => (
              <Stack key={n.id} gap="xs" p="md" style={{ borderTop: i ? '1px solid var(--rm-border)' : undefined }}>
                {identity(n)}
                <Text size="sm" lineClamp={3}>{sends(n)} · {n.repos.length ? n.repos.join(', ') : 'all repositories'}</Text>
                <Delivery status={n.lastStatus} at={n.lastDelivery} />
                <Group justify="space-between">{active(n, true)}{actions(n)}</Group>
              </Stack>
            ))}
          </Box>
          <Box visibleFrom="sm">
            <Table.ScrollContainer minWidth={820}>
              <Table horizontalSpacing="md">
                <Table.Thead><Table.Tr><Table.Th>Channel</Table.Th><Table.Th>Sends</Table.Th><Table.Th>Repositories</Table.Th><Table.Th>Last delivery</Table.Th><Table.Th>Active</Table.Th><Table.Th w={120}><VisuallyHidden>Actions</VisuallyHidden></Table.Th></Table.Tr></Table.Thead>
                <Table.Tbody>
                  {data.map((n) => (
                    <Table.Tr key={n.id}>
                      <Table.Td maw={300}>{identity(n)}</Table.Td>
                      <Table.Td>
                        <Text size="sm">{sends(n)}</Text>
                        <Text size="xs" c="dimmed">Priority {n.priority}, problems {n.alertPriority}</Text>
                      </Table.Td>
                      <Table.Td maw={200}><Text size="sm" lineClamp={2}>{n.repos.length ? n.repos.join(', ') : 'All repositories'}</Text></Table.Td>
                      <Table.Td maw={280}><Delivery status={n.lastStatus} at={n.lastDelivery} /></Table.Td>
                      <Table.Td>{active(n)}</Table.Td>
                      <Table.Td>{actions(n)}</Table.Td>
                    </Table.Tr>
                  ))}
                </Table.Tbody>
              </Table>
            </Table.ScrollContainer>
          </Box>
        </>)}
      </Card>}

      <SimpleGrid cols={{ base: 1, md: 2 }}>
        <Card padding="lg">
          <Text fw={600} mb="xs">Connect Gotify in three steps</Text>
          <List type="ordered" size="sm" spacing="xs" pr="xl">
            <List.Item>In Gotify, open <b>Apps</b>, choose <b>Create application</b> (name it “RepoMan”) and copy its token.</List.Item>
            <List.Item>Here, choose <b>Add channel</b>, paste the server address and the token, and pick what you want to hear about.</List.Item>
            <List.Item>Save. RepoMan sends a test message straight away so you know it works.</List.Item>
          </List>
          <Text size="xs" c="dimmed" mt="sm">RepoMan must be able to reach the Gotify server over the network. Messages are retried twice, then dropped; the audit log always has the full history.</Text>
        </Card>
        <Card padding="lg">
          <Text fw={600} mb="xs">What a message looks like</Text>
          <Code block tabIndex={0}>{exampleMessage}</Code>
          <Text size="xs" c="dimmed" mt="xs">Title, what it is about, and who did it. With a base URL set under Settings, tapping the notification opens the repository.</Text>
        </Card>
      </SimpleGrid>

      <Modal opened={!!editing} onClose={() => setEditing(null)} closeOnClickOutside={false} size="lg" title={<Text fw={600}>{editing === 'new' ? 'Add notification channel' : 'Edit notification channel'}</Text>}>
        {editing && <ChannelForm channel={editing === 'new' ? undefined : editing} onCancel={() => setEditing(null)}
          onSaved={(newId) => { setEditing(null); if (newId) test(newId); else reload() }} />}
      </Modal>
    </>
  )
}

function ChannelForm({ channel, onCancel, onSaved }: { channel?: Notifier; onCancel: () => void; onSaved: (newId?: number) => void }) {
  const repos = useApi<Repo[]>('/repositories')
  const [n, setN] = useState({
    name: channel?.name ?? '', kind: 'gotify', url: channel?.url ?? '', token: '', priority: channel?.priority ?? 4, alertPriority: channel?.alertPriority ?? 8,
    events: channel?.events ?? [...NOTIFY_PRESETS[0].events], repos: channel?.repos ?? [], enabled: channel?.enabled ?? true,
  })
  const [preset, setPreset] = useState(() => (channel ? presetOf(channel.events) : 'problems'))
  const [busy, setBusy] = useState(false)
  const urlError = n.url && !/^https?:\/\/[^/\s]+/i.test(n.url) ? 'Start with http:// or https://' : n.url.replace(/\/+$/, '').endsWith('/message') ? 'Use the server address only, without /message' : undefined
  const v = useValidation({
    name: !n.name.trim() && 'Name this channel, e.g. after who receives it',
    url: !n.url.trim() && 'Enter the address of your Gotify server',
    token: !channel?.hasToken && !n.token.trim() && 'Paste the application token from Gotify (Apps → Create application)',
    events: preset === 'custom' && n.events.length === 0 && 'Choose at least one event, or pick “Everything” above',
  })

  const choose = (value: string) => {
    setPreset(value)
    const p = NOTIFY_PRESETS.find((x) => x.value === value)
    if (p) setN({ ...n, events: [...p.events] })
  }
  const save = () => {
    if (!v.check() || urlError) return
    setBusy(true)
    const req = channel ? api<void>(`/notifiers/${channel.id}`, { method: 'PUT', body: n }).then(() => undefined) : api<{ id: number }>('/notifiers', { body: n }).then((r) => r.id)
    req.then((id) => { notifyOk('Channel saved'); onSaved(id) }).catch(notifyError).finally(() => setBusy(false))
  }

  return (
    <form noValidate onSubmit={(e) => { e.preventDefault(); save() }}>
      <Stack>
        <TextInput label="Name" withAsterisk maxLength={100} placeholder="e.g. Ops phone" data-autofocus value={n.name} onChange={(e) => setN({ ...n, name: e.currentTarget.value })} error={v.error('name')} />
        <TextInput label="Gotify server URL" withAsterisk placeholder="https://gotify.example.com" description="The address you open Gotify at. A sub-path such as https://example.com/gotify works too."
          inputMode="url" autoCapitalize="none" spellCheck={false} value={n.url} error={urlError || v.error('url')} onChange={(e) => setN({ ...n, url: e.currentTarget.value.trim() })} />
        <PasswordInput label={<HelpLabel label="Application token" help="In Gotify: Apps → Create application → copy the token. This is not your Gotify password and not a client token." />}
          withAsterisk={!channel?.hasToken} placeholder={channel?.hasToken ? 'Leave blank to keep the current token' : 'A…'} autoComplete="off"
          value={n.token} onChange={(e) => setN({ ...n, token: e.currentTarget.value })} error={v.error('token')} />

        <Radio.Group label="What to send" value={preset} onChange={choose}>
          <Stack gap="xs" mt="xs">
            {NOTIFY_PRESETS.map((p) => <Radio key={p.value} value={p.value} label={p.label} description={p.description} />)}
            <Radio value="custom" label="Custom" description="Pick individual events." />
          </Stack>
        </Radio.Group>
        {preset === 'custom' && (
          <MultiSelect label="Events" data={EVENT_GROUPS} value={n.events} onChange={(events) => setN({ ...n, events })} searchable clearable
            placeholder={n.events.length ? '' : 'Choose at least one event'} error={v.error('events')} comboboxProps={{ withinPortal: true }} />
        )}
        <MultiSelect label="Repositories" placeholder={n.repos.length ? '' : 'All repositories'} data={repos.data?.map((r) => r.name) ?? []} value={n.repos} limit={100} error={repos.error && `The repository list could not be loaded: ${repos.error}`}
          onChange={(rs) => setN({ ...n, repos: rs })} searchable clearable
          description="Limit to events about these repositories. Server-wide events (sign-ins, tasks) are then not sent." />

        <SimpleGrid cols={{ base: 1, sm: 2 }} spacing="xl" pb="md">
          <div>
            <Text size="sm" fw={500}>Priority for routine events</Text>
            <Text size="xs" c="dimmed" mb={6}>{n.priority}: {priorityHint(n.priority)}</Text>
            <Slider min={0} max={10} step={1} marks={marks} value={n.priority} onChange={(v) => setN({ ...n, priority: v })} aria-label="Priority for routine events" />
          </div>
          <div>
            <Text size="sm" fw={500}>Priority for problems</Text>
            <Text size="xs" c="dimmed" mb={6}>{n.alertPriority}: {priorityHint(n.alertPriority)}</Text>
            <Slider min={0} max={10} step={1} marks={marks} color="orange" value={n.alertPriority} onChange={(v) => setN({ ...n, alertPriority: v })} aria-label="Priority for problems" />
          </div>
        </SimpleGrid>
        <Alert variant="light" icon={<IconInfoCircle />} py="xs">
          Problems are: upstream unreachable, quota reached, task failed, failed and blocked sign-ins.
        </Alert>
        <Switch label="Active" description="Paused channels keep their settings but send nothing." checked={n.enabled} onChange={(e) => setN({ ...n, enabled: e.currentTarget.checked })} />
        <Group justify="flex-end">
          <Button variant="default" onClick={onCancel} disabled={busy}>Cancel</Button>
          <Button type="submit" loading={busy}>{channel ? 'Save channel' : 'Save and send test'}</Button>
        </Group>
      </Stack>
    </form>
  )
}
