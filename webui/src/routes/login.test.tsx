import { fireEvent, render, screen } from "@testing-library/react"
import { MemoryRouter, Route, Routes } from "react-router-dom"
import { afterEach, beforeEach, expect, it, vi } from "vitest"
import i18n from "@/i18n"
import LoginPage from "./login"

const request = vi.fn<typeof fetch>()

beforeEach(async () => {
  await i18n.changeLanguage("en-US")
  vi.stubGlobal("fetch", request.mockReset())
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

afterEach(() => { vi.unstubAllGlobals() })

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

it("waits for a single successful check before saving the verified token", async () => {
  let finish!: (value: Response) => void
  request.mockReturnValue(new Promise(resolve => { finish = resolve }))
  const input = submit()
  expect(screen.getByRole("button")).toBeDisabled()
  fireEvent.submit(input.closest("form")!)
  expect(request).toHaveBeenCalledTimes(1)
  expect(request).toHaveBeenCalledWith("/api/version", expect.objectContaining({
    headers: { Authorization: "Bearer candidate" },
    cache: "no-store",
  }))
  expect(localStorage.getItem("authToken")).toBeNull()
  finish(Response.json({ code: 200, data: "dev" }))
  expect(await screen.findByRole("heading", { name: "Home" })).toBeInTheDocument()
  expect(localStorage.getItem("authToken")).toBe("candidate")
})
