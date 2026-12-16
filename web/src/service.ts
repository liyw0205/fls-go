import { api, newRequestRef, type RequestRef } from './api'
import { isObject, isOperation, type Operation } from './models'

export interface ServiceControlState {
  available: boolean
  mode: string
  instance_id: string
}

const isServiceControlState = (value: unknown): value is ServiceControlState =>
  isObject(value) && Object.keys(value).length === 3 && typeof value.available === 'boolean'
  && typeof value.mode === 'string' && (value.mode === '' || /^[a-z][a-z0-9_.-]{0,63}$/.test(value.mode))
  && typeof value.instance_id === 'string' && /^[0-9a-f]{32}$/.test(value.instance_id)

export function readServiceControl(signal?: AbortSignal): Promise<ServiceControlState> {
  return api.request('service/control', (value, status): value is ServiceControlState => status === 200 && isServiceControlState(value), { signal })
}

export function controlService(action: 'stop' | 'restart', instanceID: string, reference: RequestRef = newRequestRef()): Promise<Operation> {
  return api.request('service/control', (value, status): value is Operation => status === 202 && isOperation(value)
    && value.request_id === reference.request_id && value.kind === 'service.control' && value.resource_type === 'service'
    && value.resource_id === 'local' && value.state === 'accepted', { method: 'POST', reference, body: { action, instance_id: instanceID } })
}
