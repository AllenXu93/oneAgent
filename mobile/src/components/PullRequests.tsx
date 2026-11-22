import { useEffect, useState } from 'react'
import { Alert, ScrollView, Text, View } from 'react-native'

import { api, type Ref } from '@/lib/api'
import { mono, useTheme } from '@/lib/theme'
import type { PullFile, PullRequest, PullReview, ReviewDecision } from '@/lib/workflows'
import { WorkflowButton, WorkflowCard, WorkflowInput, useWorkflowJob, workflowLayout } from './WorkflowControls'

const decisions: Record<ReviewDecision, string> = { COMMENT: '评论', APPROVE: '批准', REQUEST_CHANGES: '要求修改' }

export function PullRequests({ gateway, token, session }: { gateway: string; token: string; session: Ref }) {
  const { c } = useTheme()
  const { busy, error, run } = useWorkflowJob()
  const [repository, setRepository] = useState('')
  const [list, setList] = useState<PullRequest[]>([])
  const [listPage, setListPage] = useState(1)
  const [listMore, setListMore] = useState(false)
  const [selected, setSelected] = useState<PullRequest>()
  const [files, setFiles] = useState<PullFile[]>([])
  const [filesPage, setFilesPage] = useState(0)
  const [reviews, setReviews] = useState<PullReview[]>([])
  const [reviewPage, setReviewPage] = useState(0)
  const [reviewMore, setReviewMore] = useState(false)
  const [patch, setPatch] = useState('')
  const [numberText, setNumberText] = useState('')
  const [body, setBody] = useState('')
  const [notice, setNotice] = useState('')

  const { machine, engine, native_id } = session
  useEffect(() => {
    void run(async () => {
      const response = await api.pullRequest<PullRequest[]>(gateway, token, { machine, engine, native_id }, { view: 'list' })
      setRepository(response.repository)
      setList(response.result)
      setListMore(response.result.length === 20)
    })
  }, [gateway, token, machine, engine, native_id, run])

  async function nextList() {
    const page = listPage + 1
    const response = await api.pullRequest<PullRequest[]>(gateway, token, session, { view: 'list', page })
    setList(current => [...current, ...response.result.filter(item => !current.some(old => old.number === item.number))])
    setListPage(page)
    setListMore(response.result.length === 20)
  }

  async function open(number: number) {
    if (!Number.isSafeInteger(number) || number < 1) throw new Error('请输入有效的 PR 编号')
    const response = await api.pullRequest<PullRequest>(gateway, token, session, { view: 'detail', number })
    setRepository(response.repository)
    setSelected(response.result)
    setFiles([])
    setFilesPage(0)
    setReviews([])
    setReviewPage(0)
    setReviewMore(false)
    setPatch('')
    setNotice('')
  }

  async function loadFiles(number: number) {
    const page = filesPage + 1
    const response = await api.pullRequest<PullFile[]>(gateway, token, session, { view: 'files', number, page })
    setFiles(current => [...current, ...response.result.filter(item => !current.some(old => old.filename === item.filename))])
    setFilesPage(page)
  }

  async function loadReviews(number: number, page: number) {
    const response = await api.pullRequest<PullReview[]>(gateway, token, session, { view: 'reviews', number, page })
    setReviews(current => page === 1 ? response.result : [...current, ...response.result.filter(item => !current.some(old => old.id === item.id))])
    setReviewMore(response.result.length === 20)
    setReviewPage(page)
  }

  function confirm(event: ReviewDecision, current: PullRequest) {
    Alert.alert(`提交「${decisions[event]}」？`, `${repository} #${current.number} · ${current.head.sha.slice(0, 8)}`, [
      { text: '返回', style: 'cancel' },
      { text: '提交到 GitHub', onPress: () => void run(async () => {
        await api.pullRequest<PullReview>(gateway, token, session, {
          view: 'submit', number: current.number, head: current.head.sha, body, event,
        })
        setBody('')
        setNotice('GitHub 已接收审阅')
        await loadReviews(current.number, 1)
      }) },
    ])
  }

  return <ScrollView contentContainerStyle={workflowLayout.body} keyboardShouldPersistTaps="handled">
    {repository ? <Text style={{ color: c.muted }}>{repository} · {session.machine}</Text> : null}
    {error && <Text accessibilityRole="alert" style={{ color: c.danger }}>{error}</Text>}
    {notice && <Text accessibilityLiveRegion="polite" style={{ color: c.success }}>{notice}</Text>}
    {!selected ? <>
      <WorkflowInput label="按 PR 编号打开" value={numberText} onChangeText={setNumberText} placeholder="例如 60" />
      <WorkflowButton label="打开" disabled={busy || !numberText.trim()} onPress={() => void run(() => open(Number(numberText)))} />
      {list.map(pull => <WorkflowCard key={pull.number}>
        <Text style={{ color: c.text, fontWeight: '700' }}>#{pull.number} {pull.title}</Text>
        <Text style={{ color: c.muted }}>{pull.draft ? '草稿 · ' : ''}{pull.head.ref} → {pull.base.ref}</Text>
        <WorkflowButton label="查看 PR" disabled={busy} onPress={() => { setBody(''); void run(() => open(pull.number)) }} />
      </WorkflowCard>)}
      {!list.length && !busy && !error && <Text style={{ color: c.muted }}>暂无打开的 PR</Text>}
      {listMore && <WorkflowButton label="加载更多 PR" disabled={busy} onPress={() => void run(nextList)} />}
    </> : <>
      <View style={workflowLayout.actions}>
        <WorkflowButton label="返回 PR 列表" disabled={busy} onPress={() => { setSelected(undefined); setBody(''); setNotice('') }} />
        <WorkflowButton label="刷新 PR" disabled={busy} onPress={() => void run(() => open(selected.number))} />
      </View>
      <WorkflowCard>
        <Text style={{ color: c.text, fontSize: 17, fontWeight: '700' }}>#{selected.number} {selected.title}</Text>
        <Text style={{ color: c.muted }}>{selected.head.ref} → {selected.base.ref} · {selected.head.sha.slice(0, 8)}</Text>
        {!!selected.body && <Text selectable style={{ color: c.text }}>{selected.body}</Text>}
      </WorkflowCard>
      <Text style={{ color: c.text, fontWeight: '700' }}>改动文件</Text>
      {files.map(file => <WorkflowCard key={file.filename}>
        <Text selectable style={{ color: c.text }}>{file.filename}</Text>
        <Text style={{ color: c.muted }}>{file.status} · +{file.additions} −{file.deletions}</Text>
        {file.patch ? <WorkflowButton label={patch === file.filename ? '收起补丁' : '查看补丁'} onPress={() => setPatch(current => current === file.filename ? '' : file.filename)} /> :
          <Text style={{ color: c.muted }}>GitHub 未提供文本补丁</Text>}
        {patch === file.filename && <ScrollView horizontal><Text selectable style={{ color: c.text, fontFamily: mono }}>{file.patch}</Text></ScrollView>}
      </WorkflowCard>)}
      {(!filesPage || files.length < Math.min(selected.changed_files ?? Number.MAX_SAFE_INTEGER, 3000) && files.length % 20 === 0 && files.length > 0) &&
        <WorkflowButton label={filesPage ? '加载更多文件' : '加载改动文件'} disabled={busy} onPress={() => void run(() => loadFiles(selected.number))} />}
      <Text style={{ color: c.text, fontWeight: '700' }}>审阅记录</Text>
      {reviews.map(review => <WorkflowCard key={review.id}>
        <Text style={{ color: c.text, fontWeight: '600' }}>{review.user?.login ?? 'GitHub'} · {review.state}</Text>
        {!!review.body && <Text selectable style={{ color: c.text }}>{review.body}</Text>}
      </WorkflowCard>)}
      {(!reviewPage || reviewMore) && <WorkflowButton label={reviewPage ? '加载更多审阅' : '加载审阅'} disabled={busy}
        onPress={() => void run(() => loadReviews(selected.number, reviewPage + 1))} />}
      {reviewPage > 0 && !reviews.length && <Text style={{ color: c.muted }}>暂无审阅</Text>}
      {selected.state === 'open' && <WorkflowCard>
        <WorkflowInput label="审阅意见" value={body} onChangeText={setBody} multiline editable={!busy} />
        <View style={workflowLayout.actions}>
          {(Object.keys(decisions) as ReviewDecision[]).map(event => <WorkflowButton key={event} label={decisions[event]}
            disabled={busy || event !== 'APPROVE' && !body.trim()} onPress={() => confirm(event, selected)} />)}
        </View>
      </WorkflowCard>}
    </>}
  </ScrollView>
}
