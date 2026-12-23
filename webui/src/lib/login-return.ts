// Tab-local only: never send the original query to /login or another origin.
const storageKey = "loginReturn"

export function redirectToLogin() {
  const { pathname, search } = window.location
  if (pathname && pathname !== "/login") {
    try {
      sessionStorage.setItem(storageKey, pathname + search)
    } catch { /* The login page also works without session storage. */ }
  }
  window.location.href = "/login"
}

export function takeLoginReturn() {
  try {
    const path = sessionStorage.getItem(storageKey)
    sessionStorage.removeItem(storageKey)
    if (path && /^\/[a-z0-9/-]*(?:\?.*)?$/i.test(path) && !path.startsWith("//")) return path
  } catch { /* A blocked session store should not prevent login. */ }
  return "/"
}
