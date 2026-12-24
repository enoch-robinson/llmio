import { useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import { adminFetch, getRetryAfterSeconds } from "@/lib/api";
import { takeLoginReturn } from "@/lib/login-return";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from "@/components/ui/card";
import { Label } from "@/components/ui/label";

type VerifyFailure =
  | "invalid"
  | "unavailable"
  | { key: "rate_limited"; seconds: number }
  | { key: "rate_limited_unknown" };

type LoginError = VerifyFailure | "storage";

// apiRequest uses the stored token and redirects on 401. Keep this check local
// so a rejected candidate never replaces a session or clears the form.
async function verifyToken(token: string): Promise<VerifyFailure | null> {
  try {
    const response = await adminFetch(
      "/api/version",
      {
        cache: "no-store",
        signal: AbortSignal.timeout(15000),
      },
      token
    );
    if (response.status === 401 || response.status === 403) return "invalid";
    if (response.status === 429) {
      const seconds = getRetryAfterSeconds(response);
      return seconds ? { key: "rate_limited", seconds } : { key: "rate_limited_unknown" };
    }
    if (!response.ok) return "unavailable";
    const result = await response.json();
    return result?.code === 200 && typeof result.data === "string" ? null : "unavailable";
  } catch {
    return "unavailable";
  }
}

export default function LoginPage() {
  const { t } = useTranslation('login');
  const [token, setToken] = useState("");
  const [checking, setChecking] = useState(false);
  const [error, setError] = useState<LoginError | null>(null);
  const checkingRef = useRef(false);
  const navigate = useNavigate();

  const handleLogin = async (e: React.FormEvent) => {
    e.preventDefault();
    const candidate = token.trim();
    if (checkingRef.current || !candidate) return;
    checkingRef.current = true;
    setChecking(true);
    setError(null);
    let failure: VerifyFailure | null;
    try {
      failure = await verifyToken(candidate);
    } finally {
      checkingRef.current = false;
      setChecking(false);
    }
    if (failure) {
      setError(failure);
      return;
    }
    try {
      localStorage.setItem("authToken", candidate);
    } catch {
      setError("storage");
      return;
    }
    navigate(takeLoginReturn(), { replace: true });
  };

  return (
    // 登录页在外壳之外，因此它得自己管滚动：文档被锁死了（见 index.css）。
    // 竖直居中用卡片上的 my-auto 而不是容器的 items-center——内容比视口高时，
    // items-center 会把顶部切掉且滚不到，auto 外边距则会退化成 0。
    <div className="flex h-dvh justify-center overflow-y-auto bg-background p-(--space-related) sm:p-(--space-block)">
      <Card className="my-auto w-full max-w-sm">
        <CardHeader>
          <CardTitle className="text-2xl">{t('title')}</CardTitle>
          <CardDescription>
            {t('description')}
          </CardDescription>
        </CardHeader>
        <form onSubmit={handleLogin}>
          <CardContent className="grid gap-3">
            <div className="grid gap-1.5">
              <Label htmlFor="token">{t('token_label')}</Label>
              <Input
                id="token"
                type="password"
                value={token}
                readOnly={checking}
                aria-invalid={error === "invalid"}
                aria-describedby={error ? "login-error" : undefined}
                onChange={(e) => {
                  setToken(e.target.value);
                  setError(null);
                }}
                placeholder={t('token_placeholder')}
                required
              />
              {error && (
                <p id="login-error" role="alert" className="text-sm text-destructive">
                  {typeof error === "string"
                    ? t(error)
                    : error.key === "rate_limited"
                      ? t("rate_limited", { seconds: error.seconds })
                      : t("rate_limited_unknown")}
                </p>
              )}
            </div>
          </CardContent>
          <CardFooter className="pt-3">
            <Button className="w-full" type="submit" disabled={checking || !token.trim()}>
              {t(checking ? "checking" : "submit")}
            </Button>
          </CardFooter>
        </form>
      </Card>
    </div>
  );
}
