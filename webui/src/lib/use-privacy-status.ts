import { createContext, useContext, useEffect } from 'react'
import { apiRequest } from './api'
import { useResource } from './use-resource'

type Access = 'legacy' | 'analysis' | 'disabled' | null
export const PrivacyAccess = createContext<Access>('legacy')

export function usePrivacyManagement() {
  const access = useContext(PrivacyAccess)
  return access === null ? null : access === 'legacy'
}

export function usePrivacyAnalysis() {
  const access = useContext(PrivacyAccess)
  return access === 'analysis' || access === 'legacy'
}

const status = {
  async withSignal(signal: AbortSignal): Promise<Access> {
    try {
      const { version } = await apiRequest<{ version: number }>('/privacy/status', { signal })
      return version === 0 ? 'analysis' : 'legacy'
    } catch (error) {
      if (error instanceof Error && /^API request failed: 403\b/.test(error.message)) return 'disabled'
      return 'legacy'
    }
  },
}

export function usePrivacyStatus() {
  const authenticated = !!localStorage.getItem('authToken')
  const { data, retry } = useResource(authenticated ? status : undefined, { keep: 'loading' })
  useEffect(() => {
    if (!authenticated) return
    window.addEventListener('privacy-published', retry)
    if (data === 'analysis') window.addEventListener('focus', retry)
    return () => {
      window.removeEventListener('privacy-published', retry)
      window.removeEventListener('focus', retry)
    }
  }, [authenticated, data, retry])

  return authenticated ? data ?? null : 'disabled'
}
