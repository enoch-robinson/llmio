import { useRef, useState, type FormEvent } from "react"
import { useTranslation } from "react-i18next"
import { useForm } from "react-hook-form"
import { toast } from "sonner"
import { createProvider, updateProvider, type Provider, type ProviderTemplate } from "@/lib/api"
import { withPrivacyChoice, type Scope } from "@/lib/privacy"
import { CHATGPT_OAUTH_PROVIDER_TYPE } from "./chatgpt-api"
import { initialConfig, serializeConfig, type ConfigDraft } from "./provider-form-utils"

export type ProviderEditor = {
  provider?: Provider
  templates: ProviderTemplate[]
  close: () => void
  onSaved: (privacy?: Scope) => void
}

export type ProviderFormValues = Parameters<typeof createProvider>[0]

export function useProviderForm({ provider, templates, close, onSaved }: ProviderEditor) {
  const { t } = useTranslation("providers")
  const lock = useRef(false)
  const [drafts, setDrafts] = useState(() => new Map<string, ConfigDraft>())
  const form = useForm<ProviderFormValues>({
    defaultValues: {
      name: provider?.Name ?? "",
      type: provider?.Type ?? templates[0]?.type ?? "",
      console: provider?.Console || "",
      proxy: provider?.Proxy || "",
      error_matcher: provider?.ErrorMatcher || "",
    },
  })
  const type = form.watch("type")
  const managed = type === CHATGPT_OAUTH_PROVIDER_TYPE
  const draft = drafts.get(type) ?? initialConfig(
    templates.find(item => item.type === type),
    provider?.Type === type ? provider.Config : undefined,
  )

  function requestClose() {
    if (!lock.current) close()
  }

  function changeConfig(next: ConfigDraft) {
    setDrafts(previous => new Map(previous).set(type, next))
    if (next === "") form.setError("config", { message: t("form.config_required") })
    else form.clearErrors("config")
  }

  const save = withPrivacyChoice<ProviderFormValues>(async (values, configure) => {
    const payload = { ...values, config: serializeConfig(draft) }
    try {
      let privacy: Scope | undefined
      if (provider) {
        await updateProvider(provider.ID, payload)
      } else {
        const created = await createProvider(payload)
        if (configure) privacy = { kind: "provider_ids", id: created.ID, name: created.Name }
      }
      toast.success(t(provider ? "toast.update_success" : "toast.create_success", { name: values.name }))
      onSaved(privacy)
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error)
      toast.error(t(provider ? "toast.update_failed" : "toast.create_failed", { message }))
    }
  })

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (managed || lock.current) return
    lock.current = true
    try {
      await form.handleSubmit(save)(event)
    } finally {
      lock.current = false
    }
  }

  return { form, type, managed, draft, changeConfig, submit, requestClose }
}
