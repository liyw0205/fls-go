import { ApiError, api, type RequestRef } from './api'
import { isObject, isOperation, type Operation } from './models'

export interface VideoSource {
  id: 'missav'
  name: 'MissAV'
  url: 'https://missav.ai/'
  account_mode: 'external_only'
  favorites_mode: 'local'
  remote_sync: false
}

export interface VideoFavorite {
  id: string
  source_id: 'missav'
  url: string
  title: string
  revision: number
  created_at: string
  updated_at: string
}

export interface VideoFavoritePage {
  items: VideoFavorite[]
  page: number
  page_size: number
  total: number
}

export interface VideoFavoriteQuery {
  page: number
  pageSize: number
  q: string
}

export interface VideoFavoriteInput {
  source_id: 'missav'
  url: string
  title: string
}

const reservedSegments = new Set([
  'account', 'accounts', 'auth', 'favorite', 'favorites', 'favourite', 'favourites',
  'login', 'logout', 'register', 'search', 'signin', 'signout', 'signup', 'user', 'users',
])
const segmentPattern = /^[A-Za-z0-9_-]{1,180}$/
const datePattern = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/
const utf8Encoder = new TextEncoder()
const utf8Decoder = new TextDecoder('utf-8', { fatal: true })
const claimPattern = /^fav_[0-9a-f]{32}$/
const hasControl = (value: string) => /[\u0000-\u001f\u007f-\u009f]/u.test(value)

export function normalizeVideoURL(value: unknown): string | null {
  if (typeof value !== 'string' || value.length === 0 || value.length > 600) return null
  if (value.includes('%') || value.includes('\\') || hasControl(value)) return null
  const match = /^https:\/\/([^/?#\\]*)(\/[^?#\\]*)?$/.exec(value)
  if (!match || match[1] !== 'missav.ai') return null
  const rawPath = match[2]
  if (!rawPath || rawPath === '/') return null
  const withoutTrailingSlash = rawPath.endsWith('/') ? rawPath.slice(0, -1) : rawPath
  if (withoutTrailingSlash === '' || withoutTrailingSlash.includes('//')) return null
  const segments = withoutTrailingSlash.slice(1).split('/')
  if (segments.length < 1 || segments.length > 3) return null
  if (segments.some(segment => !segmentPattern.test(segment) || reservedSegments.has(segment.toLowerCase()))) return null
  return `https://missav.ai/${segments.join('/')}`
}

export function normalizeVideoTitle(value: unknown): string | null {
  if (typeof value !== 'string') return null
  const title = value.trim()
  const points = Array.from(title)
  if (points.length < 1 || points.length > 200 || hasControl(title)) return null
  if (utf8Decoder.decode(utf8Encoder.encode(title)) !== title) return null
  return title
}

export function validVideoFavoriteQuery(value: VideoFavoriteQuery): boolean {
  if (!Number.isInteger(value.page) || value.page < 1 || value.page > 1000000) return false
  if (!Number.isInteger(value.pageSize) || value.pageSize < 1 || value.pageSize > 100) return false
  return typeof value.q === 'string' && utf8Encoder.encode(value.q).byteLength <= 200 && !hasControl(value.q)
}

export function validVideoFavoriteId(value: unknown): value is string {
  return typeof value === 'string' && claimPattern.test(value)
}

const validDate = (value: unknown): value is string =>
  typeof value === 'string' && datePattern.test(value) && Number.isFinite(Date.parse(value))

export function isVideoSource(value: unknown): value is VideoSource {
  return isObject(value) && Object.keys(value).length === 6
    && value.id === 'missav' && value.name === 'MissAV' && value.url === 'https://missav.ai/'
    && value.account_mode === 'external_only' && value.favorites_mode === 'local' && value.remote_sync === false
}

export function isVideoFavorite(value: unknown): value is VideoFavorite {
  if (!isObject(value) || Object.keys(value).length !== 7) return false
  const url = normalizeVideoURL(value.url)
  const title = normalizeVideoTitle(value.title)
  return validVideoFavoriteId(value.id) && value.source_id === 'missav'
    && url !== null && url === value.url && title !== null && title === value.title
    && Number.isSafeInteger(value.revision) && Number(value.revision) > 0
    && validDate(value.created_at) && validDate(value.updated_at)
}

const isSourceEnvelope = (value: unknown, status: number): value is { items: [VideoSource] } =>
  status === 200 && isObject(value) && Object.keys(value).length === 1
    && Array.isArray(value.items) && value.items.length === 1 && isVideoSource(value.items[0])

const isFavoritePage = (value: unknown, status: number): value is VideoFavoritePage => {
  if (status !== 200 || !isObject(value) || Object.keys(value).length !== 4) return false
  if (!Array.isArray(value.items) || value.items.length > 100 || !value.items.every(isVideoFavorite)) return false
  if (!Number.isSafeInteger(value.page) || Number(value.page) < 1 || Number(value.page) > 1000000) return false
  if (!Number.isSafeInteger(value.page_size) || Number(value.page_size) < 1 || Number(value.page_size) > 100) return false
  if (!Number.isSafeInteger(value.total) || Number(value.total) < 0 || Number(value.total) < value.items.length) return false
  return new Set(value.items.map(item => (item as VideoFavorite).id)).size === value.items.length
}

function operationWithResult(value: unknown, status: number, expectedStatus: number, expectedKind: string, reference: RequestRef, validResult: (result: unknown) => boolean): value is Operation {
  if (status !== expectedStatus || !isOperation(value) || value.state !== 'succeeded' || value.resource_type !== 'video_favorite'
    || value.request_id !== reference.request_id || value.kind !== expectedKind || !validVideoFavoriteId(value.resource_id)
    || !validResult(value.result)) return false
  if (expectedKind === 'video_favorites.delete') return isObject(value.result) && value.result.id === value.resource_id
  return isObject(value.result) && isObject(value.result.favorite) && value.result.favorite.id === value.resource_id
}

const favoriteResult = (value: unknown) => isObject(value) && Object.keys(value).length === 1 && isVideoFavorite(value.favorite)
const deletedResult = (id: string) => (value: unknown) =>
  isObject(value) && Object.keys(value).length === 2 && value.deleted === true && value.id === id

export async function getVideoSources(signal?: AbortSignal): Promise<VideoSource> {
  const value = await api.request('video/sources', isSourceEnvelope, { signal })
  return value.items[0]
}

export async function listVideoFavorites(query: VideoFavoriteQuery, signal?: AbortSignal): Promise<VideoFavoritePage> {
  if (!validVideoFavoriteQuery(query)) throw new ApiError('invalid_request')
  const params: Record<string, string | number> = { page: query.page, page_size: query.pageSize }
  if (query.q) params.q = query.q
  const value = await api.request('video/favorites', isFavoritePage, { query: params, signal })
  if (value.page !== query.page || value.page_size !== query.pageSize) throw new ApiError('read_error')
  return value
}

export async function createVideoFavorite(input: VideoFavoriteInput, reference: RequestRef, signal?: AbortSignal): Promise<Operation> {
  const url = normalizeVideoURL(input.url)
  const title = normalizeVideoTitle(input.title)
  if (input.source_id !== 'missav' || !url || url !== input.url || !title || title !== input.title) throw new ApiError('invalid_request')
  return await api.request('video/favorites', (value, status) => operationWithResult(value, status, 201, 'video_favorites.create', reference, favoriteResult), {
    method: 'POST',
    body: { source_id: 'missav', url, title },
    reference,
    signal,
  })
}

export async function updateVideoFavorite(id: string, titleValue: string, revision: number, reference: RequestRef, signal?: AbortSignal): Promise<Operation> {
  const title = normalizeVideoTitle(titleValue)
  if (!validVideoFavoriteId(id) || !title || title !== titleValue || !Number.isSafeInteger(revision) || revision < 1) throw new ApiError('invalid_request')
  return await api.request(`video/favorites/${id}`, (value, status) => operationWithResult(value, status, 200, 'video_favorites.update', reference, favoriteResult), {
    method: 'PUT',
    body: { title, revision },
    reference,
    signal,
  })
}

export async function deleteVideoFavorite(id: string, revision: number, reference: RequestRef, signal?: AbortSignal): Promise<Operation> {
  if (!validVideoFavoriteId(id) || !Number.isSafeInteger(revision) || revision < 1) throw new ApiError('invalid_request')
  return await api.request(`video/favorites/${id}`, (value, status) => operationWithResult(value, status, 200, 'video_favorites.delete', reference, deletedResult(id)), {
    method: 'DELETE',
    body: { revision },
    reference,
    signal,
  })
}

export function favoriteFromOperation(operation: Operation): VideoFavorite {
  const result = operation.result
  if (!isObject(result) || !isVideoFavorite(result.favorite)) throw new ApiError('read_error')
  return result.favorite
}
