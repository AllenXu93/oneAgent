import { useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react'
import { ActivityIndicator, Animated, Modal, Pressable, ScrollView, StyleSheet, Text, View } from 'react-native'
import { ArrowDown, ChevronLeft, ChevronRight, FileDiff, FileText, Layers, Share2, X } from 'lucide-react-native'
import { SafeAreaView } from 'react-native-safe-area-context'

import { ApiError, api, errorMessage, refOf } from '@/lib/api'
import { purgeResults, readResult, readReview, saveResult, saveReview } from '@/lib/resultCache'
import { exportResultFile, retainResultImageSlot } from '@/lib/resultFiles'
import { assetKind, displayableResults, imageExtension, resolveGalleryTarget, resultImageCacheKey, resultPending, reviewImageUri, reviewStatus, validTurnID, type ResultAsset, type ResultContent, type ResultQuery, type ReviewFile, type ReviewPatch, type TurnResult } from '@/lib/results'
import { usePopupEntry } from '@/lib/popupMotion'
import { mono, useTheme } from '@/lib/theme'
import { ImageLightbox } from './ImageLightbox'
import { ReportPreview } from './ReportPreview'
import { InlinePicture, ResultMediaContext, useResultImage, type PictureTarget, type ResultConnection } from './ResultMedia'
import { MenuRow } from './Sheet'
import { ShareTurn } from './ShareTurn'
import { ZoomableImage } from './ZoomableImage'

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

export function TurnResultsEntry({ turnID, result, copyAction, stamp, canShare, shownImages }: {
  shownImages?: ReadonlySet<string>
  turnID?: string
  result?: TurnResult
  copyAction?: React.ReactNode
  stamp?: string
  canShare?: boolean
}) {
  const { c } = useTheme()
  const media = useContext(ResultMediaContext)
  const [page, setPage] = useState<'home' | 'share'>()
  const [cached, setCached] = useState<TurnResult>()
  const scope = media?.connection.scope
  const session = media && refOf(media.connection.session)
  useEffect(() => {
    if (!scope || !session || !turnID || result) return
    let active = true
    void readResult(scope, session, turnID).then(value => { if (active) setCached(value) })
    return () => { active = false }
  }, [scope, session, turnID, result])

  const summary = result ?? cached
  const { files, images, artifacts } = displayableResults(summary)
  const hints = [
    files > 0 && `${files} 个文件`,
    images.length > 0 && `${images.length} 张图片`,
    artifacts.length > 0 && `${artifacts.length} 个产物`,
  ].filter(Boolean).join(' · ')
  const detail = hints || (resultPending(summary) ? '准备中…' : '')
  const showResults = !!(media && turnID && detail)
  const share = !!(media && turnID && canShare && /^[A-Za-z0-9_-]{16,80}$/.test(turnID))
  // Older transcripts can have a published gallery without any message
  // slots. Show it with the turn, never infer a message by name or order.
  const gallery = shownImages && validTurnID(turnID)
    ? images.filter(image => !shownImages.has(image.id))
      .map(({ id, name, version }) => ({ id, name, version, turnID }))
    : []
  const showActions = !!(copyAction || share || stamp)
  return (
    <>
      {showResults && gallery.length > 0 && (
        <View style={styles.pictures}>
          {gallery.slice(0, 3).map(target =>
            <InlinePicture key={target.id} target={target} status="ready" gallery={gallery} />)}
        </View>
      )}
      {showResults && (
        <Pressable
          accessibilityRole="button"
          accessibilityLabel={`查看本轮结果，${detail}`}
          onPress={() => setPage('home')}
          style={({ pressed }) => [styles.entry, { backgroundColor: pressed ? c.pressed : c.hover, borderColor: c.border }]}
        >
          <Layers size={18} color={c.text} strokeWidth={1.7} />
          <View style={styles.entryText}>
            <Text style={[styles.entryTitle, { color: c.text }]}>本轮结果</Text>
            <Text style={[styles.entryDetail, { color: c.muted }]}>{detail}</Text>
          </View>
          <ChevronRight size={16} color={c.muted} />
        </Pressable>
      )}
      {showActions && (
        <View style={styles.actions}>
          {copyAction}
          {share && (
            <Pressable
              accessibilityRole="button"
              accessibilityLabel="分享本轮"
              onPress={() => setPage('share')}
              style={({ pressed }) => [styles.shareButton, pressed && { backgroundColor: c.pressed }]}
            >
              <Share2 size={15} color={c.muted} strokeWidth={1.8} />
              <Text style={[styles.actionLabel, { color: c.muted }]}>分享</Text>
            </Pressable>
          )}
          {stamp ? <Text style={[styles.stamp, { color: c.muted }]}>{stamp}</Text> : null}
        </View>
      )}
      {media && turnID && page && <TurnResultsScreen connection={media.connection} turnID={turnID} summary={summary} pushed={result}
        initialPage={page} onSummary={setCached} onClose={() => setPage(undefined)} />}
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

function TurnResultsScreen({ connection, turnID, summary, pushed, initialPage, onSummary, onClose }: {
  connection: ResultConnection
  turnID: string
  summary?: TurnResult
  pushed?: TurnResult
  initialPage: 'home' | 'share'
  onSummary: (value: TurnResult | undefined) => void
  onClose: () => void
}) {
  const { c } = useTheme()
  const { gateway, token, scope, session } = connection
  const key = refOf(session)
  const [load, setLoad] = useState<LoadState<TurnResult> & { readAfter?: TurnResult }>({})
  const [page, setPage] = useState<ResultPage>({ kind: initialPage })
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
  const pageValid = validPage(page, current)
  const active: ResultPage = pageValid ? page : { kind: 'home' }
  if (!pageValid && page.kind !== 'home') {
    setPage({ kind: 'home' })
  }
  const back = () => {
    if (active.kind === 'home' || (active.kind === 'share' && initialPage === 'share')) onClose()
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
  const { files, images, artifacts } = displayableResults(current)
  const normalizedTurnID = validTurnID(turnID)
  const imageSlotsKey = useMemo(
    () => images.map(image => `${image.id}\x1f${image.version ?? ''}`).join('\0'),
    [images],
  )
  const retainedThumbsRef = useRef<Map<string, () => void>>(new Map())
  useEffect(() => {
    const retained = retainedThumbsRef.current
    const desired = new Set<string>()
    if (scope && imageSlotsKey) {
      for (const entry of imageSlotsKey.split('\0')) {
        if (!entry) continue
        const sep = entry.indexOf('\x1f')
        const imageID = sep >= 0 ? entry.slice(0, sep) : entry
        const imageVersion = sep >= 0 ? entry.slice(sep + 1) : ''
        if (!imageID) continue
        const slotID = `${scope}\0${key}\0${normalizedTurnID ?? ''}\0${imageID}\0${imageVersion}`
        desired.add(slotID)
        if (!retained.has(slotID)) {
          retained.set(slotID, retainResultImageSlot(scope, key, resultImageCacheKey(imageID, true, normalizedTurnID, imageVersion || undefined)))
        }
      }
    }
    for (const [slotID, release] of [...retained.entries()]) {
      if (!desired.has(slotID)) {
        retained.delete(slotID)
        release()
      }
    }
  }, [scope, key, normalizedTurnID, imageSlotsKey])
  useEffect(() => {
    const retained = retainedThumbsRef.current
    return () => {
      for (const release of retained.values()) release()
      retained.clear()
    }
  }, [])
  const pictureGallery = useMemo<PictureTarget[]>(
    () => images.map(image => ({
      id: image.id,
      name: image.name,
      version: image.version,
      ...(normalizedTurnID ? { turnID: normalizedTurnID } : {}),
    })),
    [images, normalizedTurnID],
  )
  const resolvedPicture = active.kind === 'picture' ? resolveGalleryTarget(active.image, pictureGallery) : undefined
  if (
    active.kind === 'picture'
    && resolvedPicture
    && (resolvedPicture.target.version !== active.image.version
      || resolvedPicture.target.name !== active.image.name
      || resolvedPicture.target.turnID !== active.image.turnID)
  ) {
    setPage({ kind: 'picture', image: resolvedPicture.target })
  }

  return (
    <PreviewModal page={active.kind} title={title} close={onClose}
      back={active.kind !== 'home' && !(active.kind === 'share' && initialPage === 'share') ? back : undefined}>
      {resolvedPicture && (
        <PictureLightbox
          connection={connection}
          target={resolvedPicture.target}
          gallery={pictureGallery}
          onSelect={image => setPage({ kind: 'picture', image })}
          onBack={back}
          onClose={onClose}
        />
      )}
      {active.kind === 'home' && (
        <ScrollView contentContainerStyle={styles.body}>
          {load.error ? <LoadError message={load.offline && current ? '连接暂不可用，显示上次同步的结果' : load.error}
            retry={() => setAttempt(value => value + 1)} /> : !current && <ActivityIndicator color={c.muted} />}
          {files > 0 && status && (
            <View style={[styles.card, { borderColor: c.border }]}>
              <MenuRow label={status.scope === 'workspace' ? '轮次期间工作区差异' : '查看改动'}
                detail={reviewStatus(status) + (status.partial ? ' · 部分文件未纳入' : '') +
                  (status.added || status.deleted ? ` · +${status.added ?? 0} −${status.deleted ?? 0}` : '')}
                icon={<FileDiff size={17} color={c.muted} />}
                onPress={() => { if (status.version) setPage({ kind: 'files', version: status.version }) }} />
            </View>
          )}
          {images.length > 0 && <>
            <Text style={[styles.label, { color: c.text }]}>图片</Text>
            <View style={styles.pictures}>
              {images.map((image, index) => (
                <ResultPicture key={`${image.id}:${index}`} connection={connection} image={image} turnID={normalizedTurnID}
                  choose={picture => setPage({ kind: 'picture', image: picture })} />
              ))}
            </View>
          </>}
          {artifacts.length > 0 && <>
            <Text style={[styles.label, { color: c.text }]}>发布的文件</Text>
            <View style={[styles.card, { borderColor: c.border }]}>
              {artifacts.map(file => (
                <MenuRow key={file.id} label={file.name}
                  detail={[assetKind(file), bytesLabel(file.size)].filter(Boolean).join(' · ')}
                  icon={<FileText size={17} color={c.muted} />}
                  onPress={() => setPage({ kind: 'artifact', file })} />
              ))}
            </View>
          </>}
          {current && !files && !images.length && !artifacts.length &&
            <Text style={{ color: c.muted }}>本轮暂无可查看的结果</Text>}
          {(files > 0 || images.length > 0 || artifacts.length > 0) && (
            <View style={[styles.card, { borderColor: c.border }]}>
              <MenuRow label="分享本轮结果" detail="预览后生成限时只读链接" onPress={() => setPage({ kind: 'share' })} />
            </View>
          )}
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
      {active.kind === 'patch' && <ChangedPatch key={JSON.stringify([scope, key, turnID, active.version, active.file.id])} connection={connection} turnID={turnID} version={active.version}
        query={query} file={active.file} onBack={back} />}
      {active.kind === 'artifact' && <ArtifactPreview key={active.file.id} connection={connection} file={active.file} query={query} onBack={back} />}
    </PreviewModal>
  )
}

function validPage(page: ResultPage, result?: TurnResult): boolean {
  switch (page.kind) {
    case 'home':
    case 'share': return true
    case 'artifact': return !!result?.artifacts?.some(file => file.id === page.file.id)
    case 'picture': return !!result
    case 'files':
    case 'patch': return result?.review.summary.version === page.version
  }
}

function ResultPicture({ connection, image, turnID, choose }: {
  connection: ResultConnection
  image: ResultAsset
  turnID?: string
  choose: (image: PictureTarget) => void
}) {
  return (
    <ResultMediaContext.Provider value={{ connection, openImage: choose }}>
      <InlinePicture
        target={{
          id: image.id,
          name: image.name,
          version: image.version,
          ...(turnID ? { turnID } : {}),
        }}
        status={image.status}
      />
    </ResultMediaContext.Provider>
  )
}

export function OriginalImageModal({ connection, target, gallery, onClose }: {
  connection: ResultConnection
  target: PictureTarget
  gallery?: PictureTarget[]
  onClose: () => void
}) {
  const [picked, setPicked] = useState<{ root: PictureTarget; current: PictureTarget }>()
  const selected = picked?.root === target ? picked.current : target
  const resolved = resolveGalleryTarget(selected, gallery)
  if (resolved.target.version !== selected.version
    || resolved.target.name !== selected.name
    || resolved.target.turnID !== selected.turnID) {
    setPicked({ root: target, current: resolved.target })
  }
  return (
    <PictureLightbox
      connection={connection}
      target={resolved.target}
      gallery={gallery}
      onSelect={next => setPicked({ root: target, current: next })}
      onClose={onClose}
    />
  )
}

function PictureLightbox({ connection, target, gallery, onSelect, onBack, onClose }: {
  connection: ResultConnection
  target: PictureTarget
  gallery?: PictureTarget[]
  onSelect?: (next: PictureTarget) => void
  onBack?: () => void
  onClose: () => void
}) {
  const [retry, setRetry] = useState(0)
  const { target: activeTarget, items, index } = resolveGalleryTarget(target, gallery)
  const picture = useResultImage(connection, activeTarget, false, retry)
  return (
    <ImageLightbox
      embedded={!!onBack}
      title={activeTarget.name || '原图'}
      uri={picture.uri}
      resetKey={activeTarget.turnID ? `${activeTarget.id}:${activeTarget.turnID}:${activeTarget.version ?? ''}` : `${activeTarget.id}:${activeTarget.version ?? ''}`}
      loading={picture.loading && !picture.uri && !picture.error}
      statusText={picture.offline ? '离线图片' : undefined}
      errorText={picture.error}
      onRetry={() => setRetry(value => value + 1)}
      index={index}
      total={items.length}
      onPrev={onSelect && index > 0 ? () => onSelect(items[index - 1]) : undefined}
      onNext={onSelect && index < items.length - 1 ? () => onSelect(items[index + 1]) : undefined}
      onBack={onBack}
      onClose={onClose}
    />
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
            file.binary ? (imagePath(file.path) ? '图片' : '二进制文件') : `+${file.added ?? 0} −${file.deleted ?? 0}`].filter(Boolean).join(' · ')}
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

function imagePath(path: string) {
  return /\.(png|jpe?g|webp|gif|bmp)$/i.test(path)
}

function fileStatus(status: string): string {
  switch (status[0]?.toUpperCase()) {
    case 'A': return '新增'
    case 'D': return '删除'
    case 'R': return '重命名'
    case 'C': return '复制'
    case 'T': return '类型变更'
    case 'M': return '修改'
    default: return status
  }
}

function ChangedPatch({ connection, turnID, version, query, file, onBack }: {
  onBack: () => void
  connection: ResultConnection
  turnID: string
  version: string
  query: ReadTurnResult
  file: ReviewFile
}) {
  const { c } = useTheme()
  const { scope, online } = connection
  const session = refOf(connection.session)
  const [load, setLoad] = useState<LoadState<ReviewPatch> & { image?: string }>({ looking: true })
  const [retry, setRetry] = useState(0)
  const id = file.id
  const binary = file.binary
  useEffect(() => {
    const controller = new AbortController()
    void (async () => {
      const cached = binary ? undefined : await readReview(scope, session, turnID, version, id, 0)
      if (controller.signal.aborted) return
      setLoad({ looking: true, value: online ? undefined : cached?.patch, offline: !online && !!cached?.patch })
      try {
        const result = await query({ review: { version, file_id: id } }, controller.signal)
        if (controller.signal.aborted) return
        const { review } = result
        if (review.summary.status !== 'ready' || review.summary.version !== version || !review.patch || review.patch.file_id !== id) {
          throw new Error('补丁已更新或不可用，请返回后重试')
        }
        if (binary) {
          // Keep image bytes out of the text patch cache.
          setLoad({ value: review.patch, image: reviewImageUri(result, version, id) })
        } else {
          saveReview(scope, session, turnID, version, id, 0, review)
          setLoad({ value: review.patch })
        }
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
  if (load.image) {
    const deleted = file.status.toUpperCase().startsWith('D')
    return (
      <View style={{ flex: 1 }}>
        <Text style={{ padding: 12, color: c.muted }}>{deleted ? '删除前的图片' : '本轮结束时的图片'}</Text>
        <ZoomableImage
          uri={load.image}
          fileName={file.path}
          onSwipeDown={onBack}
          resetKey={id}
          darkSurface={false}
          keyboardEnabled
          onError={() => setLoad({ error: '无法解码这张图片' })}
        />
      </View>
    )
  }
  return (
    <ScrollView contentContainerStyle={styles.body}>
      {binary && patch ? (
        <Text style={{ color: c.muted }}>
          {patch.truncated ? '文件超过图片预览上限（4 MiB）' : imagePath(file.path)
            ? '未取得本轮图片快照，请检查来源机器的 oneAgent 版本和图片格式。'
            : '此二进制文件不支持预览'}
        </Text>
      ) : null}
      {load.looking && !patch ? <ActivityIndicator color={c.muted} /> : null}
      {load.error ? <LoadError message={load.offline ? '源机暂不可达，显示已缓存的补丁' : load.error}
        retry={() => setRetry(value => value + 1)} /> : null}
      {!binary && !patch?.text && patch ? <Text style={{ color: c.muted }}>文件内容没有文本行差异</Text> : null}
      {!binary && !!patch?.text && (
        <ScrollView horizontal contentContainerStyle={{ flexGrow: 1 }}>
          <Text selectable style={{ fontFamily: mono, fontSize: 12, lineHeight: 18 }}>
            {patch.text.match(/[^\n]*\n|[^\n]+$/g)?.map((line, index) => (
              <Text key={index} style={{ color: line.startsWith('+') ? c.success : line.startsWith('-') ? c.danger : c.text }}>{line}</Text>
            ))}
          </Text>
        </ScrollView>
      )}
      {!binary && patch?.truncated ? <Text style={{ color: c.warning }}>补丁超过显示上限，已截断</Text> : null}
    </ScrollView>
  )
}

function ArtifactPreview({ connection, file, query, onBack }: {
  onBack: () => void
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
        {imageExtension(mime) ? (
          <ZoomableImage
            uri={`data:${mime};base64,${value.data}`}
            fileName={file.name}
            onSwipeDown={onBack}
            resetKey={file.id}
            darkSurface={false}
            showControls
            keyboardEnabled
          />
        ) : text !== undefined && mime === 'text/html' ? <ReportPreview background={c.canvas} html={text} />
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

function PreviewModal({ page, title, back, close, children }: {
  page: ResultPage['kind']
  title: string
  back?: () => void
  close: () => void
  children: React.ReactNode
}) {
  const { c, reduceMotion } = useTheme()
  const motion = usePopupEntry(true, reduceMotion, 14, page)
  return (
    <Modal visible animationType={reduceMotion ? 'none' : 'fade'} onRequestClose={back ?? close}>
      <Animated.View style={[{ flex: 1 }, motion]}>
        {page === 'picture' ? children : (
          <SafeAreaView style={{ flex: 1, backgroundColor: c.canvas }}>
            <View style={[styles.header, { borderColor: c.border }]}>
              {back && <Pressable onPress={back} accessibilityRole="button" accessibilityLabel="返回" style={styles.headerAction}>
                <ChevronLeft size={19} color={c.text} />
              </Pressable>}
              <Text accessibilityRole="header" numberOfLines={1} style={{ color: c.text, flex: 1, fontSize: 16, fontWeight: '600' }}>{title}</Text>
              <Pressable onPress={close} accessibilityRole="button" accessibilityLabel="关闭" style={styles.headerAction}>
                <X size={16} color={c.text} />
                <Text style={{ color: c.text, fontWeight: '600' }}>关闭</Text>
              </Pressable>
            </View>
            {children}
          </SafeAreaView>
        )}
      </Animated.View>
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
  actions: { flexDirection: 'row', flexWrap: 'wrap', alignItems: 'center', columnGap: 4 },
  shareButton: {
    minWidth: 44, minHeight: 44, maxWidth: '100%', borderRadius: 8, flexDirection: 'row',
    alignItems: 'center', justifyContent: 'center', gap: 5, paddingHorizontal: 8, paddingVertical: 5,
  },
  actionLabel: { flexShrink: 1, fontSize: 12 },
  stamp: { flexShrink: 1, marginStart: 'auto', fontSize: 12, fontVariant: ['tabular-nums'] },
  headerAction: { minWidth: 44, minHeight: 44, flexDirection: 'row', alignItems: 'center', justifyContent: 'center', gap: 4 },
  entry: {
    minHeight: 44, borderRadius: 10, borderWidth: StyleSheet.hairlineWidth, flexDirection: 'row',
    alignItems: 'center', gap: 10, paddingHorizontal: 12, paddingVertical: 10,
  },
  entryText: { flex: 1, minWidth: 0, gap: 2 },
  entryTitle: { fontSize: 14, lineHeight: 20, fontWeight: '600' },
  entryDetail: { fontSize: 12, lineHeight: 18 },
  header: { flexDirection: 'row', alignItems: 'center', gap: 8, paddingHorizontal: 10, minHeight: 49, borderBottomWidth: StyleSheet.hairlineWidth },
  body: { padding: 14, gap: 11, paddingBottom: 25 },
  card: { borderWidth: StyleSheet.hairlineWidth, borderRadius: 10, padding: 3 },
  label: { fontWeight: '600', marginTop: 7 },
  pictures: { flexDirection: 'row', gap: 8, flexWrap: 'wrap' },
  downloadBar: { flexDirection: 'row', gap: 10, alignItems: 'center', borderBottomWidth: StyleSheet.hairlineWidth, paddingHorizontal: 14, paddingVertical: 8 },
  button: { flexDirection: 'row', alignItems: 'center', gap: 6, padding: 6 },
})
