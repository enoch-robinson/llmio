import { useState } from "react"
import { useTranslation } from "react-i18next"
import { PageContainer, PageContent, PageHeader } from "@/components/page"
import { EmptyState, ErrorState } from "@/components/state-views"
import { Button } from "@/components/ui/button"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { getAuthKeysList } from "@/lib/api"
import { useResource } from "@/lib/use-resource"
import { ApiExamples } from "./quickstart/ApiExamples"
import { OpenCodeSetup } from "./quickstart/OpenCodeSetup"

async function loadUsableKeys() {
  const keys = await getAuthKeysList({ usable: true })
  return keys.map(({ id, name }) => ({ id, name }))
}

export default function Quickstart() {
  const { t } = useTranslation("quickstart")
  const [selectedKeyId, setSelectedKeyId] = useState<number>()
  const keyState = useResource(loadUsableKeys, { report: console.error })
  const keys = keyState.data ?? []
  const key = keys.find(item => item.id === selectedKeyId) ?? keys[0]

  function keyStatus() {
    if (keyState.loading) {
      return (
        <div role="status" aria-busy="true" className="inset-surface rounded-lg border bg-card p-3 text-sm text-muted-foreground shadow-sm sm:p-(--space-inset)">
          {t("state.loading_keys")}
        </div>
      )
    }
    if (keyState.error !== undefined) {
      return (
        <ErrorState
          title={t("state.keys_failed")}
          message={keyState.error}
          retryLabel={t("state.retry")}
          onRetry={keyState.retry}
        />
      )
    }
    return (
      <EmptyState
        title={t("state.no_keys_title")}
        hint={t("state.no_keys_hint")}
        action={
          <Button variant="outline" size="sm" asChild>
            <a href="/auth-keys">{t("state.manage_keys")}</a>
          </Button>
        }
      />
    )
  }

  return (
    <PageContainer>
      <PageHeader title={t("title")} />
      <Tabs defaultValue="api" className="min-h-0 min-w-0 flex-1">
        <div className="flex shrink-0 flex-wrap items-center justify-between gap-3">
          <TabsList aria-label={t("tabs.label")}>
            <TabsTrigger value="api">{t("tabs.api")}</TabsTrigger>
            <TabsTrigger value="opencode">{t("tabs.opencode")}</TabsTrigger>
          </TabsList>
          {key && (
            <div className="flex w-full min-w-0 items-center gap-3 sm:w-auto">
              <Label htmlFor="quickstart-key" className="shrink-0 text-sm">{t("controls.api_key")}</Label>
              <Select value={String(key.id)} onValueChange={value => setSelectedKeyId(Number(value))}>
                <SelectTrigger id="quickstart-key" className="w-full min-w-0 sm:w-48 [&_[data-slot=select-value]]:truncate">
                  <SelectValue placeholder={t("controls.api_key_placeholder")} />
                </SelectTrigger>
                <SelectContent>
                  {keys.map(({ id, name }) => <SelectItem key={id} value={String(id)}>{name}</SelectItem>)}
                </SelectContent>
              </Select>
            </div>
          )}
        </div>
        <PageContent>
          <TabsContent value="api">
            {key ? <ApiExamples keyId={key.id} /> : keyStatus()}
          </TabsContent>
          <TabsContent value="opencode">
            {key ? <OpenCodeSetup key={key.id} apiKey={key} /> : keyStatus()}
          </TabsContent>
        </PageContent>
      </Tabs>
    </PageContainer>
  )
}
