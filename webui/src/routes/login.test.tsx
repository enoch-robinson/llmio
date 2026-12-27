import { fireEvent, render, screen } from "@testing-library/react"
import { MemoryRouter, Route, Routes } from "react-router-dom"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import { deferred } from "@/test/async"
import i18n from "@/i18n"
import LoginPage from "./login"

const request = vi.fn<typeof fetch>()

beforeEach(async () => {
  await i18n.changeLanguage("en-US")
  request.mockReset()
  vi.stubGlobal("fetch", request)
  sessionStorage.clear()
  render(
    <MemoryRouter initialEntries={["/login"]}>
      <Routes>
        <Route path="/login" element={<LoginPage />} />
        <Route path="/" element={<h1>Home</h1>} />
        <Route path="/logs" element={<h1>Logs</h1>} />
      </Routes>
    </MemoryRouter>
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
  sessionStorage.clear()
})

function submit() {
  const input = screen.getByLabelText("Access Token")
  fireEvent.change(input, { target: { value: " candidate " } })
  fireEvent.click(screen.getByRole("button", { name: "Login" }))
  return input
}

it.each([["/logs?page=3", "Logs"], ["//external.invalid", "Home"], ["/\\external.invalid", "Home"]])("restores only local pages: %s", async (target, heading) => {
  sessionStorage.setItem("loginReturn", target)
  request.mockResolvedValue(Response.json({ code: 200, data: "dev" }))
  submit()
  expect(await screen.findByText(heading)).toBeInTheDocument()
  expect(sessionStorage.getItem("loginReturn")).toBeNull()
})

it("uses the dedicated admin header for pre-login verification and refuses redirects", async () => {
  request.mockResolvedValue(Response.json({ code: 200, data: "dev" }))
  submit()
  expect(await screen.findByText("Home")).toBeInTheDocument()
  const [url, init] = request.mock.calls[0]
  expect(url).toBe("/api/version")
  expect(init?.headers).toEqual({ "X-LLMIO-Admin-Token": "candidate" })
  expect(init).toMatchObject({ cache: "no-store", redirect: "error" })
  expect(init?.signal).toBeInstanceOf(AbortSignal)
})

it("keeps rejected input for correction without saving or navigating", async () => {
  request.mockResolvedValue(new Response(null, { status: 401 }))
  const input = submit()
  expect(localStorage.getItem("authToken")).toBeNull()
  expect(await screen.findByRole("alert")).toHaveTextContent(/invalid.*try again/i)
  expect(input).toHaveValue(" candidate ")
  expect(input).toBeInvalid()
  fireEvent.change(input, { target: { value: "corrected" } })
  expect(screen.queryByRole("alert")).not.toBeInTheDocument()
})

it.each([
  () => Promise.reject(new TypeError("offline")),
  async () => new Response(null, { status: 503 }),
  async () => new Response("<html>proxy</html>"),
  async () => Response.json({ code: 500 }),
])("permits retry after a verification failure (%#)", async (response) => {
  request.mockImplementation(response)
  const input = submit()
  expect(await screen.findByRole("alert")).toHaveTextContent(/connection.*try again/i)
  expect(input).toHaveValue(" candidate ")
  expect(input).not.toBeInvalid()
  expect(screen.getByRole("button")).toBeEnabled()
  expect(localStorage.getItem("authToken")).toBeNull()
})

it("shows the retry delay on 429 without overwriting an existing session", async () => {
  localStorage.setItem("authToken", "existing-session")
  request.mockResolvedValue(
    Response.json(
      { code: 429, message: "Too many failed authentication attempts, retry later" },
      { status: 429, headers: { "Retry-After": "45" } }
    )
  )
  const input = submit()
  expect(await screen.findByRole("alert")).toHaveTextContent("Too many failed attempts. Retry in 45 seconds.")
  expect(localStorage.getItem("authToken")).toBe("existing-session")
  expect(input).toHaveValue(" candidate ")
  expect(screen.getByRole("button")).toBeEnabled()
  expect(request).toHaveBeenCalledTimes(1)
})

it("shows a fallback retry message on 429 without Retry-After", async () => {
  request.mockResolvedValue(Response.json({ code: 429, message: "rate limited" }, { status: 429 }))
  submit()
  expect(await screen.findByRole("alert")).toHaveTextContent("Too many failed attempts. Retry later.")
  expect(localStorage.getItem("authToken")).toBeNull()
})

it("does not overwrite the existing session when a new candidate is rejected", async () => {
  localStorage.setItem("authToken", "existing-session")
  request.mockResolvedValue(new Response(null, { status: 401 }))
  submit()
  expect(await screen.findByRole("alert")).toHaveTextContent(/invalid.*try again/i)
  expect(localStorage.getItem("authToken")).toBe("existing-session")
})

it("waits for a single successful check before saving the verified token", async () => {
  const check = deferred<Response>()
  request.mockReturnValue(check.promise)
  const input = submit()
  expect(screen.getByRole("button")).toBeDisabled()
  fireEvent.submit(input.closest("form")!)
  expect(request).toHaveBeenCalledTimes(1)
  expect(request).toHaveBeenCalledWith("/api/version", expect.objectContaining({
    headers: { "X-LLMIO-Admin-Token": "candidate" },
    cache: "no-store",
    redirect: "error",
  }))
  expect(localStorage.getItem("authToken")).toBeNull()
  check.resolve(Response.json({ code: 200, data: "dev" }))
  expect(await screen.findByRole("heading", { name: "Home" })).toBeInTheDocument()
  expect(localStorage.getItem("authToken")).toBe("candidate")
})
