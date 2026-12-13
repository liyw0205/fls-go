import { watch } from 'vue'
import type { Pinia } from 'pinia'
import type { Router, RouteLocationNormalized } from 'vue-router'
import { ApiError, newRequestRef, type RequestRef } from './api'
import { notificationPages, submitPageOpen, type NotificationPage } from './notifications'
import { listReferences, saveReference, updateReference } from './references'
import { useSessionStore } from './session'

const unresolved = new Set(['pending', 'prepared', 'accepted', 'queued', 'running', 'unknown', 'not_found'])

export function installPageNotifications(router: Router, pinia: Pinia): () => void {
  const session = useSessionStore(pinia)
  const active = new Set<AbortController>()
  let generation = 0
  const stop = watch(() => [session.instanceId, session.session], () => {
    generation++
    for (const controller of active) controller.abort()
    active.clear()
  }, { flush: 'sync' })

  async function opened(to: RouteLocationNormalized): Promise<void> {
    if (!to.meta.requiresAuth || !session.authenticated || !session.instanceId || !session.session || typeof to.name !== 'string' || !Object.hasOwn(notificationPages, to.name)) return
    const instance = session.instanceId, subject = session.session.subject, epoch = generation
    const page = to.name as NotificationPage, target = `notifications.page_open.${page}`
    const controller = new AbortController()
    let reference: RequestRef
    try {
      // An unresolved original request is evidence to inspect, not permission to resend.
      if (listReferences(instance, subject).some(ref => ref.target === target && (!ref.status || unresolved.has(ref.status)))) return
      reference = newRequestRef()
      saveReference(instance, subject, { ...reference, target, status: 'pending' })
    } catch { return }
    active.add(controller)
    try {
      const receipt = await submitPageOpen(page, reference, controller.signal)
      if (epoch === generation) updateReference(instance, subject, reference.request_id, { status: receipt.state, operation_id: receipt.id })
    } catch (error) {
      if (epoch !== generation) return
      try {
        const rejected = error instanceof ApiError && error.kind !== 'unknown' && error.status !== undefined && error.status < 500
        updateReference(instance, subject, reference.request_id, { status: rejected ? 'rejected' : 'unknown' })
      } catch { /* Keep the saved original reference if storage becomes unavailable. */ }
    } finally { active.delete(controller) }
  }

  const remove = router.afterEach((to, from, failure) => {
    if (!failure && (to.path !== from.path || from.matched.length === 0)) void opened(to)
  })
  return () => { remove(); stop(); generation++; for (const controller of active) controller.abort(); active.clear() }
}
