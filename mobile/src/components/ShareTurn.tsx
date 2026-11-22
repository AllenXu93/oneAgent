import { useEffect, useState } from 'react'
import { Alert, ScrollView, Share, Text, View } from 'react-native'

import { api, type Ref } from '@/lib/api'
import type { ResultAsset } from '@/lib/results'
import { useTheme } from '@/lib/theme'
import type { ShareSnapshot } from '@/lib/workflows'
import { WorkflowButton, WorkflowCard, WorkflowInput, useWorkflowJob, workflowLayout } from './WorkflowControls'

export function ShareTurn({ gateway, token, session, turn, assets }: {
  gateway: string; token: string; session: Ref; turn: string; assets: ResultAsset[]
}) {
  const { c } = useTheme()
  const { busy, error, run } = useWorkflowJob()
  const [title, setTitle] = useState('')
  const [includeUser, setIncludeUser] = useState(false)
  const [hours, setHours] = useState(24)
  const [files, setFiles] = useState<string[]>([])
  const [preview, setPreview] = useState<ShareSnapshot>()
  const [created, setCreated] = useState<ShareSnapshot>()
  const [shares, setShares] = useState<ShareSnapshot[]>([])
  const { machine, engine, native_id } = session
  const choices = assets.filter((item, index) => item.status === 'ready' && assets.findIndex(other => other.id === item.id) === index)

  useEffect(() => {
    void run(async () => setShares(await api.shares(gateway, token, { machine, engine, native_id })))
  }, [gateway, token, machine, engine, native_id, run])

  function choose(id: string) {
    setPreview(undefined)
    setFiles(current => current.includes(id) ? current.filter(item => item !== id) : [...current, id].slice(0, 8))
  }

  function prepare() {
    void run(async () => {
      setCreated(undefined)
      setPreview(await api.shareTurn(gateway, token, session, turn, { title, include_user: includeUser, files, hours, preview: true }))
    })
  }

  function publish() {
    void run(async () => {
      const created = await api.shareTurn(gateway, token, session, turn, {
        title, include_user: includeUser, files, hours, preview: false, proof: preview?.proof,
      })
      setCreated(created)
      setPreview(undefined)
      setShares(current => [created, ...current])
    })
  }

  function remove(item: ShareSnapshot) {
    Alert.alert('撤销分享？', item.title, [
      { text: '返回', style: 'cancel' }, { text: '撤销', style: 'destructive', onPress: () => void run(async () => {
        await api.revokeShare(gateway, token, session, item.id)
        setShares(current => current.filter(share => share.id !== item.id))
        if (created?.id === item.id) setCreated(undefined)
      }) },
    ])
  }

  const link = created?.path ? gateway.replace(/\/+$/, '') + created.path : ''
  return <ScrollView contentContainerStyle={workflowLayout.body} keyboardShouldPersistTaps="handled">
    {error && <Text accessibilityRole="alert" style={{ color: c.danger }}>{error}</Text>}
    <Text style={{ color: c.muted }}>有链接的人在有效期内可阅读本轮选中的内容。</Text>
    <WorkflowInput label="分享标题" value={title} onChangeText={value => { setTitle(value); setPreview(undefined) }} editable={!busy} placeholder="会话结果" />
    <WorkflowButton label="包含用户消息" selected={includeUser} disabled={busy}
      onPress={() => { setIncludeUser(value => !value); setPreview(undefined) }} />
    {choices.length > 0 && <WorkflowCard>
      <Text style={{ color: c.text, fontWeight: '700' }}>选择图片和文件 · 最多 8 项</Text>
      {choices.map(item => <WorkflowButton key={item.id} label={item.name || '图片'} selected={files.includes(item.id)}
        disabled={busy || files.length >= 8 && !files.includes(item.id)} onPress={() => choose(item.id)} />)}
    </WorkflowCard>}
    <View style={workflowLayout.actions}>
      {[1, 24, 168].map(value => <WorkflowButton key={value} label={value === 168 ? '7 天' : `${value} 小时`}
        selected={hours === value} disabled={busy} onPress={() => { setHours(value); setPreview(undefined) }} />)}
    </View>
    <WorkflowButton label="预览分享" disabled={busy} onPress={prepare} />
    {preview && <WorkflowCard>
      <Text style={{ color: c.text, fontSize: 16, fontWeight: '700' }}>{preview.title}</Text>
      {preview.messages?.map((item, index) => <Text key={index} selectable style={{ color: c.text }}>
        {item.role === 'user' ? '用户' : '助手'} · {item.text}
      </Text>)}
      {preview.files?.map(file => <Text key={file.id} style={{ color: c.text }}>{file.name}</Text>)}
      <WorkflowButton label="生成只读链接" disabled={busy} onPress={publish} />
    </WorkflowCard>}
    {!!link && <WorkflowCard>
      <Text selectable style={{ color: c.text }}>{link}</Text>
      <WorkflowButton label="分享链接" onPress={() => void Share.share({ message: link })} />
    </WorkflowCard>}
    {!!shares.length && <Text style={{ color: c.text, fontWeight: '700' }}>本会话已有分享</Text>}
    {shares.map(item => <WorkflowCard key={item.id}>
      <Text style={{ color: c.text }}>{item.title}</Text>
      <Text style={{ color: c.muted }}>到期 · {new Date(item.expires_at).toLocaleString()}</Text>
      <WorkflowButton label="撤销链接" disabled={busy} danger onPress={() => remove(item)} />
    </WorkflowCard>)}
  </ScrollView>
}
