import { act, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { RefreshButton } from './privacy-controls'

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