<script lang="ts">
  import type { Session } from './api'
  import { relative, shortPath, statusLabel, statusTone, title } from './format'

  let {
    sessions,
    loading = false,
    error = '',
    query = $bindable(''),
    machine = $bindable(''),
    onopen,
    onrefresh,
  }: {
    sessions: Session[]
    loading?: boolean
    error?: string
    query?: string
    machine?: string
    onopen: (session: Session) => void
    onrefresh: () => void
  } = $props()

  let machines = $derived([...new Set(sessions.map((session) => session.machine))].sort())
  let shown = $derived(
    sessions.filter((session) => {
      if (machine && session.machine !== machine) return false
      if (!query.trim()) return true
      const haystack = `${title(session)} ${session.cwd ?? ''} ${session.engine} ${session.native_id}`.toLowerCase()
      return haystack.includes(query.trim().toLowerCase())
    }),
  )
  let active = $derived(
    shown.filter(
      (session) =>
        session.status === 'in_progress' ||
        session.status === 'held' ||
        (session.status === 'incomplete' && session.incomplete_reason === 'input_required'),
    ).length,
  )
</script>

<div class="list-page">
  <div class="filters">
    <input class="search" placeholder="搜索标题、目录或引擎" bind:value={query} />
    <button class="refresh" onclick={onrefresh} disabled={loading} aria-label="刷新">
      {loading ? '…' : '刷新'}
    </button>
  </div>

  {#if machines.length > 1}
    <div class="chips">
      <button class:on={machine === ''} onclick={() => (machine = '')}>全部</button>
      {#each machines as name (name)}
        <button class:on={machine === name} onclick={() => (machine = name)}>{name}</button>
      {/each}
    </div>
  {/if}

  <p class="summary">
    {shown.length} 个会话{active > 0 ? ` · ${active} 个进行中` : ''}
  </p>

  {#if error}
    <p class="error">{error}</p>
  {/if}

  <div class="rows">
    {#each shown as session (session.machine + session.engine + session.native_id)}
      <button class="row" onclick={() => onopen(session)}>
        <span class="dot {statusTone(session)}"></span>
        <span class="body">
          <span class="title">{title(session)}</span>
          <span class="meta">
            {session.engine} · {session.machine}
            {#if session.cwd}<span class="path">{shortPath(session.cwd)}</span>{/if}
          </span>
        </span>
        <span class="side">
          <span class="time">{relative(session.updated_at)}</span>
          <span class="status {statusTone(session)}">{statusLabel(session)}</span>
        </span>
      </button>
    {:else}
      <p class="empty">{loading ? '加载中…' : error ? '无法读取会话' : '没有会话'}</p>
    {/each}
  </div>
</div>
