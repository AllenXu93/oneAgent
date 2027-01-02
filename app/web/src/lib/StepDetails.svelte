<script lang="ts">
  import { api } from './api'
  import { stepLabel, type StepGroup } from '../../../../shared/conversation-summary.ts'

  let { token, sessionKey, turn, group }: { token: string; sessionKey: string; turn: string; group: StepGroup } = $props()
  let open = $state(false)
  let steps = $state.raw<Awaited<ReturnType<typeof api.turn>>['turn']['blocks']>()
  let failed = $state(false)
  $effect(() => {
    if (!open) return
    const request = new AbortController()
    const { from, to } = group
    failed = false
    steps = undefined
    api.turn(token, sessionKey, turn, request.signal).then(({ turn: detail }) => {
      if (request.signal.aborted) return
      const slice = detail.blocks.slice(from, to)
      if (detail.key !== turn || slice.length !== to - from || slice.some(b => b.kind !== 'tool' && b.kind !== 'thinking')) {
        throw new Error('步骤已更新')
      }
      steps = slice
    }).catch(() => { if (!request.signal.aborted) failed = true })
    return () => request.abort()
  })
</script>

<details class="tool" class:failed={!!group.failed} bind:open>
  <summary>{stepLabel(group)}</summary>
  {#if failed}加载失败，重新展开可重试
  {:else if !steps}正在加载…
  {:else}
    {#each steps as block}
      {#if block.tool}
        <details>
          <summary>{block.tool.name} {block.tool.summary ?? ''}</summary>
          {#if block.tool.command}<pre>{block.tool.command}</pre>{/if}
          {#if block.tool.input}<pre>{JSON.stringify(block.tool.input, null, 2)}</pre>{/if}
          {#if block.tool.output}<pre>{block.tool.output}</pre>{/if}
        </details>
      {:else}<pre>{block.text ?? ''}</pre>{/if}
    {/each}
  {/if}
</details>
