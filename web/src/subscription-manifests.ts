import { api, type RequestRef } from './api'
import { isJob, isObject, isOperation, type Job, type JobStatus, type Operation } from './models'

export interface ManifestJob {
  id: string
  digest: string
  status: JobStatus
  request_id: string
  version: string
  code: string
  message: string
  progress: { phase: string } | null
  cancel_requested: boolean
}

export interface Manifest {
  path: string
  digest: string
  runtime: string
  issue: string
  packages: string[]
  installed: boolean
  changed: boolean
  job: ManifestJob | null
}
export interface ManifestPage { items: Manifest[]; environment: string }

function jobInfo(item: unknown): item is ManifestJob {
  return isObject(item) && typeof item.id === 'string' && /^job_[a-f0-9]{32}$/.test(item.id)
    && typeof item.request_id === 'string' && (!item.request_id || /^[a-f0-9]{32}$/.test(item.request_id))
    && typeof item.version === 'string' && typeof item.status === 'string' && typeof item.digest === 'string'
    && typeof item.code === 'string' && typeof item.message === 'string' && typeof item.cancel_requested === 'boolean'
    && (item.progress === null || isObject(item.progress) && typeof item.progress.phase === 'string')
}

function manifest(item: unknown): item is Manifest {
  return isObject(item) && typeof item.path === 'string' && typeof item.digest === 'string'
    && typeof item.runtime === 'string' && typeof item.issue === 'string' && typeof item.changed === 'boolean'
    && typeof item.installed === 'boolean' && Array.isArray(item.packages) && item.packages.every(p => typeof p === 'string')
    && (item.job === null || jobInfo(item.job))
}

export function listManifests(id: string, signal?: AbortSignal) {
  return api.request(`subscriptions/${id}/manifests`, (value, status): value is ManifestPage => status === 200
    && isObject(value) && typeof value.environment === 'string' && Array.isArray(value.items) && value.items.every(manifest), { signal })
}

export function installManifest(id: string, item: Manifest, environment: string, reference: RequestRef) {
  return api.request(`subscriptions/${id}/manifests/install`, (value, status): value is { operation: Operation; job: Job } =>
    status === 202 && isObject(value) && isOperation(value.operation) && value.operation.kind === 'subscriptions.install'
      && value.operation.request_id === reference.request_id && isJob(value.job) && value.job.kind === value.operation.kind
      && value.job.operation_id === value.operation.id && value.job.resource_type === 'subscription' && value.job.resource_id === id,
  { method: 'POST', body: { path: item.path, digest: item.digest, environment, confirmed: true }, reference })
}

export function cancelManifest(job: ManifestJob, reference: RequestRef) {
  return api.request(`jobs/${job.id}/cancel`, (value, status): value is Operation => status === 202 && isOperation(value)
    && value.request_id === reference.request_id && value.kind === 'jobs.cancel' && value.resource_id === job.id,
  { method: 'POST', reference, body: { expected_version: job.version } })
}
