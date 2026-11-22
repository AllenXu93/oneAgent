import { useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react'
import { ActivityIndicator, Image, Modal, Pressable, ScrollView, StyleSheet, Text, View } from 'react-native'
import { ArrowDown, ChevronLeft, ChevronRight, FileDiff, FileText, Layers, X } from 'lucide-react-native'
import { SafeAreaView } from 'react-native-safe-area-context'

import { ApiError, api, errorMessage, refOf } from '@/lib/api'
import { purgeResults, readResult, readReview, saveResult, saveReview } from '@/lib/resultCache'
import { exportResultFile } from '@/lib/resultFiles'
import { assetStatus, imageExtension, reviewStatus, type ResultAsset, type ResultContent, type ResultQuery, type ReviewFile, type ReviewPatch, type TurnResult } from '@/lib/results'
import { mono, useTheme } from '@/lib/theme'
import { ReportPreview } from './ReportPreview'
import { InlinePicture, ResultMediaContext, useResultImage, type PictureTarget, type ResultConnection } from './ResultMedia'
import { MenuRow } from './Sheet'
import { ShareTurn } from './ShareTurn'

interface LoadState<T> {
  value?: T
  error?: string
  offline?: boolean
  looking?: boolean
}

function offline(error: unknown) {
  return error instanceof ApiError && [0, 502, 503, 504].includes(error.status)
}

function denied(error: unknown) {
  return error instanceof ApiError && [401, 403].includes(error.status)
}

export function TurnResultsEntry({ turnID, result }: { turnID: string; result?: TurnResult }) {
  const { c } = useTheme()
  const media = useContext(ResultMediaContext)
  const [open, setOpen] = useState(false)
  const [cached, setCached] = useState<TurnResult>()
  const scope = media?.connection.scope
  const session = media && refOf(media.connection.session)
  useEffect(() => {
    if (!scope || !session) return
    let active = true
    void readResult(scope, session, turnID).then(value => { if (active) setCached(value) })
    return () => { active = false }
  }, [scope, session, turnID])
  if (!media) return null
  const summary = result ?? cached
  const hints = summary ? [
    summary.images?.length ? `${summary.images.length} 张图片` : '',
    reviewStatus(summary.review.summary),
    summary.artifacts?.length ? `${summary.artifacts.length} 个产物` : '',
  ].filter(Boolean).join(' · ') : ''
  return (
    <>
      <Pressable accessibilityRole="button" accessibilityLabel="查看本轮结果" onPress={() => setOpen(true)}
        style={({ pressed }) => [styles.entry, { backgroundColor: pressed ? c.hover : c.canvas, borderColor: c.border }]}>
        <Layers size={15} color={c.muted} strokeWidth={1.8} />
        <View style={{ flex: 1, gap: 3 }}>
          <Text style={{ color: c.text, fontSize: 13, fontWeight: '600' }}>本轮结果</Text>
          {hints ? <Text style={{ color: c.muted, fontSize: 11 }}>{hints}</Text> : null}
        </View>
        <ChevronRight size={15} color={c.muted} />
      </Pressable>
      {open && <TurnResultsScreen connection={media.connection} turnID={turnID} summary={summary} pushed={result}
        onSummary={setCached} onClose={() => setOpen(false)} />}
    </>
  )
}

type ResultPage =
  | { kind: 'home' }
  | { kind: 'share' }
  | { kind: 'files'; version: string }
  | { kind: 'patch'; version: string; file: ReviewFile }
  | { kind: 'artifact'; file: ResultAsset }
  | { kind: 'picture'; image: PictureTarget }

function TurnResultsScreen({ connection, turnID, summary, pushed, onSummary, onClose }: {
  connection: ResultConnection
  turnID: string
  summary?: TurnResult
  pushed?: TurnResult
  onSummary: (value: TurnResult | undefined) => void
  onClose: () => void
}) {
  const { c } = useTheme()
  const { gateway, token, scope, session } = connection
  const key = refOf(session)
  const [load, setLoad] = useState<LoadState<TurnResult> & { readAfter?: TurnResult }>({})
  const [page, setPage] = useState<ResultPage>({ kind: 'home' })
  const [attempt, setAttempt] = useState(0)
  const query = useCallback((input: ResultQuery, signal: AbortSignal) => api.turnResult(
    gateway, token, session, turnID, input, signal,
  ), [gateway, token, session, turnID])

  useEffect(() => {
    const controller = new AbortController()
    async function refresh() {
      try {
        const value = await query({}, controller.signal)
        if (controller.signal.aborted) return
        saveResult(scope, key, turnID, value)
        onSummary(value)
        setLoad({ value, readAfter: pushed })
      } catch (error) {
        if (controller.signal.aborted) return
        if (denied(error) || (error instanceof ApiError && error.status === 404)) {
          purgeResults(scope, key)
          onSummary(undefined)
        }
        const disconnected = offline(error)
        setLoad(previous => ({ value: disconnected ? previous.value : undefined, readAfter: previous.readAfter,
          error: errorMessage(error), offline: disconnected }))
      }
    }
    void refresh()
    return () => controller.abort()
  }, [query, key, scope, turnID, attempt, connection.online, pushed, onSummary])
  const current = load.error && !load.offline ? undefined
    : (pushed !== load.readAfter ? pushed : undefined) ?? load.value ?? summary
  const active: ResultPage = validPage(page, current) ? page : { kind: 'home' }
  const back = () => {
    if (active.kind === 'home') onClose()
    else if (active.kind === 'patch') setPage({ kind: 'files', version: active.version })
    else setPage({ kind: 'home' })
  }
  let title = '本轮结果'
  if (active.kind === 'share') title = '分享本轮结果'
  if (active.kind === 'files') title = '改动文件'
  if (active.kind === 'patch') title = active.file.path
  if (active.kind === 'artifact') title = active.file.name
  if (active.kind === 'picture') title = active.image.name || '原图'
  const status = current?.review.summary

  return (
    <PreviewModal close={back} title={title} back={active.kind !== 'home'}>
      {active.kind === 'home' && (
        <ScrollView contentContainerStyle={styles.body}>
          {load.error ? <LoadError message={load.offline && current ? '连接暂不可用，显示上次同步的结果' : load.error}
            retry={() => setAttempt(value => value + 1)} /> : !current && <ActivityIndicator color={c.muted} />}
          <View style={[styles.card, { borderColor: c.border }]}>
            <MenuRow label="分享本轮结果" detail="预览后生成限时只读链接" onPress={() => setPage({ kind: 'share' })} />
          </View>
          {current && status ? (
            <>
              <View style={[styles.card, { borderColor: c.border }]}>
                <MenuRow label={status.scope === 'workspace' ? '轮次期间工作区差异' : '查看改动'}
                  detail={reviewStatus(status) + (status.partial ? ' · 部分文件未纳入' : '') +
                    (status.added || status.deleted ? ` · +${status.added ?? 0} −${status.deleted ?? 0}` : '')}
                  icon={<FileDiff size={17} color={c.muted} />}
                  onPress={() => {
                    if (status.status === 'ready' && status.version) setPage({ kind: 'files', version: status.version })
                    else if (status.status === 'pending') setAttempt(value => value + 1)
                  }} />
              </View>
              <Text style={[styles.label, { color: c.text }]}>图片</Text>
              {current.images?.length ? (
                <View style={styles.pictures}>
                  {current.images.map((image, index) => (
                    <ResultPicture key={`${image.id}:${index}`} connection={connection} image={image}
                      choose={picture => setPage({ kind: 'picture', image: picture })} />
                  ))}
                </View>
              ) : <Text style={{ color: c.muted }}>{status.status === 'pending' ? '正在等待本轮图片' : '暂无图片'}</Text>}
              <Text style={[styles.label, { color: c.text }]}>发布的文件</Text>
              {current.artifacts?.length ? (
                <View style={[styles.card, { borderColor: c.border }]}>
                  {current.artifacts.map(file => (
                    <MenuRow key={file.id} label={file.name}
                      detail={file.status === 'ready' ? bytesLabel(file.size) : assetStatus(file.status)}
                      icon={<FileText size={17} color={c.muted} />}
                      onPress={() => { if (file.status === 'ready') setPage({ kind: 'artifact', file }) }} />
                  ))}
                </View>
              ) : <Text style={{ color: c.muted }}>{status.status === 'pending' ? '正在等待本轮文件' : '暂无已发布文件'}</Text>}
            </>
          ) : null}
        </ScrollView>
      )}
      {active.kind === 'share' && <ShareTurn gateway={gateway} token={token} session={session} turn={turnID}
        assets={[...(current?.images ?? []), ...(current?.artifacts ?? [])]} />}
      {(active.kind === 'files' || active.kind === 'patch') && (
        <View style={{ flex: 1, display: active.kind === 'files' ? 'flex' : 'none' }}>
          <ChangedFiles key={active.version} connection={connection} turnID={turnID} version={active.version}
            query={query} choose={file => setPage({ kind: 'patch', version: active.version, file })} />
        </View>
      )}
      {active.kind === 'patch' && <ChangedPatch key={active.file.id} connection={connection} turnID={turnID} version={active.version}
        query={query} file={active.file} />}
      {active.kind === 'artifact' && <ArtifactPreview key={active.file.id} connection={connection} file={active.file} query={query} />}
      {active.kind === 'picture' && <PicturePreview connection={connection} target={active.image} />}
    </PreviewModal>
  )
}

function validPage(page: ResultPage, result?: TurnResult): boolean {
  switch (page.kind) {
    case 'home':
    case 'share': return true
    case 'artifact': return !!result?.artifacts?.some(file => file.id === page.file.id)
    case 'picture': return !!result?.images?.some(image => image.id === page.image.id)
    case 'files':
    case 'patch': return result?.review.summary.version === page.version
  }
}

function ResultPicture({ connection, image, choose }: {
  connection: ResultConnection
  image: ResultAsset
  choose: (image: PictureTarget) => void
}) {
  return (
    <ResultMediaContext.Provider value={{ connection, openImage: choose }}>
      <InlinePicture target={{ id: image.id, name: image.name, version: image.version }} status={image.status} />
    </ResultMediaContext.Provider>
  )
}

export function OriginalImageModal({ connection, target, onClose }: {
  connection: ResultConnection
  target: PictureTarget
  onClose: () => void
}) {
  return <PreviewModal title={target.name || '原图'} close={onClose}><PicturePreview connection={connection} target={target} /></PreviewModal>
}

function PicturePreview({ connection, target }: { connection: ResultConnection; target: PictureTarget }) {
  const { c } = useTheme()
  const [retry, setRetry] = useState(0)
  const picture = useResultImage(connection, target, false, retry)
  return (
    <View style={{ flex: 1, padding: 12, gap: 8, justifyContent: 'center' }}>
      {picture.uri ? (
        <ScrollView maximumZoomScale={3} minimumZoomScale={1} centerContent
          style={{ flex: 1 }} contentContainerStyle={{ flexGrow: 1 }}>
          <Image source={{ uri: picture.uri }} style={{ flex: 1, width: '100%' }} resizeMode="contain" />
        </ScrollView>
      )
        : !picture.error ? <ActivityIndicator color={c.muted} /> : null}
      {picture.error ? <LoadError message={picture.error} retry={() => setRetry(value => value + 1)} />
        : picture.offline ? <Text style={{ textAlign: 'center', color: c.muted }}>离线图片</Text> : null}
    </View>
  )
}

type ReadTurnResult = (query: ResultQuery, signal: AbortSignal) => Promise<TurnResult>

function ChangedFiles({ connection, turnID, version, query, choose }: {
  connection: ResultConnection
  turnID: string
  version: string
  query: ReadTurnResult
  choose: (file: ReviewFile) => void
}) {
  const { c } = useTheme()
  const { scope, online } = connection
  const session = refOf(connection.session)
  const [pages, setPages] = useState<Record<number, { files: ReviewFile[]; next?: number }>>({})
  const [offset, setOffset] = useState(0)
  const [retry, setRetry] = useState(0)
  const [load, setLoad] = useState<LoadState<never>>({ looking: true })
  useEffect(() => {
    const controller = new AbortController()
    const put = (files: ReviewFile[], next?: number) => {
      setPages(current => ({ ...current, [offset]: { files, next } }))
    }
    void (async () => {
      const cached = await readReview(scope, session, turnID, version, '', offset)
      if (controller.signal.aborted) return
      if (!online && cached?.files) put(cached.files, cached.has_more ? cached.next_offset : undefined)
      setLoad({ looking: true, offline: !online && !!cached?.files })
      try {
        const { review } = await query({ review: { version, list: true, offset, limit: 50 } }, controller.signal)
        if (controller.signal.aborted) return
        if (review.summary.version !== version) throw new Error('改动已更新，请返回后重新查看')
        const files = review.files ?? []
        put(files, review.has_more ? review.next_offset : undefined)
        saveReview(scope, session, turnID, version, '', offset, { ...review, files })
        setLoad({})
      } catch (error) {
        if (controller.signal.aborted) return
        if (denied(error)) purgeResults(scope, session)
        const disconnected = offline(error)
        if (disconnected && cached?.files) put(cached.files, cached.has_more ? cached.next_offset : undefined)
        else if (!disconnected) setPages({})
        setLoad({ offline: disconnected && !!cached?.files, error: errorMessage(error) })
      }
    })()
    return () => controller.abort()
  }, [query, scope, session, turnID, version, offset, retry, online])
  const next = pages[offset]?.next
  const files = Object.values(pages).flatMap(page => page.files)
  return (
    <ScrollView contentContainerStyle={styles.body}>
      {files.map(file => (
        <MenuRow key={file.id} label={file.path}
          detail={[fileStatus(file.status), file.old_path ? `原路径 ${file.old_path}` : '',
            file.binary ? '二进制文件' : `+${file.added ?? 0} −${file.deleted ?? 0}`].filter(Boolean).join(' · ')}
          icon={<FileDiff size={17} color={c.muted} />} onPress={() => choose(file)} />
      ))}
      {!files.length && !load.looking && !load.error ? <Text style={{ color: c.muted }}>无改动</Text> : null}
      {load.looking ? <ActivityIndicator color={c.muted} /> : null}
      {load.error ? <LoadError message={load.offline ? '源机暂不可达，显示已缓存的改动文件' : load.error}
        retry={() => setRetry(value => value + 1)} /> : null}
      {next !== undefined && next > offset && !load.looking && (
        <Pressable accessibilityRole="button" onPress={() => setOffset(next)} hitSlop={8}>
          <Text style={{ color: c.accent, padding: 9 }}>加载更多文件</Text>
        </Pressable>
      )}
    </ScrollView>
  )
}

function fileStatus(status: string): string {
  switch (status[0]) {
    case 'A': return '新增'
    case 'D': return '删除'
    case 'R': return '重命名'
    case 'C': return '复制'
    case 'T': return '类型变更'
    case 'M': return '修改'
    default: return status
  }
}

function ChangedPatch({ connection, turnID, version, query, file }: {
  connection: ResultConnection
  turnID: string
  version: string
  query: ReadTurnResult
  file: ReviewFile
}) {
  const { c } = useTheme()
  const { scope, online } = connection
  const session = refOf(connection.session)
  const [load, setLoad] = useState<LoadState<ReviewPatch>>({ looking: !file.binary })
  const [retry, setRetry] = useState(0)
  const id = file.id
  const binary = file.binary
  useEffect(() => {
    if (binary) return
    const controller = new AbortController()
    void (async () => {
      const cached = await readReview(scope, session, turnID, version, id, 0)
      if (controller.signal.aborted) return
      setLoad({ looking: true, value: online ? undefined : cached?.patch, offline: !online && !!cached?.patch })
      try {
        const { review } = await query({ review: { version, file_id: id } }, controller.signal)
        if (controller.signal.aborted) return
        if (review.summary.version !== version || !review.patch || review.patch.file_id !== id) {
          throw new Error('补丁已更新或不可用，请返回后重试')
        }
        saveReview(scope, session, turnID, version, id, 0, review)
        setLoad({ value: review.patch })
      } catch (error) {
        if (controller.signal.aborted) return
        if (denied(error)) purgeResults(scope, session)
        const value = offline(error) ? cached?.patch : undefined
        setLoad({ value, offline: !!value, error: errorMessage(error) })
      }
    })()
    return () => controller.abort()
  }, [query, scope, session, turnID, version, id, binary, retry, online])
  const patch = load.value
  return (
    <ScrollView contentContainerStyle={styles.body}>
      {file.binary ? <Text style={{ color: c.muted }}>二进制文件，没有文本补丁</Text> : null}
      {load.looking && !patch ? <ActivityIndicator color={c.muted} /> : null}
      {load.error ? <LoadError message={load.offline ? '源机暂不可达，显示已缓存的补丁' : load.error}
        retry={() => setRetry(value => value + 1)} /> : null}
      {!patch?.text && patch ? <Text style={{ color: c.muted }}>文件内容没有文本行差异</Text> : null}
      {!!patch?.text && (
        <ScrollView horizontal contentContainerStyle={{ flexGrow: 1 }}>
          <Text selectable style={{ fontFamily: mono, fontSize: 12, lineHeight: 18 }}>
            {patch.text.match(/[^\n]*\n|[^\n]+$/g)?.map((line, index) => (
              <Text key={index} style={{ color: line.startsWith('+') ? c.success : line.startsWith('-') ? c.danger : c.text }}>{line}</Text>
            ))}
          </Text>
        </ScrollView>
      )}
      {patch?.truncated ? <Text style={{ color: c.warning }}>补丁超过显示上限，已截断</Text> : null}
    </ScrollView>
  )
}

function ArtifactPreview({ connection, file, query }: {
  connection: ResultConnection
  file: ResultAsset
  query: ReadTurnResult
}) {
  const { c } = useTheme()
  const [load, setLoad] = useState<LoadState<ResultContent>>({ looking: true })
  const [retry, setRetry] = useState(0)
  const [exportState, setExportState] = useState({ busy: false, error: '' })
  const exportRequest = useRef<AbortController | null>(null)
  useEffect(() => () => exportRequest.current?.abort(), [])
  useEffect(() => {
    const read = new AbortController()
    void query({ asset_id: file.id }, read.signal).then(result => {
      if (read.signal.aborted) return
      if (!result.content) throw new Error('没有读取到文件内容')
      setLoad({ value: result.content })
    }).catch(error => {
      if (!read.signal.aborted) setLoad({ error: errorMessage(error) })
    })
    return () => read.abort()
  }, [query, file.id, retry, connection.online])

  async function download() {
    if (exportRequest.current) return
    const controller = new AbortController()
    exportRequest.current = controller
    setExportState({ busy: true, error: '' })
    try {
      // Ask the gateway again so revoking a file invalidates an open preview's save button.
      const result = await query({ asset_id: file.id }, controller.signal)
      if (!result.content) throw new Error('没有读取到文件内容')
      await exportResultFile(connection.scope, result.content, controller.signal)
      if (!controller.signal.aborted) setExportState({ busy: false, error: '' })
    } catch (error) {
      if (controller.signal.aborted) return
      if (error instanceof ApiError && [401, 403, 404, 410].includes(error.status)) setLoad({ error: errorMessage(error) })
      setExportState({ busy: false, error: errorMessage(error) })
    } finally {
      exportRequest.current = null
    }
  }
  const value = load.value
  const mime = value?.mime.split(';')[0].trim().toLowerCase() ?? ''
  const text = useMemo(() => {
    if (!value || (!mime.startsWith('text/') && mime !== 'application/json')) return undefined
    try {
      return new TextDecoder('utf-8', { fatal: true }).decode(Uint8Array.from(atob(value.data), byte => byte.charCodeAt(0)))
    } catch { return undefined }
  }, [mime, value])
  return (
    <View style={{ flex: 1 }}>
      {load.looking ? <ActivityIndicator color={c.muted} style={{ marginTop: 22 }} /> : null}
      {load.error ? <LoadError message={load.error} retry={() => setRetry(value => value + 1)} /> : null}
      {value ? <>
        <View style={[styles.downloadBar, { borderColor: c.border }]}>
          <Text style={{ color: c.muted, flex: 1 }}>{bytesLabel(file.size)}</Text>
          <Pressable accessibilityRole="button" disabled={exportState.busy} onPress={() => void download()} style={styles.button}>
            {exportState.busy ? <ActivityIndicator size="small" color={c.accent} /> : <ArrowDown size={16} color={c.accent} />}
            <Text style={{ color: c.accent }}>保存文件</Text>
          </Pressable>
        </View>
        {!!exportState.error && !load.error ? <Text style={{ color: c.danger, padding: 12 }}>{exportState.error}</Text> : null}
        {imageExtension(mime) ? <Image source={{ uri: `data:${mime};base64,${value.data}` }} resizeMode="contain" style={{ flex: 1, width: '100%' }} />
          : text !== undefined && mime === 'text/html' ? <ReportPreview background={c.canvas} html={text} />
            : text !== undefined ? (
              <ScrollView contentContainerStyle={styles.body}><Text selectable style={{ color: c.text, fontFamily: mono }}>
                {text.slice(0, 128_000)}{text.length > 128_000 ? '\n… 预览已截断' : ''}
              </Text></ScrollView>
            ) : <Text style={{ color: c.muted, padding: 14 }}>该文件可以下载保存。</Text>}
      </> : null}
    </View>
  )
}

function bytesLabel(size?: number) {
  if (size === undefined) return ''
  if (size >= 1024 * 1024) return `${(size / (1024 * 1024)).toFixed(1)} MiB`
  return size >= 1024 ? `${(size / 1024).toFixed(1)} KiB` : `${size} B`
}

function PreviewModal({ title, back, close, children }: {
  title: string
  back?: boolean
  close: () => void
  children: React.ReactNode
}) {
  const { c } = useTheme()
  return (
    <Modal visible animationType="slide" onRequestClose={close}>
      <SafeAreaView style={{ flex: 1, backgroundColor: c.canvas }}>
        <View style={[styles.header, { borderColor: c.border }]}>
          <Pressable onPress={close} accessibilityRole="button" accessibilityLabel={back ? '返回' : '关闭'}
            hitSlop={8} style={{ padding: 6 }}>
            {back ? <ChevronLeft size={20} color={c.text} /> : <X size={19} color={c.text} />}
          </Pressable>
          <Text accessibilityRole="header" numberOfLines={1} style={{ color: c.text, flex: 1, fontSize: 16, fontWeight: '600' }}>{title}</Text>
        </View>
        {children}
      </SafeAreaView>
    </Modal>
  )
}

function LoadError({ message, retry }: { message: string; retry: () => void }) {
  const { c } = useTheme()
  return (
    <View style={{ gap: 8, padding: 10 }}>
      <Text style={{ color: c.muted }}>{message}</Text>
      <Pressable accessibilityRole="button" onPress={retry}><Text style={{ color: c.accent, fontWeight: '600' }}>重试</Text></Pressable>
    </View>
  )
}

const styles = StyleSheet.create({
  entry: { minHeight: 44, borderRadius: 10, borderWidth: StyleSheet.hairlineWidth, flexDirection: 'row', alignItems: 'center', gap: 8, paddingHorizontal: 10, paddingVertical: 8 },
  header: { flexDirection: 'row', alignItems: 'center', gap: 8, paddingHorizontal: 10, minHeight: 49, borderBottomWidth: StyleSheet.hairlineWidth },
  body: { padding: 14, gap: 11, paddingBottom: 25 },
  card: { borderWidth: StyleSheet.hairlineWidth, borderRadius: 10, padding: 3 },
  label: { fontWeight: '600', marginTop: 7 },
  pictures: { flexDirection: 'row', gap: 8, flexWrap: 'wrap' },
  downloadBar: { flexDirection: 'row', gap: 10, alignItems: 'center', borderBottomWidth: StyleSheet.hairlineWidth, paddingHorizontal: 14, paddingVertical: 8 },
  button: { flexDirection: 'row', alignItems: 'center', gap: 6, padding: 6 },
})
