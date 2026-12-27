import { useCallback, useEffect, useRef, useState } from "react";
import { fetchEventSource } from "@microsoft/fetch-event-source";
import i18n from "@/i18n";
import {
  adminAuthHeaders,
  getRetryAfterSeconds,
  testModelProvider,
  type ConnectivityTestResult,
} from "@/lib/api";
import { redirectToLogin } from "@/lib/login-return";

type TestResultState = Record<number, { loading: boolean; result: ConnectivityTestResult | null }>;

type ReactTestState = {
  loading: boolean;
  messages: string;
  success: boolean | null;
  error: string | null;
};

const defaultReactTestState: ReactTestState = {
  loading: false,
  messages: "",
  success: null,
  error: null,
};

export const useModelProviderTesting = (modelId: number | null = null) => {
  const [testResults, setTestResults] = useState<TestResultState>({});

  const [selectedTestId, setSelectedTestId] = useState<number | null>(null);
  const [testType, setTestType] = useState<"connectivity" | "react">("connectivity");
  const [reactTestResult, setReactTestResult] = useState<ReactTestState>(defaultReactTestState);
  const currentControllerRef = useRef<AbortController | null>(null);
  const connectivitySeqRef = useRef(0);
  const reactSeqRef = useRef(0);

  const invalidate = useCallback(() => {
    connectivitySeqRef.current += 1;
    reactSeqRef.current += 1;
    currentControllerRef.current?.abort();
    currentControllerRef.current = null;
  }, []);

  useEffect(() => {
    setSelectedTestId(null);
    return invalidate;
  }, [modelId, invalidate]);

  const openTestDialog = (id: number) => {
    invalidate();
    setTestResults({});
    setSelectedTestId(id);
    setTestType("connectivity");

    setReactTestResult(defaultReactTestState);
  };

  const closeTestDialog = () => {
    invalidate();
    setSelectedTestId(null);
  };

  const handleConnectivityTest = async (id: number) => {
    const seq = ++connectivitySeqRef.current;
    try {
      setTestResults((prev) => ({
        ...prev,
        [id]: { loading: true, result: null },
      }));

      const result = await testModelProvider(id);
      if (seq !== connectivitySeqRef.current) return result;
      setTestResults((prev) => ({
        ...prev,
        [id]: { loading: false, result },
      }));
      return result;
    } catch (err) {
      const error = err instanceof Error ? err.message : String(err);
      const failure = { error: i18n.t("models:test_dialog.test_failed_prefix", { error }) };
      if (seq !== connectivitySeqRef.current) return failure;
      setTestResults((prev) => ({
        ...prev,
        [id]: { loading: false, result: failure },
      }));
      console.error(err);
      return failure;
    }
  };

  const handleReactTest = async (id: number) => {
    currentControllerRef.current?.abort();
    const seq = ++reactSeqRef.current;
    setReactTestResult({
      ...defaultReactTestState,
      loading: true,
    });

    try {
      const controller = new AbortController();
      currentControllerRef.current = controller;

      await fetchEventSource(`/api/test/react/${id}`, {
        method: "GET",
        headers: adminAuthHeaders(),
        redirect: "error",
        signal: controller.signal,
        async onopen(response) {
          if (seq !== reactSeqRef.current) return;
          const fail = (message: string) => {
            setReactTestResult((prev) => ({
              ...prev,
              loading: false,
              error: message,
              success: false,
            }));
            throw new Error(message);
          };
          if (response.status === 401) {
            redirectToLogin();
            fail("Unauthorized");
          }
          if (response.status === 429) {
            const seconds = getRetryAfterSeconds(response);
            fail(
              seconds
                ? i18n.t("models:test_dialog.rate_limited", { seconds })
                : i18n.t("models:test_dialog.rate_limited_unknown")
            );
          }
          const mediaType = response.headers.get("content-type")?.split(";", 1)[0].trim().toLowerCase();
          if (!response.ok || mediaType !== "text/event-stream") {
            fail(
              i18n.t("models:test_dialog.test_failed_prefix", {
                error: `HTTP ${response.status}`,
              })
            );
          }
        },
        onmessage(event) {
          if (seq !== reactSeqRef.current) return;
          const { event: kind, data } = event;
          if (kind === "message") {
            if (data.trim()) setReactTestResult(prev => ({ ...prev, messages: prev.messages + data }));
            return;
          }
          if (kind !== "start" && kind !== "toolcall" && kind !== "toolres" && kind !== "error" && kind !== "success") return;
          const label = i18n.t(`models:test_dialog.${kind}`);
          const line = `${kind === "start" ? "" : "\n"}[${label}] ${data}${kind === "success" ? "" : "\n"}`;
          setReactTestResult(prev => ({
            ...prev,
            success: kind === "success" || kind === "error" ? kind === "success" : prev.success,
            messages: prev.messages + line,
          }));
        },
        onclose() {
          if (seq !== reactSeqRef.current) return;
          setReactTestResult((prev) => ({
            ...prev,
            loading: false,
          }));
        },
        onerror(err) {
          if (seq === reactSeqRef.current) {
            setReactTestResult((prev) => ({
              ...prev,
              loading: false,
              error: err.message || i18n.t("models:test_dialog.test_failed"),
              success: false,
            }));
          }
          throw err;
        },
      });
    } catch (err) {
      if (seq !== reactSeqRef.current) return;
      setReactTestResult((prev) => ({
        ...prev,
        loading: false,
        error: prev.error ?? i18n.t("models:test_dialog.test_failed"),
        success: false,
      }));
      console.error(err);
    }
  };

  const executeTest = async () => {
    if (!selectedTestId) return;

    if (testType === "connectivity") {
      await handleConnectivityTest(selectedTestId);
      return;
    }

    await handleReactTest(selectedTestId);
  };

  return {
    testResults,

    selectedTestId,
    testType,
    setTestType,
    reactTestResult,
    openTestDialog,
    closeTestDialog,
    executeTest,
  };
};
