import json
import os
from pathlib import Path
import sys

from fixtures import MODEL, ORIGIN, OfflineRoutes


ROOT = Path(__file__).resolve().parents[2]
DIST = ROOT / "webui" / "dist"
OUTPUT = ROOT / ".artifacts" / "ui"
VIEWPORTS = {"desktop": (1440, 900), "narrow": (375, 812)}

SETTLED = """() => document.fonts.status === 'loaded' && !document.getAnimations().some(a =>
    a.playState === 'running' && Number.isFinite(a.effect.getComputedTiming().endTime))"""

OVERFLOW = """() => {
    const issues = [];
    const width = document.documentElement.clientWidth;
    const surfaces = 'html, body, #root, main, [role=dialog], [role=alertdialog]';
    for (const el of document.querySelectorAll(`${surfaces}, div, section, form, header, footer`)) {
        if (el.clientWidth <= 1) continue;
        const bounds = el.getBoundingClientRect();
        const style = getComputedStyle(el);
        const surface = el.matches(surfaces);
        const outside = surface && (bounds.left < -1 || bounds.right > width + 1);
        const scrollable = ['auto', 'scroll'].includes(style.overflowX);
        const localScroll = scrollable && el.querySelector(':scope > [data-slot=table-container], :scope > pre');
        const overflow = el.scrollWidth > el.clientWidth + 1 && !localScroll &&
            (surface || scrollable || ['hidden', 'clip'].includes(style.overflowX) && style.textOverflow !== 'ellipsis');
        if (outside || overflow) {
            issues.push({element: el.dataset.slot || el.id || el.tagName + '.' + [...el.classList].slice(0, 3).join('.'),
                clientWidth: el.clientWidth, scrollWidth: el.scrollWidth, left: bounds.left, right: bounds.right});
        }
    }
    return issues;
}"""


def button(scope, name):
    return scope.get_by_role("button", name=name, exact=True)


def providers(page, check, routes, expect):
    manage = button(page, "管理账号")
    check("提供商列表", manage)
    manage.click()
    enable = button(page.get_by_role("dialog"), "全部开启")
    check("ChatGPT 自动关联建议", enable)
    enable.click()
    alert = page.get_by_role("alertdialog")
    expect(alert).to_contain_text("2 条线路尚未开启自动关联会话")
    confirm = button(alert, "确认全部开启")
    check("批量确认", confirm)
    routes.confirming = True
    confirm.click()
    expect(page.get_by_text("已为 2 条线路开启自动关联会话。", exact=True)).to_be_visible()
    expect(alert).to_have_count(0)
    expect(enable).to_have_count(0)
    if not routes.confirmed:
        raise AssertionError("未收到自动关联批量确认请求")


def model_providers(page, check, routes, expect):
    associations = button(page, "已关联模型")
    check("模型列表", associations)
    associations.click()
    edit = button(page, "编辑")
    check("模型关联", edit)
    edit.click()
    dialog = page.get_by_role("dialog")
    advanced = button(dialog, "高级设置")
    expect(advanced).to_have_attribute("aria-expanded", "false")
    advanced.click()
    expect(advanced).to_have_attribute("aria-expanded", "true")
    policy = dialog.get_by_role("switch", name="自动关联会话", exact=True)
    expect(policy).to_have_attribute("aria-checked", "false")
    policy.click()
    expect(policy).to_have_attribute("aria-checked", "true")
    check("高级设置：自动关联会话", policy)


def logs(page, check, routes, expect):
    detail = button(page, "日志详情: 42")
    check("请求日志", detail)
    detail.click()
    sheet = page.get_by_role("dialog")
    more = button(sheet, "技术细节")
    expect(more).to_have_attribute("aria-expanded", "false")
    more.click()
    expect(more).to_have_attribute("aria-expanded", "true")
    check("技术细节：会话策略", sheet.get_by_text("会话策略", exact=True))


def quickstart(page, check, routes, expect):
    code = page.locator("pre code")
    expect(code).to_contain_text(f"curl {ORIGIN}/openai/v1/chat/completions")
    python = button(page, "Python")
    check("快速开始：curl", python)
    python.click()
    stream = page.get_by_role("switch")
    stream.click()
    expect(stream).to_have_attribute("aria-checked", "true")
    expect(code).to_contain_text(f'model="{MODEL}"')
    expect(code).to_contain_text("stream=True")
    check("快速开始：Python 流式示例", code)


PAGES = {"providers": providers, "model-providers": model_providers, "logs": logs, "quickstart": quickstart}


def run_case(browser, name, viewport, expect):
    width, height = VIEWPORTS[viewport]
    size = {"width": width, "height": height}
    errors = []
    result = {"page": name, "viewport": viewport, "size": size, "steps": [], "errors": errors}
    routes = OfflineRoutes(DIST, name, errors)
    context = browser.new_context(
        viewport=size, locale="zh-CN", color_scheme="light", timezone_id="Asia/Shanghai",
        offline=True, service_workers="block",
        storage_state={"cookies": [], "origins": [{"origin": ORIGIN, "localStorage": [
            {"name": "authToken", "value": "synthetic-ui-smoke"},
        ]}]},
    )
    context.set_default_timeout(5000)
    context.route("**/*", routes.handle)
    context.route_web_socket("**/*", routes.block_socket)
    context.on("weberror", lambda event: errors.append(f"JS: {event.error.stack or event.error}"))
    context.on("console", lambda msg: errors.append(f"console.error: {msg.text}") if msg.type == "error" else None)
    page = context.new_page()
    page.on("crash", lambda _: errors.append("Chromium 页面崩溃"))

    def capture(suffix):
        path = OUTPUT / f"{name}-{viewport}-{suffix}.png"
        page.screenshot(path=path, animations="disabled")
        return path.relative_to(ROOT).as_posix()

    def check(label, target):
        step = {"name": label}
        result["steps"].append(step)
        expect(target).to_be_visible()
        target.scroll_into_view_if_needed()
        page.wait_for_function(SETTLED)
        expect(target).to_be_in_viewport()
        issues = page.evaluate(OVERFLOW)
        if issues:
            errors.append(f"{label} 横向溢出: {issues}")
        step["screenshot"] = capture(len(result["steps"]))

    try:
        page.goto(f"{ORIGIN}/{name}")
        PAGES[name](page, check, routes, expect)
    except Exception as error:
        errors.append(str(error))
        try:
            result["failure_screenshot"] = capture("failure")
        except Exception as screenshot_error:
            errors.append(f"失败截图不可用: {screenshot_error}")
    finally:
        context.close()
    result["ok"] = not errors
    return result


def run(report):
    selected = os.getenv("PAGE", "")
    if selected and selected not in PAGES:
        raise ValueError(f"PAGE 仅支持空值或 {', '.join(PAGES)}")
    if not (DIST / "index.html").is_file():
        raise FileNotFoundError("缺少 webui/dist/index.html，请先构建管理台")
    from playwright.sync_api import expect, sync_playwright

    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(
            args=["--host-resolver-rules=MAP * ~NOTFOUND", "--no-proxy-server"],
            env={key: os.environ[key] for key in ("PATH", "SystemRoot", "TEMP", "TMP", "TMPDIR") if key in os.environ},
        )
        try:
            report["browser"] = f"Chromium {browser.version}"
            for name in [selected] if selected else PAGES:
                for viewport in VIEWPORTS:
                    report["cases"].append(run_case(browser, name, viewport, expect))
        finally:
            browser.close()
    report["ok"] = all(case["ok"] for case in report["cases"])


def main():
    report = {"ok": False, "cases": []}
    try:
        OUTPUT.mkdir(parents=True, exist_ok=True)
        run(report)
    except Exception as error:
        report["error"] = str(error)
    path = OUTPUT / "report.json"
    try:
        path.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    except OSError as error:
        report["ok"] = False
        report["report_error"] = str(error)
    if os.getenv("FORMAT") == "json":
        print(json.dumps(report, ensure_ascii=False))
    else:
        for case in report["cases"]:
            status = "PASS" if case["ok"] else "FAIL"
            print(f"{status} {case['page']} / {case['viewport']}")
            for error in case["errors"]:
                print(f"  {error}")
        if "error" in report:
            print(f"FAIL {report['error']}")
        print(report.get("report_error", path.relative_to(ROOT).as_posix()))
    return 0 if report["ok"] else 1


if __name__ == "__main__":
    sys.exit(main())
