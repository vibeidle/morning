import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi, useRouter } from "@tanstack/react-router";
import { Eye, EyeOff } from "lucide-react";
import { useId, useState, type FormEvent } from "react";
import { LanguageMenu } from "@/components/layout/language-menu";
import { ThemeMenu } from "@/components/layout/theme-menu";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/ui/display";
import { Field, Input } from "@/components/ui/form";
import { ApiError, client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { meKey, meQuery, useLoginReturn } from "@/lib/auth";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";

// getRouteApi avoids importing router.tsx, which itself imports this page.
const route = getRouteApi("/login");

export default function LoginPage() {
  useLocale();
  const me = useQuery(meQuery);
  const user = me.data ?? undefined;
  const loading = me.isPending;
  const queryClient = useQueryClient();
  const router = useRouter();
  const from = route.useSearch().redirect ?? "/";
  useLoginReturn(user ? from : undefined);
  const [key, setKey] = useState("");
  const [show, setShow] = useState(false);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<{ error: unknown; invalidKey: boolean }>();
  const errorID = useId();

  if (loading) {
    return (
      <div className="flex min-h-dvh items-center justify-center text-muted-foreground">
        <Spinner />
      </div>
    );
  }
  if (user) return null;

  /** submit updates the route guard with the signed-in account before returning to the validated path. */
  async function submit(event: FormEvent) {
    event.preventDefault();
    setError(undefined);
    setPending(true);
    try {
      const data = await unwrap<Schemas["http.PrincipalResp"]>(client.POST("/api/v1/login", { body: { key } }));
      queryClient.setQueryData(meKey, data ?? null);
      await router.invalidate();
      router.history.replace(from);
    } catch (e) {
      const invalidKey =
        e instanceof ApiError &&
        (e.code === "auth.invalid_credentials" || e.code === "auth.key_disabled" || (e.status === 401 && !e.code));
      setError({ error: e, invalidKey });
    } finally {
      setPending(false);
    }
  }

  return (
    <div className="relative flex min-h-dvh items-center justify-center bg-muted/40 px-4">
      <div className="fixed top-4 right-4 flex items-center gap-1">
        <LanguageMenu />
        <ThemeMenu />
      </div>
      <div className="w-full max-w-sm">
        <div className="mb-6 flex flex-col items-center gap-2 text-center">
          <img src="/favicon.svg" alt="" className="size-10" />
          <h1 className="text-xl font-semibold tracking-tight">{shellText("LoginTitle")}</h1>
          <p className="text-sm text-muted-foreground">{shellText("LoginSubtitle")}</p>
        </div>
        <form onSubmit={submit} className="grid gap-4 rounded-card border bg-card p-6 shadow-xs" noValidate>
          {error && (
            <div id={errorID} role="alert" className="rounded-lg border border-destructive/30 bg-destructive/10 px-3 py-2 text-sm text-destructive">
              {error.error instanceof ApiError && error.error.status === 401 && !error.error.code
                ? shellText("InvalidLoginKey")
                : errorMessage(error.error)}
            </div>
          )}
          <Field label="API Key" hint={shellText("LoginKeyHint")} required>
            {(p) => (
              <div className="relative">
                <Input {...p} type={show ? "text" : "password"} autoComplete="off" autoFocus value={key} onChange={(e) => setKey(e.target.value)} aria-invalid={error?.invalidKey} aria-errormessage={error?.invalidKey ? errorID : undefined} className="pr-10" required />
                <button
                  type="button"
                  onClick={() => setShow((v) => !v)}
                  aria-label={shellText(show ? "LoginHideKey" : "LoginShowKey")}
                  aria-pressed={show}
                  className="absolute top-1/2 right-1.5 -translate-y-1/2 rounded p-1.5 text-muted-foreground hover:text-foreground"
                >
                  {show ? <EyeOff className="size-4" /> : <Eye className="size-4" />}
                </button>
              </div>
            )}
          </Field>
          <Button type="submit" loading={pending} disabled={!key} className="mt-1 w-full">
            {shellText("LoginSubmit")}
          </Button>
        </form>
        <p className="mt-4 text-center text-xs text-muted-foreground">
          {shellText("LoginNeedAPI")} <a href="/docs" className="underline underline-offset-2 hover:text-foreground">{shellText("ShellAPIDocs")}</a>
        </p>
      </div>
    </div>
  );
}
