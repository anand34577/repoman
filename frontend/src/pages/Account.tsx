import { ActionIcon, Alert, Badge, Box, Button, Card, Code, Group, Modal, PasswordInput, Radio, SegmentedControl, Skeleton, Stack, Table, Text, TextInput, Tooltip, VisuallyHidden } from '@mantine/core'
import { IconAlertTriangle, IconLink, IconLinkOff, IconPlus, IconSearch, IconTrash } from '@tabler/icons-react'
import { useEffect, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useAuth, useBaseUrl } from '../App'
import { api, useApi, type OidcIdentity, type OidcPublic, type Token, type TokenScope } from '../api'
import { confirmAction, Copy, fullDate, LoadError, notifyError, notifyOk, PageHeader, Pager, timeAgo, usePaging, useValidation, When } from '../util'

export default function Account() {
  const { user } = useAuth()
  return (
    <>
      <PageHeader title="Account & tokens" description={`Signed in as ${user.username} with the ${user.role} role.`} />
      <div className="split" style={{ alignItems: 'start' }}>
        <Tokens />
        <Stack>
          <SingleSignOn />
          <ChangePassword />
        </Stack>
      </div>
    </>
  )
}

const scopes: { value: TokenScope; label: string; color: string; description: string }[] = [
  { value: 'read', label: 'Read-only', color: 'gray', description: 'Browse, search and download. For build machines and servers that only install packages.' },
  { value: 'write', label: 'Read & publish', color: 'blue', description: 'Also publish and delete artifacts. For CI pipelines that release packages or images.' },
  { value: 'full', label: 'Full access', color: 'orange', description: 'Everything your account can do, including the management API. Only for trusted automation.' },
]
const scopeInfo = (s: TokenScope) => scopes.find((x) => x.value === s) ?? scopes[2]

function Tokens() {
  const { user } = useAuth()
  const base = useBaseUrl()
  const [scope, setScope] = useState<TokenScope>('write')
  const { data, error, reload } = useApi<Token[]>('/tokens')
  const [params, setParams] = useSearchParams()
  const [open, setOpen] = useState(false)
  const [name, setName] = useState('')
  const [days, setDays] = useState<number>(90)
  const [created, setCreated] = useState<string>()
  const [busy, setBusy] = useState(false)
  const v = useValidation({ name: !name.trim() && 'Give the token a name, so you can tell later what uses it' })

  // ?new=1 opens the dialog, also when a link or the command palette adds it while this page is already open
  const wanted = params.has('new')
  useEffect(() => {
    if (!wanted) return
    setCreated(undefined)
    setOpen(true)
    setParams((p) => { p.delete('new'); return p }, { replace: true })
  }, [wanted]) // eslint-disable-line react-hooks/exhaustive-deps
  const close = () => { setOpen(false); v.reset() }

  // snippet panels create a token per repository, so this list can get long
  const [q, setQ] = useState('')
  const paging = usePaging(25)
  const long = (data?.length ?? 0) > 25
  const matching = long && q.trim() ? data?.filter((t) => t.name.toLowerCase().includes(q.trim().toLowerCase())) : data
  const shown = long ? matching?.slice(paging.offset, paging.offset + paging.size) : matching
  const create = () => {
    if (!v.check()) return
    setBusy(true)
    api<{ token: string }>('/tokens', { body: { name: name.trim(), scope, expiresDays: days } })
      .then((r) => { setCreated(r.token); setName(''); v.reset(); reload() })
      .catch(notifyError).finally(() => setBusy(false))
  }

  const revoke = (t: Token) => confirmAction({
    title: `Revoke token ${t.name}?`, danger: true, label: 'Revoke token', body: 'Clients using this token lose access immediately.',
    onConfirm: () => api(`/tokens/${t.id}`, { method: 'DELETE' }).then(() => { notifyOk('Token revoked'); reload() }).catch(notifyError),
  })
  const access = (t: Token) => <Tooltip label={scopeInfo(t.scope).description} multiline maw={300}><Badge variant="light" color={scopeInfo(t.scope).color}>{scopeInfo(t.scope).label}</Badge></Tooltip>
  const expired = (t: Token) => !!t.expiresAt && t.expiresAt * 1000 < Date.now()
  const revokeButton = (t: Token) => <Tooltip label="Revoke"><ActionIcon variant="subtle" color="gray" onClick={() => revoke(t)} aria-label={`Revoke ${t.name}`}><IconTrash size={16} /></ActionIcon></Tooltip>
  const nameOf = (t: Token) => <><Text size="sm" fw={500} style={{ overflowWrap: 'anywhere' }}>{t.name}</Text><Text size="xs" c="dimmed" style={{ whiteSpace: 'nowrap' }}>Created {timeAgo(t.createdAt)}</Text></>

  return (
    <Card padding={0}>
      <Group justify="space-between" p="lg" pb="md">
        <Text fw={600}>API tokens</Text>
        <Button size="xs" leftSection={<IconPlus size={14} />} onClick={() => { setCreated(undefined); setOpen(true) }}>New token</Button>
        <Text size="sm" c="dimmed" w="100%">Use as the password for Maven, npm, pip, twine, Docker and curl, or as a bearer token for the REST API.</Text>
        {long && <TextInput size="xs" w="100%" placeholder="Filter by name" aria-label="Filter tokens" leftSection={<IconSearch size={14} />} value={q} onChange={(e) => { setQ(e.currentTarget.value); paging.setPage(1, true) }} />}
      </Group>
      {error && <Box px="lg"><LoadError error={error} retry={reload} /></Box>}
      {!data && !error && <Stack px="lg" pb="lg" aria-busy="true">{Array.from({ length: 3 }, (_, i) => <Skeleton key={i} h={32} />)}</Stack>}
      {!!data?.length && <>
        <Box hiddenFrom="lg">
          {shown?.map((t) => (
            <Group key={t.id} justify="space-between" wrap="nowrap" align="flex-start" px="lg" py="sm" style={{ borderTop: '1px solid var(--rm-border)' }}>
              <div style={{ minWidth: 0 }}>
                {nameOf(t)}
                <Group gap="xs" mt={6}>{access(t)}<When unix={t.lastUsed} never="Never used" prefix="Used " /></Group>
                <Text size="xs" mt={4} c={expired(t) ? 'var(--mantine-color-red-light-color)' : 'dimmed'}>{expired(t) ? 'Expired' : t.expiresAt ? `Expires ${timeAgo(t.expiresAt)}` : 'Never expires'}</Text>
              </div>
              {revokeButton(t)}
            </Group>
          ))}
        </Box>
        <Box visibleFrom="lg">
          <Table.ScrollContainer minWidth={500}>
            <Table verticalSpacing="xs" horizontalSpacing="lg">
              <Table.Thead><Table.Tr><Table.Th>Name</Table.Th><Table.Th>Access</Table.Th><Table.Th>Last used</Table.Th><Table.Th>Expires</Table.Th><Table.Th w={60}><VisuallyHidden>Actions</VisuallyHidden></Table.Th></Table.Tr></Table.Thead>
              <Table.Tbody>
                {shown?.map((t) => (
                  <Table.Tr key={t.id}>
                    <Table.Td>{nameOf(t)}</Table.Td>
                    <Table.Td>{access(t)}</Table.Td>
                    <Table.Td><When unix={t.lastUsed} /></Table.Td>
                    <Table.Td>{expired(t) ? <Badge variant="light" color="red">Expired</Badge> : <When unix={t.expiresAt} />}</Table.Td>
                    <Table.Td>{revokeButton(t)}</Table.Td>
                  </Table.Tr>
                ))}
              </Table.Tbody>
            </Table>
          </Table.ScrollContainer>
        </Box>
        {long && matching?.length === 0 && <Text size="sm" c="dimmed" ta="center" py="lg">No tokens match “{q}”.</Text>}
        {long && <Pager paging={paging} total={matching?.length} noun="tokens" />}
      </>}
      {data?.length === 0 && <Text size="sm" c="dimmed" ta="center" px="lg" pt="xs" pb="xl">No tokens yet. Create one per machine or CI pipeline instead of using your password.</Text>}

      <Modal opened={open} onClose={close} closeOnClickOutside={false} closeOnEscape={!created} title={<Text fw={600}>{created ? 'Your new API token' : 'New API token'}</Text>}>
        {created ? (
          <Stack>
            <Alert color="yellow" icon={<IconAlertTriangle />}>Copy this token now. It won't be shown again.</Alert>
            <Group wrap="nowrap" gap="xs"><Code style={{ wordBreak: 'break-all' }} flex={1}>{created}</Code><Copy value={created} label="Copy token" /></Group>
            <div>
              <Text size="sm" fw={500} mb={4}>Try it</Text>
              <Code block tabIndex={0}>{`curl -H "Authorization: Bearer ${created}" ${base}/api/v1/repositories`}</Code>
              <Text size="xs" c="dimmed" mt={4}>In package clients, use <b>{user.username}</b> as the username and the token as the password. Each repository's Setup tab has ready-made snippets.</Text>
            </div>
            <Group justify="flex-end"><Button onClick={close}>Done</Button></Group>
          </Stack>
        ) : (
          <form noValidate onSubmit={(e) => { e.preventDefault(); create() }}>
            <Stack>
              <TextInput label="Name" placeholder="e.g. CI pipeline, laptop" withAsterisk maxLength={100} data-autofocus value={name} onChange={(e) => setName(e.currentTarget.value)} error={v.error('name')} />
              <Radio.Group label="Access" value={scope} onChange={(v) => setScope(v as TokenScope)}>
                <Stack gap="xs" mt="xs">
                  {scopes.map((s) => <Radio key={s.value} value={s.value} label={s.label} description={s.description} />)}
                </Stack>
              </Radio.Group>
              <Text size="xs" c="dimmed" mt={-8}>A token can never do more than your own role ({user.role}) allows.</Text>
              <div>
                <Text size="sm" fw={500} mb={4}>Expires</Text>
                <SegmentedControl fullWidth value={String(days)} onChange={(v) => setDays(Number(v))}
                  data={[{ value: '30', label: '30 days' }, { value: '90', label: '90 days' }, { value: '365', label: '1 year' }, { value: '0', label: 'Never' }]} />
                <Text size="xs" c="dimmed" mt={4}>Short-lived tokens limit the damage if one leaks. Use one token per machine or pipeline.</Text>
              </div>
              <Group justify="flex-end"><Button variant="default" onClick={close} disabled={busy}>Cancel</Button><Button type="submit" loading={busy}>Create token</Button></Group>
            </Stack>
          </form>
        )}
      </Modal>
    </Card>
  )
}

function SingleSignOn() {
  const cfg = useApi<OidcPublic>('/auth/oidc/config')
  const id = useApi<OidcIdentity>('/auth/oidc/identity')
  const [params, setParams] = useSearchParams()
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    if (params.get('oidc') === 'linked') { notifyOk('SSO account linked'); setParams({}, { replace: true }); id.reload() }
  }, [params]) // eslint-disable-line react-hooks/exhaustive-deps
  if (!cfg.data?.enabled || !id.data) return null
  const { linked, email, linkedAt, hasPassword } = id.data

  const link = () => {
    setBusy(true)
    api<{ url: string }>('/auth/oidc/link', { method: 'POST', body: {} }).then((r) => { window.location.href = r.url }).catch((e) => { notifyError(e); setBusy(false) })
  }
  const unlink = () => confirmAction({
    title: 'Unlink SSO account?', danger: true, label: 'Unlink',
    body: 'You will sign in with your RepoMan username and password only. You can link again later.',
    onConfirm: () => api('/auth/oidc/link', { method: 'DELETE' }).then(() => { notifyOk('SSO account unlinked'); id.reload() }).catch(notifyError),
  })
  return (
    <Card padding="lg">
      <Group justify="space-between" align="flex-start">
        <div style={{ flex: '1 1 240px' }}>
          <Text fw={600}>Single sign-on</Text>
          {linked ? (
            <Text size="sm" c="dimmed">Linked to {cfg.data.label}{email ? ` as ${email}` : ''}{linkedAt ? ` · since ${fullDate(linkedAt)}` : ''}.</Text>
          ) : cfg.data.mergeEnabled ? (
            <Text size="sm" c="dimmed">Link your {cfg.data.label} identity to this account to sign in with one click. Your role, permissions and tokens stay the same.</Text>
          ) : (
            <Text size="sm" c="dimmed">Linking an SSO identity to existing accounts is turned off by your administrator.</Text>
          )}
          {linked && !hasPassword && <Text size="xs" c="var(--mantine-color-orange-light-color)" mt={4}>Set a password below before you can unlink; otherwise you would lose access.</Text>}
        </div>
        {linked
          ? <Button size="xs" variant="default" leftSection={<IconLinkOff size={14} />} disabled={!hasPassword} onClick={unlink}>Unlink</Button>
          : cfg.data.mergeEnabled && <Button size="xs" leftSection={<IconLink size={14} />} loading={busy} onClick={link}>Link {cfg.data.label}</Button>}
      </Group>
    </Card>
  )
}

function ChangePassword() {
  const id = useApi<OidcIdentity>('/auth/oidc/identity')
  const needsCurrent = id.data?.hasPassword !== false
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [confirm, setConfirm] = useState('')
  const [busy, setBusy] = useState(false)
  const mismatch = confirm !== '' && confirm !== next
  const v = useValidation({
    current: needsCurrent && !current && 'Enter your current password',
    next: next.length < 8 ? 'Use at least 8 characters' : new TextEncoder().encode(next).length > 72 ? 'Use at most 72 bytes' : needsCurrent && next === current && 'Choose a password different from the current one',
    confirm: confirm !== next && 'Passwords do not match',
  })

  const save = () => {
    if (!v.check()) return
    setBusy(true)
    api('/auth/password', { method: 'PUT', body: { current, new: next } })
      .then(() => { notifyOk('Other browsers signed in to this account were signed out.', 'Password changed'); setCurrent(''); setNext(''); setConfirm(''); v.reset(); id.reload() })
      .catch(notifyError)
      .finally(() => setBusy(false))
  }
  return (
    <Card padding="lg">
      <Text fw={600} mb="sm">{needsCurrent ? 'Change password' : 'Set a password'}</Text>
      {!needsCurrent && <Text size="sm" c="dimmed" mb="sm">Your account was created through single sign-on and has no password yet. Set one to use package clients with a password or to unlink SSO.</Text>}
      <form noValidate onSubmit={(e) => { e.preventDefault(); save() }}>
        <Stack>
          {needsCurrent && <PasswordInput label="Current password" withAsterisk value={current} onChange={(e) => setCurrent(e.currentTarget.value)} autoComplete="current-password" error={v.error('current')} />}
          <PasswordInput label="New password" withAsterisk description="At least 8 characters" value={next} onChange={(e) => setNext(e.currentTarget.value)} autoComplete="new-password" error={v.error('next')} />
          <PasswordInput label="Confirm new password" withAsterisk value={confirm} error={(mismatch && 'Passwords do not match') || v.error('confirm')} onChange={(e) => setConfirm(e.currentTarget.value)} autoComplete="new-password" />
          <Group justify="flex-end"><Button type="submit" loading={busy}>Update password</Button></Group>
        </Stack>
      </form>
    </Card>
  )
}
