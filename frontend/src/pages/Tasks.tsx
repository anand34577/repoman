import { Button, Card, Group, Loader, Skeleton, Stack, Text, Tooltip } from '@mantine/core'
import { useInterval } from '@mantine/hooks'
import { IconAlertTriangle, IconCircleCheck, IconPlayerPlay } from '@tabler/icons-react'
import { useEffect } from 'react'
import { api, useApi, type Task } from '../api'
import { confirmCompact, fullDate, LoadError, notifyError, notifyOk, PageHeader, timeAgo } from '../util'

const took = (ms: number) => (ms < 1000 ? `${ms} ms` : `${(ms / 1000).toFixed(1)} s`)

export default function Tasks() {
  const { data, error, reload } = useApi<Task[]>('/tasks')
  const running = data?.some((t) => t.running)
  const poll = useInterval(() => reload(), 1500)
  useEffect(() => { if (running) poll.start(); else poll.stop(); return poll.stop }, [running]) // eslint-disable-line react-hooks/exhaustive-deps

  const run = (t: Task) => api(`/tasks/${t.id}/run`, { method: 'POST' })
    .then(() => { notifyOk(`${t.name} started`); setTimeout(reload, 300) }).catch(notifyError)

  return (
    <>
      <PageHeader title="Scheduled tasks" description="Housekeeping RepoMan runs automatically. You can also start any task yourself." />
      <LoadError error={error} retry={reload} />
      {!data && !error && <Card aria-busy="true"><Stack>{Array.from({ length: 6 }, (_, i) => <Skeleton key={i} h={56} />)}</Stack></Card>}
      {data && (
        <Card padding={0}>
          {data.map((t, i) => (
            <Group key={t.id} px="lg" py="md" gap="lg" align="flex-start" style={{ borderTop: i ? '1px solid var(--rm-border)' : undefined }}>
              <div style={{ flex: '3 1 280px', minWidth: 0 }}>
                <Text fw={600} size="sm">{t.name}</Text>
                <Text size="sm" c="dimmed" mt={2}>{t.description}</Text>
                <Text size="xs" c="dimmed" mt={6}>{t.nextRun ? <Tooltip label={fullDate(t.nextRun)}><span>{t.schedule} · next run {timeAgo(t.nextRun)}</span></Tooltip> : 'Runs only when you start it'}</Text>
              </div>
              <Group gap="xs" wrap="nowrap" align="flex-start" style={{ flex: '2 1 220px', minWidth: 0 }} aria-live="polite">
                {t.running ? <><Loader size={16} mt={2} /><Text size="sm">Running…</Text></> : !t.lastRun ? <Text size="sm" c="dimmed">Not run yet</Text> : <>
                  {t.error ? <IconAlertTriangle size={16} color="var(--mantine-color-red-6)" aria-label="Failed" style={{ flexShrink: 0, marginTop: 2 }} />
                    : <IconCircleCheck size={16} color="var(--mantine-color-teal-6)" aria-label="Succeeded" style={{ flexShrink: 0, marginTop: 2 }} />}
                  <div style={{ minWidth: 0 }}>
                    <Text size="sm" style={{ overflowWrap: 'anywhere' }}>{t.error || t.result}</Text>
                    {t.error && t.result && <Text size="xs" c="dimmed">{t.result}</Text>}
                    <Tooltip label={fullDate(t.lastRun)}><Text size="xs" c="dimmed" w="fit-content" mt={2}>{timeAgo(t.lastRun)}, took {took(t.durationMs)}</Text></Tooltip>
                  </div>
                </>}
              </Group>
              <Button size="xs" variant="default" leftSection={<IconPlayerPlay size={14} />} disabled={t.running} onClick={() => (t.id === 'blob-compact' ? confirmCompact(() => run(t)) : run(t))} aria-label={`Run now: ${t.name}`}>Run now</Button>
            </Group>
          ))}
        </Card>
      )}
    </>
  )
}
