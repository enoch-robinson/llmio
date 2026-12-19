import { act, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { userEvent } from '@testing-library/user-event'
import { presets, type Policy } from '@/lib/privacy'
import { PolicyControls, RefreshButton } from './privacy-controls'

describe('policy disclosure', () => {
  const policy: Policy = { name: 'team', mode: 'enforce', bind: {}, ...presets.recommended }

  it('does not repeat a preset unless another detector is enabled', () => {
    const props = { change: vi.fn(), domains: new Map<string, string>() }
    const { rerender } = render(<PolicyControls policy={policy} {...props} />)
    expect(screen.queryByText(/detectionSummary/)).toBeNull()
    expect(screen.getByText('focusedHint').compareDocumentPosition(screen.getByText('adjustDetection')) &
      Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(screen.getByText('stackHint')).toBeVisible()
    rerender(<PolicyControls policy={{ ...policy, ocr: true }} {...props} />)
    expect(screen.getByText(/detectionSummary.*focused.*OCR/)).toBeVisible()
  })

  it('keeps the actual scope, credential risk and reply choice outside optional detection edits', async () => {
    const user = userEvent.setup()
    const change = vi.fn()
    const onRegister = vi.fn()
    const onAudit = vi.fn()
    render(<PolicyControls policy={{ ...policy, no_restore: true }} change={change} domains={new Map()}
      audit={{ level: 'original' }} onRegister={onRegister} onAudit={onAudit} />)
    expect(screen.getByText(/detectionSummary.*focused/)).toBeVisible()
    expect(screen.getByText('focusedHint')).toBeVisible()
    expect(screen.getByText('presetReset')).toBeVisible()
    expect(screen.getByText('originalAuditActive')).toBeVisible()
    expect(screen.queryByRole('switch', { name: 'secrets' })).toBeNull()
    await user.click(screen.getByRole('switch', { name: 'no_restore' }))
    expect(change).toHaveBeenCalledWith({ no_restore: false })
    await user.click(screen.getByRole('button', { name: 'registerDomain' }))
    await user.click(screen.getByRole('button', { name: 'auditSettings' }))
    expect(onRegister).toHaveBeenCalledOnce()
    expect(onAudit).toHaveBeenCalledOnce()
    await user.click(screen.getByRole('button', { name: 'adjustDetection' }))
    expect(screen.getByRole('switch', { name: 'secrets' })).toBeChecked()
    expect(screen.getByRole('combobox', { name: 'credentialScope' })).toHaveTextContent('focused')
  })

  it('exposes exceptions under protection, but only as future settings when off', async () => {
    const user = userEvent.setup()
    const custom: Policy = { ...policy, ...presets.strict, tool_fields: [{}], allow_unchecked: ['image'],
      field_allow: [{ id: 'x', kind: 'EMAIL', path: '/input', value: 'private-value' }],
      actions: { TOKEN: { action: 'warn' } }, rules: [{ kind: 'CUSTOM' }] }
    const props = { change: vi.fn(), domains: new Map<string, string>() }
    const { rerender } = render(<PolicyControls policy={custom} {...props} />)
    expect(screen.getByRole('button', { name: 'policyResult' })).toHaveAttribute('aria-expanded', 'false')
    for (const label of ['inactiveSettings', 'retainedTools', 'fieldExceptionsNotice', 'uncheckedWarning']) {
      expect(screen.getByText(label)).toBeVisible()
    }
    expect(screen.getByText(/TOKEN: warn/)).toBeVisible()
    expect(screen.queryByText(/private-value/)).toBeNull()
    rerender(<PolicyControls policy={{ ...custom, mode: 'off' }} {...props} />)
    expect(screen.queryByText(/TOKEN: warn|retainedTools|uncheckedWarning|restoreDenied/)).toBeNull()
    await user.click(screen.getByRole('button', { name: 'ifEnforced' }))
    expect(screen.getByText('restoreDenied')).toBeVisible()
    expect(screen.getByText('retainedTools')).toBeVisible()
    expect(screen.getByText(/reason.image/)).toBeVisible()
  })
})

type FakeAnimation = {
  currentTime: number
  onfinish: (() => void) | null
  cancel: ReturnType<typeof vi.fn>
}

function installAnimateMock(reducedMotion = false) {
  const animations: { frames: Keyframe[]; options: KeyframeAnimationOptions; anim: FakeAnimation }[] = []
  const animate = vi.fn((frames: Keyframe[], options: KeyframeAnimationOptions) => {
    const anim: FakeAnimation = {
      currentTime: 0,
      onfinish: null,
      cancel: vi.fn(),
    }
    animations.push({ frames, options, anim })
    return anim as unknown as Animation
  })
  const prevAnimate = Element.prototype.animate
  const prevMatchMedia = window.matchMedia
  Object.defineProperty(Element.prototype, 'animate', {
    configurable: true,
    writable: true,
    value: animate,
  })
  window.matchMedia = vi.fn((query: string) => ({
    matches: query.includes('prefers-reduced-motion: reduce') ? reducedMotion : false,
    media: query,
    onchange: null,
    addEventListener: () => {},
    removeEventListener: () => {},
    addListener: () => {},
    removeListener: () => {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia
  return {
    animations,
    animate,
    restore() {
      window.matchMedia = prevMatchMedia
      if (prevAnimate === undefined) {
        delete (Element.prototype as { animate?: unknown }).animate
      } else {
        Object.defineProperty(Element.prototype, 'animate', {
          configurable: true,
          writable: true,
          value: prevAnimate,
        })
      }
    },
  }
}

describe('RefreshButton', () => {
  afterEach(() => {
    vi.useRealTimers()
  })

  it('uses square icon sizing (size-9) to match default h-9 buttons', () => {
    render(<RefreshButton loading={false} label="重新加载" onClick={() => {}} />)
    const btn = screen.getByRole('button', { name: '重新加载' })
    expect(btn).toHaveClass('size-9')
    expect(btn).toHaveAttribute('data-refresh-state', 'idle')
    expect(btn).not.toBeDisabled()
  })

  it('spins linearly while loading, settles the turn with ease-out, shows success and allows immediate re-click', () => {
    vi.useFakeTimers()
    const mock = installAnimateMock()
    try {
      const onClick = vi.fn()
      const { rerender } = render(
        <RefreshButton
          loading={false}
          result="idle"
          label="重新加载"
          loadingLabel="正在重新加载…"
          successLabel="已重新加载"
          onClick={onClick}
        />,
      )
      const btn = screen.getByRole('button', { name: '重新加载' })

      rerender(
        <RefreshButton
          loading={true}
          result="idle"
          label="重新加载"
          loadingLabel="正在重新加载…"
          successLabel="已重新加载"
          onClick={onClick}
        />,
      )
      expect(btn).toBeDisabled()
      expect(btn).toHaveAttribute('aria-busy', 'true')
      expect(btn).toHaveAttribute('data-refresh-state', 'loading')
      expect(mock.animations).toHaveLength(1)
      expect(mock.animations[0].options).toMatchObject({ iterations: Infinity, easing: 'linear' })

      // Simulate request finishing mid-turn (~160ms into 640ms -> 90deg)
      mock.animations[0].anim.currentTime = 160
      rerender(
        <RefreshButton
          loading={false}
          result="success"
          label="重新加载"
          loadingLabel="正在重新加载…"
          successLabel="已重新加载"
          onClick={onClick}
        />,
      )
      // Immediately clickable again (never blocks repeat actions while settling)
      expect(btn).not.toBeDisabled()
      expect(mock.animations[0].anim.cancel).toHaveBeenCalledTimes(1)
      expect(mock.animations).toHaveLength(2)
      expect(mock.animations[1].frames).toEqual([
        { transform: 'rotate(90deg)' },
        { transform: 'rotate(360deg)' },
      ])

      // Settle completes -> enters success state, then returns to idle after hold duration
      act(() => {
        mock.animations[1].anim.onfinish?.()
      })
      expect(btn).toHaveAttribute('data-refresh-state', 'success')
      expect(btn).not.toBeDisabled()

      act(() => {
        vi.advanceTimersByTime(1250)
      })
      expect(btn).toHaveAttribute('data-refresh-state', 'idle')
    } finally {
      mock.restore()
    }
  })

  it('cancels pending settle cleanly when interrupted by a new refresh and shows error state on failure', () => {
    vi.useFakeTimers()
    const mock = installAnimateMock()
    try {
      const { rerender } = render(
        <RefreshButton loading={true} result="idle" label="Reload" errorLabel="Reload failed" onClick={() => {}} />,
      )
      mock.animations[0].anim.currentTime = 100
      rerender(
        <RefreshButton loading={false} result="success" label="Reload" errorLabel="Reload failed" onClick={() => {}} />,
      )
      const settle = mock.animations[1].anim

      // Interrupt settle with another click before settle finishes
      rerender(
        <RefreshButton loading={true} result="idle" label="Reload" errorLabel="Reload failed" onClick={() => {}} />,
      )
      expect(settle.cancel).toHaveBeenCalledTimes(1)
      // Even if a stale onfinish fires, it must be ignored
      act(() => {
        settle.onfinish?.()
      })
      const btn = screen.getByRole('button', { name: 'Reload' })
      expect(btn).toHaveAttribute('data-refresh-state', 'loading')

      // Now finish with error
      mock.animations[2].anim.currentTime = 320
      rerender(
        <RefreshButton loading={false} result="error" label="Reload" errorLabel="Reload failed" onClick={() => {}} />,
      )
      act(() => {
        mock.animations[3].anim.onfinish?.()
      })
      expect(btn).toHaveAttribute('data-refresh-state', 'error')

      act(() => {
        vi.advanceTimersByTime(1550)
      })
      expect(btn).toHaveAttribute('data-refresh-state', 'idle')
    } finally {
      mock.restore()
    }
  })

  it('skips rotation when prefers-reduced-motion is enabled while preserving state feedback', () => {
    vi.useFakeTimers()
    const mock = installAnimateMock(true)

    try {
      const { rerender } = render(
        <RefreshButton loading={true} result="idle" label="Reload" onClick={() => {}} />,
      )
      expect(mock.animate).not.toHaveBeenCalled()
      const btn = screen.getByRole('button', { name: 'Reload' })
      expect(btn).toHaveAttribute('data-refresh-state', 'loading')

      rerender(<RefreshButton loading={false} result="success" label="Reload" onClick={() => {}} />)
      expect(mock.animate).not.toHaveBeenCalled()
      expect(btn).toHaveAttribute('data-refresh-state', 'success')

      act(() => {
        vi.advanceTimersByTime(1250)
      })
      expect(btn).toHaveAttribute('data-refresh-state', 'idle')
    } finally {
      mock.restore()
    }
  })
})
