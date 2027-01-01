from urllib.parse import parse_qs, urlsplit


ORIGIN = "https://llmio.test"
AUTHORIZED_AT = "2026-09-01T00:00:00Z"
REVISION = "smoke-revision"
MODEL = "smoke-chat"
UPSTREAM = "smoke-upstream"
PROVIDER = {
    "ID": 11, "Name": "Smoke ChatGPT", "Type": "chatgpt-oauth", "Config": "{}",
    "Console": "", "Proxy": "", "ErrorMatcher": "",
}
ASSOCIATION = {
    "ID": 101, "ModelID": 1, "ProviderID": 11, "ProviderModel": UPSTREAM,
    "Status": True, "Weight": 1, "CacheSessionPolicy": "passthrough", "TierPolicy": "client",
    "ToolCall": True, "StructuredOutput": False, "Image": False, "WithHeader": False,
    "CustomerHeaders": None, "ExtraBody": None, "Peak": None, "Currency": "USD",
    "InputPrice": 0, "CacheReadPrice": 0, "OutputPrice": 0,
}
LOG = {
    "ID": 42, "CreatedAt": "2026-09-30T10:00:00+08:00", "Name": MODEL,
    "TraceID": "smoke-trace", "AuthKeyID": 7, "key_name": "Smoke client",
    "ProviderName": PROVIDER["Name"], "ProviderModel": UPSTREAM, "Status": "success",
    "Style": "openai-res", "upstream_style": PROVIDER["Type"], "UserAgent": "smoke",
    "Error": "", "Retry": 0, "ChatIO": False, "Size": 512, "ProxyTime": 1000000000,
    "FirstChunkTime": 200000000, "ChunkTime": 800000000, "Tps": 50,
    "input_price": 0, "cache_read_price": 0, "output_price": 0, "currency": "USD",
    "prompt_tokens": 1024, "completion_tokens": 40, "total_tokens": 1064,
    "prompt_tokens_details": {
        "cached_tokens": 512, "stream_terminal": "completed",
        "cache_diagnostic": {
            "session_policy": "affinity", "key_present": True, "upstream_key_present": True,
            "key_changed": False, "session_header_applied": True, "cache_mode": "implicit",
            "explicit_breakpoints": 0,
        },
    },
}
GET = {
    "/api/version": "dev",
    "/api/providers": [PROVIDER],
    "/api/providers/template": [{"type": "openai", "template": "{}"}],
    "/api/providers/models/11": [{"id": UPSTREAM, "object": "model", "created": 0, "owned_by": "smoke"}],
    "/api/chatgpt": {
        "enabled": True, "connected": True, "status": "connected", "provider_id": 11,
        "pairing": False, "pairing_started": False, "syncing": False, "events": [],
        "email": "smoke@example.test", "authorized_at": AUTHORIZED_AT,
        "expires_at": "", "last_refresh": "", "retry_at": "",
        "models": [{"id": UPSTREAM, "name": "Smoke upstream"}],
    },
    "/api/chatgpt/fast/stats": {
        "requests": 0, "fast_requests": 0, "verified": 0, "downgraded": 0,
        "fast_tokens": 0, "fast_first_ms": 0, "standard_first_ms": 0,
        "fast_tps": 0, "standard_tps": 0,
    },
    "/api/chatgpt/session-affinity": {"count": 2, "revision": REVISION},
    "/api/models/select": [{
        "ID": 1, "Name": MODEL, "Remark": "", "MaxRetry": 1, "TimeOut": 60,
        "Strategy": "lottery", "association_count": 1,
    }],
    "/api/model-providers": [ASSOCIATION],
    "/api/model-providers/status": {"101": [True]},
    "/api/config/model_autofill_policy": {"value": '{"enabled":false}'},
    "/api/auth-keys/list": [{"id": 7, "name": "Smoke client"}],
    "/api/models/quickstart/7": {
        "openai-completions": [MODEL], "openai-responses": [MODEL], "openai-decisions": [],
        "anthropic-messages": [], "google-generative": [],
    },
    "/api/provider-models": [UPSTREAM],
    "/api/logs": {"data": [LOG], "total": 1, "page": 1, "page_size": 20, "pages": 1},
}


class OfflineRoutes:
    def __init__(self, dist, page, errors):
        self.dist = dist
        self.entry = "/" + page
        self.errors = errors
        self.confirming = False
        self.confirmed = False

    def handle(self, route):
        request = route.request
        url = urlsplit(request.url)
        path = url.path
        try:
            if not request.url.startswith(ORIGIN + "/"):
                raise ValueError("禁止外部请求")
            if request.method == "GET":
                if path == self.entry and request.is_navigation_request():
                    return route.fulfill(path=self.dist / "index.html")
                if path.startswith("/assets/"):
                    asset = (self.dist / path[1:]).resolve()
                    if asset.is_relative_to(self.dist / "assets") and asset.is_file():
                        return route.fulfill(path=asset)
                    raise ValueError("缺少静态资源或路径越界")
                if path in GET:
                    if path.startswith("/api/model-providers") and parse_qs(url.query).get("model_id") != ["1"]:
                        raise ValueError("关联请求缺少 model_id=1")
                    return route.fulfill(json={"code": 200, "data": GET[path]})
            if request.method == "POST" and path == "/api/chatgpt/session-affinity":
                expected = {"authorized_at": AUTHORIZED_AT, "revision": REVISION, "confirm": True}
                body = request.post_data_json
                if not self.confirming or self.confirmed or body != expected or body["confirm"] is not True:
                    raise ValueError("未确认、重复提交或批量确认参数不匹配")
                self.confirmed = True
                return route.fulfill(json={"code": 200, "data": {"updated": 2}})
            raise ValueError("未声明的请求")
        except Exception as error:
            self.errors.append(f"{request.method} {url.hostname}{path}: {error}")
            route.abort("blockedbyclient")

    def block_socket(self, socket):
        self.errors.append(f"禁止 WebSocket: {urlsplit(socket.url).hostname}")
        socket.close()
