import { VisuallyHidden,
  ActionIcon, Avatar, Badge, Box, Button, Card, Group, Modal, PasswordInput, Radio, SegmentedControl, SimpleGrid, Skeleton, Stack, Switch, Table, Text, TextInput, Tooltip,
} from '@mantine/core'
import { useDebouncedValue } from '@mantine/hooks'
import { IconPencil, IconPlus, IconSearch, IconTrash, IconUserOff } from '@tabler/icons-react'
import { useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useAuth } from '../App'
import { api, useApi, type Role, type User, type UserStats } from '../api'
import { confirmAction, EmptyState, LoadError, notifyError, notifyOk, PageHeader, Pager, StatStrip, usePaging, useValidation, When } from '../util'

const roles: { value: Role; label: string; short: string; description: string; color: string }[] = [
  { value: 'viewer', label: 'Viewer', short: 'Browse and download', description: 'Browse, search and download from repositories they can read.', color: 'gray' },
  { value: 'developer', label: 'Developer', short: 'Also publish and delete', description: 'Everything a viewer can do, plus publish and delete artifacts.', color: 'blue' },
  { value: 'admin', label: 'Admin', short: 'Manage the server', description: 'Full control: repositories, users, settings, webhooks and tasks.', color: 'brand' },
]
const roleLabel = Object.fromEntries(roles.map((r) => [r.value, r.label])) as Record<Role, string>
const roleColor = Object.fromEntries(roles.map((r) => [r.value, r.color])) as Record<Role, string>

export default function Users() {
  const { user: me } = useAuth()
  const [editing, setEditing] = useState<User | 'new' | null>(null)
  // filters live in the URL, like the page number: a filtered list survives reload and can be shared
  const [params, setParams] = useSearchParams()
  const [q, setQ] = useState(params.get('q') ?? '') // typed text is kept here: the URL follows a moment later and would drop fast keystrokes
  const role = params.get('role') ?? ''
  const set = (key: string, value: string) => setParams((p) => { if (value) p.set(key, value); else p.delete(key); p.delete('page'); return p }, { replace: true })
  const paging = usePaging()
  const [dq] = useDebouncedValue(q.trim(), 250)
  const { data, total, error, loading, reload: reloadList } = useApi<User[]>(`/users?q=${encodeURIComponent(dq)}&role=${role}&${paging.query}`)
  const stats = useApi<UserStats>('/users/stats')
  const reload = () => { reloadList(); stats.reload() }

  const remove = (u: User) => confirmAction({
    title: `Delete user ${u.username}?`, danger: true, label: 'Delete user',
    body: 'Their sessions and API tokens stop working immediately. Artifacts they published are kept.',
    onConfirm: () => api(`/users/${encodeURIComponent(u.username)}`, { method: 'DELETE' }).then(() => { notifyOk('User deleted'); reload() }).catch(notifyError),
  })
  const disabled = stats.data?.disabled ?? 0

  const status = (u: User) => (
    <span className="status"><span className="dot" style={{ background: `var(--mantine-color-${u.disabled ? 'gray' : 'teal'}-6)` }} />{u.disabled ? 'Disabled' : 'Active'}</span>
  )
  const identity = (u: User) => (
    <Group gap="sm" wrap="nowrap" style={{ minWidth: 0 }}>
      <Avatar radius="xl" size={34} color="gray" aria-hidden>{u.username[0].toUpperCase()}</Avatar>
      <div style={{ minWidth: 0 }}>
        <Text size="sm" fw={500} c={u.disabled ? 'dimmed' : undefined} style={{ overflowWrap: 'anywhere' }}>{u.username}{u.username === me.username && <Text span c="dimmed" size="xs"> (you)</Text>}</Text>
        {u.email && <Text size="xs" c="dimmed" style={{ overflowWrap: 'anywhere' }}>{u.email}</Text>}
      </div>
    </Group>
  )
  const actions = (u: User) => (
    <Group gap={4} justify="flex-end" wrap="nowrap">
      <Tooltip label="Edit"><ActionIcon variant="subtle" color="gray" onClick={() => setEditing(u)} aria-label={`Edit ${u.username}`}><IconPencil size={16} /></ActionIcon></Tooltip>
      {u.username !== me.username && (
        <Tooltip label="Delete"><ActionIcon variant="subtle" color="gray" onClick={() => remove(u)} aria-label={`Delete ${u.username}`}><IconTrash size={16} /></ActionIcon></Tooltip>
      )}
    </Group>
  )

  return (
    <>
      <PageHeader title="Users & roles" description="Roles set what someone can do everywhere. Fine-tune access per repository on each repository's Access tab."
        action={<Button leftSection={<IconPlus size={16} />} onClick={() => setEditing('new')}>Add user</Button>} />
      <LoadError error={error} retry={reload} />
      {(data || !error) && <StatStrip stats={[
        { label: 'All users', value: stats.data?.total.toLocaleString(), hint: disabled ? `${disabled.toLocaleString()} disabled` : 'Everyone who can sign in' },
        ...[...roles].reverse().map((r) => ({ label: `${r.label}s`, value: stats.data?.[r.value].toLocaleString(), hint: r.short })),
      ]} />}
      {(data || !error) && (
        <Card padding={0}>
          <Group p="md" justify="space-between" gap="sm">
            <SegmentedControl size="xs" value={role} onChange={(v) => set('role', v)} aria-label="Role" w={{ base: '100%', xs: 'auto' }}
              data={[{ value: '', label: 'All' }, ...[...roles].reverse().map((r) => ({ value: r.value, label: `${r.label}s` }))]} />
            <TextInput size="xs" placeholder="Filter by name or email" aria-label="Filter users" leftSection={<IconSearch size={14} />} value={q} w={{ base: '100%', xs: 240 }}
              onChange={(e) => { setQ(e.currentTarget.value); set('q', e.currentTarget.value) }} />
          </Group>
          <Box hiddenFrom="sm">
            {!data && Array.from({ length: 4 }, (_, i) => <Skeleton key={i} h={40} mx="md" mb="md" w="auto" />)}
            {data?.map((u) => (
              <Group key={u.username} justify="space-between" wrap="nowrap" align="flex-start" px="md" py="sm" style={{ borderTop: '1px solid var(--rm-border)' }}>
                <Stack gap={6} style={{ minWidth: 0 }}>
                  {identity(u)}
                  <Group gap={6} pl={46}>
                    <Badge variant="light" color={roleColor[u.role]} style={{ flexShrink: 0 }}>{roleLabel[u.role]}</Badge>
                    {u.disabled ? status(u) : <When unix={u.lastLogin} never="never signed in" prefix="signed in " />}
                  </Group>
                </Stack>
                {actions(u)}
              </Group>
            ))}
          </Box>
          <Box visibleFrom="sm">
            <Table.ScrollContainer minWidth={700}>
              <Table horizontalSpacing="md" highlightOnHover style={{ opacity: loading && data ? 0.6 : 1 }}>
                <Table.Thead><Table.Tr><Table.Th>User</Table.Th><Table.Th>Role</Table.Th><Table.Th>Status</Table.Th><Table.Th>Last sign-in</Table.Th><Table.Th>Created</Table.Th><Table.Th w={90}><VisuallyHidden>Actions</VisuallyHidden></Table.Th></Table.Tr></Table.Thead>
                <Table.Tbody>
                  {!data && Array.from({ length: 4 }, (_, i) => <Table.Tr key={i}><Table.Td colSpan={6}><Skeleton h={36} /></Table.Td></Table.Tr>)}
                  {data?.map((u) => (
                    <Table.Tr key={u.username}>
                      <Table.Td>{identity(u)}</Table.Td>
                      <Table.Td><Badge variant="light" color={roleColor[u.role]}>{roleLabel[u.role]}</Badge></Table.Td>
                      <Table.Td>{status(u)}</Table.Td>
                      <Table.Td><When unix={u.lastLogin} /></Table.Td>
                      <Table.Td><When unix={u.createdAt} never="—" /></Table.Td>
                      <Table.Td>{actions(u)}</Table.Td>
                    </Table.Tr>
                  ))}
                </Table.Tbody>
              </Table>
            </Table.ScrollContainer>
          </Box>
          <Pager paging={paging} total={total} noun="users" />
          {data?.length === 0 && !total && <EmptyState icon={<IconUserOff />} title="No users match your filters"
            action={<Button variant="default" onClick={() => { setQ(''); setParams({}, { replace: true }) }}>Clear filters</Button>}>Try a different role, name or email.</EmptyState>}
        </Card>
      )}
      <Modal opened={!!editing} onClose={() => setEditing(null)} closeOnClickOutside={false} title={<Text fw={600}>{editing === 'new' ? 'Add user' : `Edit ${editing?.username ?? ''}`}</Text>} size="lg">
        {editing && <UserForm user={editing === 'new' ? undefined : editing} self={editing !== 'new' && editing.username === me.username}
          onCancel={() => setEditing(null)} onSaved={() => { setEditing(null); reload() }} />}
      </Modal>
    </>
  )
}

function UserForm({ user, self, onCancel, onSaved }: { user?: User; self: boolean; onCancel: () => void; onSaved: () => void }) {
  const [f, setF] = useState({ username: user?.username ?? '', email: user?.email ?? '', role: user?.role ?? 'developer', password: '', disabled: user?.disabled ?? false })
  const [busy, setBusy] = useState(false)
  const v = useValidation({
    username: !user && (!f.username ? 'Choose a username' : !/^[a-zA-Z0-9][a-zA-Z0-9._@-]{1,63}$/.test(f.username) && 'Use 2–64 letters, digits, ".", "_", "@" or "-", starting with a letter or digit'),
    email: !!f.email && !/^[^@\s]+@[^@\s]+\.[^@\s]+$/.test(f.email) && 'This does not look like an email address',
    password: (!user || f.password !== '') && (f.password.length < 8 ? 'Use at least 8 characters' : new TextEncoder().encode(f.password).length > 72 && 'Use at most 72 bytes'),
  })
  const save = () => {
    if (!v.check()) return
    setBusy(true)
    const req = user ? api(`/users/${encodeURIComponent(user.username)}`, { method: 'PUT', body: f }) : api('/users', { body: f })
    req.then(() => { notifyOk(user ? 'User updated' : `User ${f.username} created`); onSaved() }).catch(notifyError).finally(() => setBusy(false))
  }
  return (
    <form noValidate onSubmit={(e) => { e.preventDefault(); save() }}>
      <Stack>
        <SimpleGrid cols={{ base: 1, xs: 2 }}>
          <TextInput label="Username" withAsterisk={!user} disabled={!!user} data-autofocus={!user || undefined} value={f.username} onChange={(e) => setF({ ...f, username: e.currentTarget.value.trim() })}
            description={!user ? 'Letters, digits, ".", "_", "@" or "-"' : undefined} error={v.error('username')} autoComplete="off" autoCapitalize="none" spellCheck={false} />
          <TextInput label="Email" inputMode="email" description="Optional" value={f.email} onChange={(e) => setF({ ...f, email: e.currentTarget.value.trim() })} error={v.error('email')} autoComplete="off" />
        </SimpleGrid>
        <Radio.Group label="Role" description={self ? "You can't lower your own role. Ask another admin." : undefined} value={f.role} onChange={(v) => setF({ ...f, role: v as Role })}>
          <Stack gap="xs" mt="xs">
            {roles.map((r) => (
              <Radio.Card key={r.value} value={r.value} p="sm" radius="md" disabled={self && r.value !== 'admin'}>
                <Group wrap="nowrap" align="flex-start">
                  <Radio.Indicator />
                  <div><Text size="sm" fw={600}>{r.label}</Text><Text size="xs" c="dimmed">{r.description}</Text></div>
                </Group>
              </Radio.Card>
            ))}
          </Stack>
        </Radio.Group>
        <PasswordInput label={user ? 'Set a new password' : 'Password'} withAsterisk={!user} autoComplete="new-password"
          description={user ? 'Leave blank to keep the current password. Setting one signs the user out everywhere.' : 'At least 8 characters. Share it securely; they can change it under Account.'}
          value={f.password} onChange={(e) => setF({ ...f, password: e.currentTarget.value })} error={v.error('password')} />
        {user && !self && (
          <Switch label="Disable account" description="Blocks sign-in and all API tokens without deleting the user." checked={f.disabled}
            onChange={(e) => setF({ ...f, disabled: e.currentTarget.checked })} />
        )}
        <Group justify="flex-end"><Button variant="default" onClick={onCancel} disabled={busy}>Cancel</Button><Button type="submit" loading={busy}>{user ? 'Save changes' : 'Create user'}</Button></Group>
      </Stack>
    </form>
  )
}
