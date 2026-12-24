import { useRef, useState } from "react";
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

export const useModelProviderTesting = () => {
  const [testResults, setTestResults] = useState<TestResultState>({});
  const [testDialogOpen, setTestDialogOpen] = useState(false);
  const [selectedTestId, setSelectedTestId] = useState<number | null>(null);
  const [testType, setTestType] = useState<"connectivity" | "react">("connectivity");
  const [reactTestResult, setReactTestResult] = useState<ReactTestState>(defaultReactTestState);
  const currentControllerRef = useRef<AbortController | null>(null);
  const connectivitySeqRef = useRef(0);
  const reactSeqRef = useRef(0);

  const openTestDialog = (id: number) => {
    currentControllerRef.current?.abort();
    currentControllerRef.current = null;
    connectivitySeqRef.current += 1;
    reactSeqRef.current += 1;
    // 重新打开时清掉该提供商上一次的成功/失败，旧的在途请求也不再写回。
    setTestResults((prev) => {
      if (!(id in prev)) return prev;
      const next = { ...prev };
      delete next[id];
      return next;
    });
    setSelectedTestId(id);
    setTestType("connectivity");
    setTestDialogOpen(true);
    setReactTestResult(defaultReactTestState);
  };

  const closeTestDialog = () => {
    currentControllerRef.current?.abort();
    currentControllerRef.current = null;
    connectivitySeqRef.current += 1;
    reactSeqRef.current += 1;
    setTestDialogOpen(false);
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
      const failure = { error: `测试失败${err}` };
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
          setReactTestResult((prev) => {
            if (event.event === "start") {
              return {
                ...prev,
                messages: `${prev.messages}[开始测试] ${event.data}\n`,
              };
            }
            if (event.event === "toolcall") {
              return {
                ...prev,
                messages: `${prev.messages}\n[调用工具] ${event.data}\n`,
              };
            }
            if (event.event === "toolres") {
              return {
                ...prev,
                messages: `${prev.messages}\n[工具输出] ${event.data}\n`,
              };
            }
            if (event.event === "message") {
              if (event.data.trim()) {
                return {
                  ...prev,
                  messages: `${prev.messages}${event.data}`,
                };
              }
            }
            if (event.event === "error") {
              return {
                ...prev,
                success: false,
                messages: `${prev.messages}\n[错误] ${event.data}\n`,
              };
            }
            if (event.event === "success") {
              return {
                ...prev,
                success: true,
                messages: `${prev.messages}\n[成功] ${event.data}`,
              };
            }
            return prev;
          });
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
              error: err.message || "测试过程中发生错误",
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
        error: prev.error ?? "测试失败",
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
    testDialogOpen,
    setTestDialogOpen,
    selectedTestId,
    testType,
    setTestType,
    reactTestResult,
    openTestDialog,
    closeTestDialog,
    executeTest,
  };
};
