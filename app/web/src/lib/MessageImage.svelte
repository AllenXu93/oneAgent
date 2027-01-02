<script lang="ts">
  import { api } from './api'
  let { token, sessionKey, id }: { token: string; sessionKey: string; id: string } = $props()
  let host: HTMLSpanElement
  let src = $state('')
  let failed = $state(false)
  $effect(() => {
    const key = sessionKey, attachment = id, account = token
    src = ''
    failed = false
    const request = new AbortController()
    const observer = new IntersectionObserver(entries => {
      if (!entries.some(item => item.isIntersecting)) return
      observer.disconnect()
      api.thumbnail(account, key, attachment, request.signal).then(({ mime, data }) => {
        if (!/^image\/(png|jpeg|gif|webp)$/.test(mime)) throw new Error('图片不可用')
        if (!request.signal.aborted) src = 'data:' + mime + ';base64,' + data
      }).catch(() => { if (!request.signal.aborted) failed = true })
    })
    observer.observe(host)
    return () => { observer.disconnect(); request.abort() }
  })
</script>

<span bind:this={host}>
  {#if src}<img {src} alt="会话图片" />{:else}{failed ? '图片不可用' : '图片'}{/if}
</span>
<style>
  span { display: inline-grid; place-items: center; width: min(100%, 240px); height: 164px; vertical-align: middle; }
  img { max-width: 100%; max-height: 164px; object-fit: contain; }
</style>
