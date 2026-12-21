import { uuid } from 'expo'
import { File as LocalFile } from 'expo-file-system'
import {
  launchImageLibraryAsync, UIImagePickerPreferredAssetRepresentationMode,
  type ImagePickerAsset,
} from 'expo-image-picker'

import { api } from './api'
import { base64Size, imageMime, maxDraftImageBytes, maxDraftImages } from './results'

export type DraftImage = Pick<ImagePickerAsset, 'uri' | 'file' | 'fileName' | 'fileSize'> & {
  width?: number
  height?: number
}

export async function pickImages(remaining: number): Promise<DraftImage[]> {
  if (remaining < 1) return []
  const result = await launchImageLibraryAsync({
    mediaTypes: ['images'],
    allowsMultipleSelection: true,
    orderedSelection: true,
    selectionLimit: remaining,
    preferredAssetRepresentationMode: UIImagePickerPreferredAssetRepresentationMode.Compatible,
  })
  if (result.canceled) return []
  const assets = result.assets.slice(0, remaining)
  if (assets.some(asset => (asset.fileSize ?? asset.file?.size ?? 0) > maxDraftImageBytes)) {
    throw new Error('单张图片大小不能超过 8 MiB')
  }
  return assets
}

async function imageBase64(image: DraftImage): Promise<string> {
  if (!image.file) {
    const file = new LocalFile(image.uri)
    if ((file.size ?? 0) > maxDraftImageBytes) throw new Error('单张图片大小不能超过 8 MiB')
    return file.base64()
  }
  const buffer = new Uint8Array(await image.file.arrayBuffer())
  const chunks = []
  for (let offset = 0; offset < buffer.length; offset += 8192) {
    chunks.push(String.fromCharCode(...buffer.subarray(offset, offset + 8192)))
  }
  return btoa(chunks.join(''))
}

export interface ImageSend {
  key: string
  id: string
  uploaded: string[]
  sendOptions?: { queue: boolean; model?: string; effort?: string }
}

export function imageSend(previous: ImageSend | null, fields: unknown[], images: DraftImage[]): ImageSend {
  const key = JSON.stringify([...fields, images.map(image => image.uri)])
  return previous?.key === key ? previous : { key, id: uuid.v4(), uploaded: [] }
}

// Keep earlier successful uploads when a later one fails. Upload order also
// determines attachment order in the formal user message.
export async function uploadImages(
  gateway: string, token: string, machine: string, images: DraftImage[], attempt: ImageSend,
): Promise<string[]> {
  if (images.length > maxDraftImages) throw new Error('一条消息最多附带 8 张图片')
  for (const image of images.slice(attempt.uploaded.length)) {
    if ((image.fileSize ?? image.file?.size ?? 0) > maxDraftImageBytes) throw new Error('单张图片大小不能超过 8 MiB')
    const data = await imageBase64(image)
    if (base64Size(data) > maxDraftImageBytes) throw new Error('单张图片大小不能超过 8 MiB')
    const mime = imageMime(data)
    if (!mime) throw new Error('请选择 PNG、JPEG、GIF、WebP 或 BMP 图片')
    const { id } = await api.uploadImage(gateway, token, machine, mime, data)
    attempt.uploaded.push(id)
  }
  return attempt.uploaded
}
