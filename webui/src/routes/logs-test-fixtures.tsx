import type { ChatIO, ChatLog } from "@/lib/api"

export function log(over: Partial<ChatLog> = {}): ChatLog {
  return {
    ID: 42,
    CreatedAt: "2026-09-30T10:00:00+08:00",
    Name: "deepseek-chat",
    TraceID: "trace-1",
    ProviderModel: "deepseek-chat-v3",
    ProviderName: "scnet",
    Status: "success",
    Style: "openai",
    UserAgent: "curl/8.0",
    Error: "",
    Retry: 0,
    ProxyTime: 1_000_000_000,
    FirstChunkTime: 200_000_000,
    ChunkTime: 3_000_000_000,
    Tps: 40,
    ChatIO: true,
    Size: 2048,
    prompt_tokens: 1000,
    completion_tokens: 500,
    total_tokens: 1500,
    prompt_tokens_details: { cached_tokens: 250 },
    key_name: "dev-key",
    input_price: 0,
    cache_read_price: 0,
    output_price: 0,
    currency: "CNY",
    ...over,
  }
}

const INPUT = JSON.stringify({
  model: "deepseek-chat",
  messages: [{ role: "user", content: "你好" }],
})

export function io(over: Partial<ChatIO> = {}): ChatIO {
  return { ID: 1, CreatedAt: "", UpdatedAt: "", LogId: 1, Input: INPUT, Style: "openai", ...over }
}
