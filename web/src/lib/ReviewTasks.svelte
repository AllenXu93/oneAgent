<script lang="ts">
  import { onMount } from 'svelte'
  import { errorMessage, reviews, refOf, type ReviewTask, type ReviewScope, type ReviewRevision, type Session, type Ref } from './api'
  import type { HandoffStatus, HandoffView } from './composer-draft'
  let { token, session, source = session, ontarget, onitems, onselect }: {
    token: string; session?: Session; source?: Session | null; ontarget?: (view: HandoffView) => void
    onitems?: (items: ReviewTask[]) => void; onselect?: (target: Ref, overview: boolean) => void
  } = $props()
  let tasks = $state<ReviewTask[]>([])
  let scope = $state<ReviewScope | null>(null)
  let scopeSource = $state<Ref | null>(null)
  let machine = $state(''), engine = $state('agy')
  let model = $state(''), effort = $state('')
  let catalog = $state<Awaited<ReturnType<typeof reviews.catalog>> | null>(null)
  let catalogError = $state(''), catalogRetry = $state(0)
  let busy = $state(false), error = $state(''), feedError = $state('')
  let startRetry = $state<{ task: ReviewTask; message: string } | null>(null)
  let parent = $derived(session && tasks.find(t => t.machine === session.machine && !!t.child && t.child.id === session.managed_id)?.source)
  let items = $derived(tasks.filter(t => !session || refOf(t.source) === refOf(parent || session)))
  let roots = $derived([...new Map(items.map(t => [refOf(t.source), t])).values()])
  let groups = $derived([...new Set(roots.map(t => t.current_workspace || t.workspace))])
  let opened = $state(false)
  let preparing = $derived(!!source && !!scopeSource && refOf(source) === refOf(scopeSource))
  let currentScope = $derived(preparing ? scope : null)
  let machines = $derived([...new Set(currentScope?.targets.map(m => m.machine) ?? [])])
  let options = $derived(catalog?.models?.[engine])
  let efforts = $derived(catalog?.clis?.find(cli => cli.installed && cli.cli === engine)?.capabilities?.efforts ?? [])
  const effortLabels: Record<string, string> = { off: '关闭', minimal: '极低', low: '低', medium: '中', high: '高', xhigh: '极高', max: '最高' }
  $effect(() => {
    const target = currentScope ? machine : ''
    if (!target) return
    const controller = new AbortController()
    catalogRetry
    catalog = null
    catalogError = ''
    reviews.catalog(token, target, controller.signal).then(result => {
      if (!controller.signal.aborted) catalog = result
    }).catch(e => {
      if (!controller.signal.aborted) catalogError = errorMessage(e)
    })
    return () => controller.abort()
  })
  let handoffStatus = $derived<HandoffStatus>(
    !preparing ? 'idle'
      : !currentScope ? (busy || !error ? 'scanning' : 'error')
        : !machines.length ? 'empty'
          : busy || !machine ? 'busy'
            : 'ready'
  )
  let handoffView = $derived<HandoffView>({
    active: preparing,
    target: preparing ? { machine, engine } : null,
    status: handoffStatus,
  })
  $effect(() => ontarget?.(handoffView))
  $effect(() => onitems?.(items))
  function link(r: Ref, overview = false) { return '#/' + (overview ? 'task' : 's') + '/' + [r.machine, r.engine, r.native_id].map(encodeURIComponent).join('/') }
  function select(event: MouseEvent, target: Ref, overview = false) {
    if (!onselect || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
    event.preventDefault()
    onselect(target, overview)
  }
  onMount(() => {
    const controller = new AbortController()
    async function follow() {
      let cursor = ''
      while (!controller.signal.aborted) {
        try {
          const page = await reviews.watch(token, cursor, controller.signal)
          if (controller.signal.aborted) return
          if (page.tasks) tasks = page.tasks
          cursor = page.revision
          feedError = ''
        } catch (e) {
          if (controller.signal.aborted) return
          feedError = errorMessage(e)
          await new Promise(resolve => setTimeout(resolve, 4000))
        }
      }
    }
    void follow()
    return () => controller.abort()
  })
  let scanSequence = 0
  async function scan() {
    if (!source || busy) return
    const from = source
    const sequence = ++scanSequence
    scopeSource = from
    scope = null
    machine = from.machine
    model = effort = ''
    busy = true; error = ''
    try {
      const next = await reviews.scan(token, from)
      if (sequence !== scanSequence) return
      scope = next
      if (!next.targets.some(target => target.machine === machine)) machine = next.targets[0]?.machine || ''
    } catch (e) {
      if (sequence === scanSequence) error = errorMessage(e)
    } finally {
      if (sequence === scanSequence) busy = false
    }
  }
  export function cancel() {
    scanSequence++
    scopeSource = null
    scope = null
    error = ''
    busy = false
  }
  async function start(id: string, retry = false): Promise<boolean> {
    if (busy) return false
    busy = true
    if (!retry) error = ''
    try {
      await reviews.start(token, id)
      // The inline retry and the list entry share this path. Clear the prompt
      // only when the task it was created for actually started.
      if (startRetry?.task.id === id) startRetry = null
      return true
    } catch (e) {
      const pending = startRetry
      if (retry && pending?.task.id === id) startRetry = { ...pending, message: errorMessage(e) }
      else error = errorMessage(e)
      return false
    } finally {
      busy = false
    }
  }
  async function retryStart() {
    const pending = startRetry
    if (!pending || busy) return
    await start(pending.task.id, true)
  }
  export async function sendReview(instruction: string): Promise<boolean> {
    const from = scopeSource
    // Never publish when the selected target is missing or no longer offered.
    if (!from || !currentScope || busy || !machine || !engine || !machines.includes(machine)) return false
    busy = true; error = ''
    startRetry = null
    try {
      let record: ReviewTask
      try {
        record = await reviews.publish(token, from, {
          machine, engine, instruction, use_workspace: true,
          model: model || undefined, effort: effort || undefined,
          source_revision: currentScope.source_revision,
        })
      } catch (e) {
        opened = true
        error = errorMessage(e)
        return false
      }
      // The task already exists now: never let a failed start trigger a second
      // publish. Show it in the existing list so its "接手" button retries start.
      tasks = [record, ...tasks.filter(task => task.id !== record.id)]
      scope = null
      scopeSource = null
      try {
        await reviews.start(token, record.id)
        return true
      } catch (e) {
        // Keep the published task reachable even when the list filters it out
        // (e.g. handing off from a child session under a parent overview).
        opened = true
        error = ''
        startRetry = { task: record, message: errorMessage(e) }
        return true
      }
    } finally {
      busy = false
    }
  }
</script>
{#snippet workspaceLine(path: string, revision?: ReviewRevision)}
  {@const branch = revision ? revision.branch || '游离 HEAD' : ''}
  <div class="workspace-line" title={branch ? path + ' · ' + branch : path}>
    <span>{path}</span>
    {#if branch}<span>· {branch}</span>{/if}
  </div>
{/snippet}
{#if items.length || session?.workspace || feedError || startRetry}
<details class="review" bind:open={opened}>
  <summary>工作区交接{items.length ? ' · ' + items.length : ''}</summary>
  {#if feedError}<p>{feedError}</p>{/if}
  {#each groups as group}
  {#if !session}<strong>{roots.find(t => (t.current_workspace || t.workspace) === group)?.workspace_name || group}</strong>{/if}
  {#each roots.filter(t => (t.current_workspace || t.workspace) === group) as root (refOf(root.source))}
    <div class="task"><strong><a href={link(root.source, true)} onclick={(e) => select(e, root.source, true)}>{(root.use_workspace ? root.instruction : root.requirement)?.trim().split('\n')[0]?.slice(0,100) || root.source.native_id} · 任务总览</a></strong>
      <div class="children">
        <a href={link(root.source)} onclick={(e) => select(e, root.source)}>{root.source.engine} · 实现</a>
        {#each items.filter(t => refOf(t.source) === refOf(root.source)) as task (task.id)}
          <details><summary>{task.engine} · 代码审查 · {task.machine}</summary>
            <p>{task.instruction}</p>
            {@render workspaceLine(task.source_dir, task.source_revision)}
            {#if task.paths?.length}<p>{task.paths.join('、')}</p>{/if}
            {#if task.child?.native_id}
              {@const child = {machine: task.machine,engine:task.engine,native_id:task.child.native_id}}
              <a href={link(child)} onclick={(e) => select(e, child)}>打开审查对话 · {task.child.status}</a>
            {:else if task.child}<p>已接手 · {task.child.cwd}</p>
            {:else}<button disabled={busy} onclick={() => start(task.id)}>在 {task.machine} 接手</button>{/if}
          </details>
        {/each}
      </div>
    </div>
  {/each}
  {/each}
  {#if source?.workspace && !preparing}<button disabled={busy} onclick={scan}>发起交接</button>{/if}
  {#if preparing && !currentScope}
    {#if busy}<span>正在读取工作区…</span>{:else}<button onclick={scan}>重新读取工作区</button>{/if}
    <button onclick={cancel}>取消</button>
  {/if}
  {#if currentScope}
    {@const scope = currentScope}
    {@render workspaceLine(source?.cwd || '目录未上报', scope.source_revision)}
    {#if machines.length > 1}<label>接手机器 <select bind:value={machine} onchange={() => { model = effort = '' }}>{#each machines as m}<option>{m}</option>{/each}</select></label>{/if}
    <label> CLI <select bind:value={engine} onchange={() => { model = effort = '' }}>{#each ['agy','grok','codex','claude','pi'] as cli}<option>{cli}</option>{/each}</select></label>
    {#if options?.models?.length}
      <label>模型 <select bind:value={model}>
        <option value="">{options.default ? `默认（${options.default}）` : '默认'}</option>
        {#each options.models as entry (entry.id)}<option value={entry.id}>{entry.id}</option>{/each}
      </select></label>
    {/if}
    {#if efforts.length}
      <label>推理强度 <select bind:value={effort}>
        <option value="">默认</option>
        {#each efforts as level}<option value={level}>{effortLabels[level] || level}</option>{/each}
      </select></label>
    {/if}
    {#if catalogError}<button title={catalogError} onclick={() => catalogRetry++}>重试读取模型</button>
    {:else if machine && !catalog}<span>正在读取模型…</span>{/if}
    <button disabled={busy} onclick={cancel}>取消</button>
  {/if}
  {#if startRetry}
    <p role="alert" class="start-retry">
      任务已创建（{startRetry.task.engine} · {startRetry.task.machine}），但启动失败：{startRetry.message}。
      <button type="button" disabled={busy} onclick={retryStart}>{busy ? '正在启动…' : '重试启动'}</button>
    </p>
  {/if}
  {#if error}<p role="alert">{error}</p>{/if}
</details>
{/if}
<style>
.review{padding:6px 12px;font-size:.86rem;overflow:auto;max-height:45vh;border-bottom:1px solid var(--line,#bbb)}
summary{cursor:pointer}.task{margin:8px 0}.children{margin-left:9px;padding-left:14px;border-left:1px solid currentColor;display:grid;gap:4px}
p{overflow-wrap:anywhere;white-space:pre-wrap}button{margin:4px}
.workspace-line{display:flex;gap:5px;margin:5px 0;color:var(--muted);font-size:.75rem;white-space:nowrap}
.workspace-line span{min-width:0;overflow:hidden;text-overflow:ellipsis}
.workspace-line span + span{flex-shrink:0;max-width:55%}
</style>
