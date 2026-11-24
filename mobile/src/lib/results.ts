export type AssetStatus = 'ready' | 'missing' | 'unavailable' | 'pending'

export type MessagePart =
  | { type: 'text'; text?: string }
  | { type: 'image'; attachment_id?: string; status?: AssetStatus; version?: string }

export interface ResultAsset {
  id: string
  name: string
  mime?: string
  version?: string
  status: AssetStatus
  size?: number
}

export interface ResultContent {
  name: string
  mime: string
  data: string
}

export interface ReviewSummary {
  version?: string
  status: 'ready' | 'pending' | 'unavailable' | 'expired' | 'failed' | 'empty'
  scope?: 'turn' | 'workspace'
  reason?: string
  file_count?: number
  added?: number
  deleted?: number
  partial?: boolean
}

export interface ReviewFile {
  id: string
  path: string
  old_path?: string
  status: string
  added?: number
  deleted?: number
  binary?: boolean
}

export interface ReviewPatch {
  file_id: string
  text: string
  truncated?: boolean
}

export interface TurnResult {
  review: {
    summary: ReviewSummary
    files?: ReviewFile[]
    patch?: ReviewPatch
    has_more?: boolean
    next_offset?: number
  }
  images?: ResultAsset[]
  artifacts?: ResultAsset[]
  content?: ResultContent
}

// Only offer an entry when at least one result can be opened.
export function displayableResults(result?: TurnResult) {
  const summary = result?.review.summary
  return {
    files: summary?.status === 'ready' && summary.version ? summary.file_count ?? 0 : 0,
    images: result?.images?.filter(asset => asset.status === 'ready') ?? [],
    artifacts: result?.artifacts?.filter(asset => asset.status === 'ready') ?? [],
  }
}

// A turn can advertise its entry before any result is ready, so the panel
// does not pop in only after preparation finishes.
export function resultPending(result?: TurnResult): boolean {
  if (result?.review.summary.status === 'pending') return true
  return [...(result?.images ?? []), ...(result?.artifacts ?? [])].some(asset => asset.status === 'pending')
}

export interface TurnResultUpdate {
  turn_id: string
  result: TurnResult
}

export interface ResultQuery {
  review?: { version?: string; list?: boolean; file_id?: string; offset?: number; limit?: number }
  asset_id?: string
  thumbnail?: boolean
}

export const maxDraftImages = 8
export const maxDraftImageBytes = 8 * 1024 * 1024

const imageTypes: Record<string, string> = {
  'image/png': 'png',
  'image/jpeg': 'jpg',
  'image/gif': 'gif',
  'image/webp': 'webp',
  'image/bmp': 'bmp',
}

export function imageExtension(mime: string): string | undefined {
  return imageTypes[mime]
}

export function imageMime(data: string): string | undefined {
  if (data.startsWith('iVBORw0KGgo')) return 'image/png'
  if (data.startsWith('/9j/')) return 'image/jpeg'
  if (data.startsWith('R0lGOD')) return 'image/gif'
  if (data.startsWith('Qk')) return 'image/bmp'
  if (data.length >= 16 && data.startsWith('UklGR') && atob(data.slice(0, 16)).slice(8) === 'WEBP') return 'image/webp'
  return undefined
}

export function base64Size(data: string): number {
  return Math.floor(data.length * 3 / 4) - (data.endsWith('==') ? 2 : data.endsWith('=') ? 1 : 0)
}

export function fileName(name: string): string {
  const leaf = name.split(/[\\/]/).pop() ?? ''
  const clean = leaf.replace(/[^\p{L}\p{N}.() _-]/gu, '_').trim()
  return clean && clean !== '.' && clean !== '..' ? clean.slice(-120) : '附件'
}

export function reviewStatus(summary: ReviewSummary): string {
  switch (summary.status) {
    case 'ready':
      return `${summary.file_count ?? 0} 个文件`
    case 'empty':
      return '无改动'
    case 'pending':
      return '改动正在准备'
    case 'expired':
      return '改动已过期'
    case 'failed':
      return '改动记录失败'
    case 'unavailable':
      return summary.reason === 'no_baseline' ? '历史轮次缺少 Git 快照' : '改动暂不可用'
  }
}

export function assetKind(asset: Pick<ResultAsset, 'name' | 'mime'>): string {
  const mime = (asset.mime ?? '').split(';')[0].trim().toLowerCase()
  if (mime.startsWith('image/')) return '图片'
  if (mime === 'text/html') return 'HTML'
  if (mime === 'text/markdown') return 'Markdown'
  if (mime === 'application/json') return 'JSON'
  if (mime.startsWith('text/')) return '文本'
  const ext = asset.name.split('.').pop()?.toLowerCase() ?? ''
  return ext && ext !== asset.name.toLowerCase() ? ext.toUpperCase() : '文件'
}

export function assetStatus(status?: AssetStatus): string {
  switch (status) {
    case 'ready': return '可查看'
    case 'missing': return '源图片已缺失'
    case 'unavailable': return '暂不可用'
    default: return '正在准备'
  }
}

export function matchesImagePrompt(parts: MessagePart[] | undefined, text: string, imageCount: number): boolean {
  if (!parts?.length || parts.filter(part => part.type === 'image').length !== imageCount) return false
  // The source parser may split or pad text around image placeholders.
  const prompt = parts.filter(part => part.type === 'text').map(part => part.text ?? '').join('').trim()
  return prompt === text || (!text && prompt === '请查看附带的图片。')
}
