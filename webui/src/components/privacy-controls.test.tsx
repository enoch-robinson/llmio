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

  it('explains personal limits once in the menu and follows the selected detectors after closing', async () => {
    const user = userEvent.setup()
    const props = { change: vi.fn(), domains: new Map<string, string>() }
    const { rerender } = render(<PolicyControls policy={policy} {...props} />)
    const preset = screen.getByRole('combobox', { name: 'preset' })
    expect(preset.compareDocumentPosition(screen.getByText('sendTo')) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    await user.click(preset)
    expect(screen.getByText('personalScope')).toBeVisible()
    expect(screen.getAllByRole('option').map(option => option.textContent)).toEqual(Object.keys(presets))
    await user.click(screen.getByRole('option', { name: 'strict' }))
    expect(props.change).toHaveBeenCalledWith(presets.strict)
    for (const plan of [presets.strict, presets.standard, { ...presets.standard, secrets: false }, presets.developer]) {
      rerender(<PolicyControls policy={{ ...policy, ...plan }} {...props} />)
      expect(screen.queryAllByText('personalScope')).toHaveLength(plan.personal ? 1 : 0)
      expect(screen.getByRole('switch', { name: 'no_restore' })).toHaveAttribute('aria-checked', String(!plan.no_restore))
    }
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
      actions: { TOKEN: { action: 'warn' }, CUSTOM: { action: 'block' } } }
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

const originalAnimate = Object.getOwnPropertyDescriptor(Element.prototype, 'animate')

function renderRefresh(loading: boolean, reducedMotion = false) {
  vi.useFakeTimers()
  const animationState = () => ({ currentTime: 0, onfinish: null as (() => void) | null, cancel: vi.fn() })
  const animate = vi.fn<(frames: Keyframe[], options: KeyframeAnimationOptions) => ReturnType<typeof animationState>>(animationState)
  Object.defineProperty(Element.prototype, 'animate', { configurable: true, value: animate })
  vi.stubGlobal('matchMedia', (query: string) => ({ matches: reducedMotion && query.includes('prefers-reduced-motion: reduce') }))
  const props = { label: '重新加载', loadingLabel: '正在重新加载…', successLabel: '已重新加载', errorLabel: 'Reload failed', onClick: vi.fn() }
  const { rerender } = render(<RefreshButton {...props} loading={loading} />)
  const update = (state: 'loading' | 'success' | 'error') => rerender(
    <RefreshButton {...props} loading={state === 'loading'} result={state === 'loading' ? 'idle' : state} />,
  )
  const button = screen.getByRole('button', { name: props.label })
  const animation = (index: number) => animate.mock.results[index].value
  function expectIdleAfter(ms: number) {
    act(() => { vi.advanceTimersByTime(ms) })
    expect(button).toHaveAttribute('data-refresh-state', 'idle')
  }
  return { animate, animation, button, update, expectIdleAfter }
}

describe('RefreshButton', () => {
  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
    if (originalAnimate) Object.defineProperty(Element.prototype, 'animate', originalAnimate)
    else Reflect.deleteProperty(Element.prototype, 'animate')
  })

  it('uses square icon sizing (size-9) to match default h-9 buttons', () => {
    render(<RefreshButton loading={false} label="重新加载" onClick={() => {}} />)
    const btn = screen.getByRole('button', { name: '重新加载' })
    expect(btn).toHaveClass('size-9')
    expect(btn).toHaveAttribute('data-refresh-state', 'idle')
    expect(btn).not.toBeDisabled()
  })

  it('spins linearly while loading, settles the turn with ease-out, shows success and allows immediate re-click', () => {
    const { button, animate, animation, update, expectIdleAfter } = renderRefresh(false)
    update('loading')
    expect(button).toBeDisabled()
    expect(button).toHaveAttribute('aria-busy', 'true')
    expect(button).toHaveAttribute('data-refresh-state', 'loading')
    expect(animate).toHaveBeenCalledTimes(1)
    expect(animate.mock.calls[0][1]).toMatchObject({ iterations: Infinity, easing: 'linear' })
    animation(0).currentTime = 160
    update('success')
    expect(button).not.toBeDisabled()
    expect(animation(0).cancel).toHaveBeenCalledTimes(1)
    expect(animate).toHaveBeenCalledTimes(2)
    expect(animate.mock.calls[1][0]).toEqual([
      { transform: 'rotate(90deg)' },
      { transform: 'rotate(360deg)' },
    ])
    act(() => animation(1).onfinish?.())
    expect(button).toHaveAttribute('data-refresh-state', 'success')
    expect(button).not.toBeDisabled()
    expectIdleAfter(1250)
  })

  it('cancels pending settle cleanly when interrupted by a new refresh and shows error state on failure', () => {
    const { button, animation, update, expectIdleAfter } = renderRefresh(true)
    animation(0).currentTime = 100
    update('success')
    const settle = animation(1)
    update('loading')
    expect(settle.cancel).toHaveBeenCalledTimes(1)
    act(() => settle.onfinish?.())
    expect(button).toHaveAttribute('data-refresh-state', 'loading')
    animation(2).currentTime = 320
    update('error')
    act(() => animation(3).onfinish?.())
    expect(button).toHaveAttribute('data-refresh-state', 'error')
    expectIdleAfter(1550)
  })

  it('skips rotation when prefers-reduced-motion is enabled while preserving state feedback', () => {
    const { button, animate, update, expectIdleAfter } = renderRefresh(true, true)
    expect(animate).not.toHaveBeenCalled()
    expect(button).toHaveAttribute('data-refresh-state', 'loading')
    update('success')
    expect(animate).not.toHaveBeenCalled()
    expect(button).toHaveAttribute('data-refresh-state', 'success')
    expectIdleAfter(1250)
  })
})
