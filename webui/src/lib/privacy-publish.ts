import { useLayoutEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'
import { apiRequest } from './api'
import { privacyPublishOptions, type Config, type Snapshot } from './privacy'

export function notifyPrivacyPublished() {
  window.dispatchEvent(new Event('privacy-published'))
}

export function useDrawerPublish(snapshot: Snapshot | undefined, config: Config | undefined, close: () => void, notify?: () => void) {
  const { t } = useTranslation('privacy')
  const [busy, setBusy] = useState(false)
  const [conflict, setConflict] = useState(false)
  const mounted = useRef(false)
  useLayoutEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])

  async function publish() {
    if (!snapshot || !config || busy || conflict) return
    setBusy(true)
    try {
      await apiRequest('/privacy/policies/current', privacyPublishOptions(snapshot, { config }))
      notifyPrivacyPublished()
      notify?.()
      toast.success(t('saved'))
      if (mounted.current) close()
    } catch (error) {
      if (error instanceof Error && error.message.includes('409')) setConflict(true)
      else toast.error(t('error'))
    } finally {
      setBusy(false)
    }
  }
  return { busy, setBusy, conflict, setConflict, publish }
}
