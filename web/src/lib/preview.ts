import { pathURL } from '../api/client'
import type { Entry } from '../api/models'

export type PreviewKind = 'image' | 'video' | 'audio' | 'text' | 'other'
export type PreviewFilter = 'all' | PreviewKind

// Mirrors previewMediaType's allowlist on the server: only these extensions are
// served with inline disposition (plus nosniff and a sandbox CSP).
const extensionKinds: Record<string, PreviewKind> = {
  jpg: 'image',
  jpeg: 'image',
  png: 'image',
  gif: 'image',
  webp: 'image',
  bmp: 'image',
  avif: 'image',
  ico: 'image',
  mp4: 'video',
  m4v: 'video',
  mov: 'video',
  webm: 'video',
  ogv: 'video',
  mkv: 'video',
  mp3: 'audio',
  m4a: 'audio',
  aac: 'audio',
  flac: 'audio',
  ogg: 'audio',
  opus: 'audio',
  wav: 'audio',
  txt: 'text',
  md: 'text',
  json: 'text',
  log: 'text',
  csv: 'text',
}

export const MAX_TEXT_PREVIEW_BYTES = 512 * 1024

export function fileExtension(name: string): string {
  const dot = name.lastIndexOf('.')
  return dot > 0 ? name.slice(dot + 1).toLowerCase() : ''
}

export function previewKind(entry: Pick<Entry, 'isDir' | 'name'>): PreviewKind {
  if (entry.isDir) return 'other'
  return extensionKinds[fileExtension(entry.name)] ?? 'other'
}

export function isPreviewable(entry: Pick<Entry, 'isDir' | 'name'>): boolean {
  return !entry.isDir && previewKind(entry) !== 'other'
}

// Avoid loading huge originals into grid thumbnails; videos stay poster-only
// in grids so browsing folders never opens carrier streams by itself.
export function canThumbnail(entry: Entry): boolean {
  return !entry.isDir && previewKind(entry) === 'image' && entry.size > 0 && entry.size <= 25 * 1024 * 1024
}

export function previewURL(entry: Pick<Entry, 'path'>): string {
  return pathURL('/api/file', entry.path) + '&inline=1'
}

export function downloadURL(entry: Pick<Entry, 'path'>): string {
  return pathURL('/api/file', entry.path)
}

export function splitFileName(name: string): { stem: string; ext: string } {
  const dot = name.lastIndexOf('.')
  if (dot <= 0 || dot === name.length - 1) return { stem: name, ext: '' }
  return { stem: name.slice(0, dot), ext: name.slice(dot) }
}

export function webdavURL(path: string): string {
  return location.origin + '/dav' + (path === '/' ? '' : path)
}

export function downloadEntry(entry: Entry): void {
  const a = document.createElement('a')
  a.href = downloadURL(entry)
  a.download = entry.name
  a.rel = 'noopener'
  document.body.appendChild(a)
  a.click()
  a.remove()
}
