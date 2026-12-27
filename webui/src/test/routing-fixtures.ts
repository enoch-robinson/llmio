import type { Model, ModelWithProvider, Provider } from "@/lib/api"
import type { ChatgptStatus } from "@/routes/providers/chatgpt-api"

export function model(over: Partial<Model> = {}): Model {
  return {
    ID: 1,
    Name: "gpt-test",
    Remark: "",
    MaxRetry: 10,
    TimeOut: 60,
    Strategy: "lottery",
    Breaker: false,
    ...over,
  }
}

export function provider(over: Partial<Provider> = {}): Provider {
  return {
    ID: 11,
    Name: "prov-a",
    Type: "openai",
    Config: "{}",
    Console: "",
    Proxy: "",
    ErrorMatcher: "",
    ...over,
  }
}

export function association(over: Partial<ModelWithProvider> = {}): ModelWithProvider {
  return {
    ID: 101,
    ModelID: 1,
    ProviderModel: "gpt-4o",
    ProviderID: 11,
    ToolCall: true,
    StructuredOutput: false,
    Image: false,
    WithHeader: false,
    CustomerHeaders: {},
    ExtraBody: null,
    Status: true,
    Weight: 5,
    InputPrice: 0,
    CacheReadPrice: 0,
    OutputPrice: 0,
    Currency: "CNY",
    Peak: null,
    ...over,
  }
}

export function chatgptStatus(over: Partial<ChatgptStatus> = {}): ChatgptStatus {
  return {
    enabled: true,
    connected: false,
    pairing: false,
    pairing_started: false,
    syncing: false,
    provider_id: 0,
    email: "",
    authorized_at: "",
    expires_at: "",
    last_refresh: "",
    status: "disconnected",
    models: [],
    events: [],
    retry_at: "",
    ...over,
  }
}
