import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { ThemedToaster } from "@/components/layout/toaster";
import { PluginActionConfirmHost } from "@/components/plugins/plugin-action-confirm-host";
import { TooltipProvider } from "@/components/ui/menu";
import { ApiError, onUnauthorized } from "@/lib/api";
import { meKey } from "@/lib/auth";
import { LocaleProvider } from "@/locales/runtime";
import { createAppRouter } from "./router";
import "./app.css";

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 15_000,
      refetchOnWindowFocus: false,
      // Client errors (4xx) are final; only transient failures are retried once.
      retry: (count, error) => !(error instanceof ApiError && error.status < 500) && count < 1,
    },
    mutations: { retry: false },
  },
});

const router = createAppRouter(queryClient);

// A 401 anywhere means the session ended: forget the account and its data, then re-run
// the route guard so the current page redirects to login with a return path.
onUnauthorized(() => {
  if (!queryClient.getQueryData(meKey)) return;
  queryClient.setQueryData(meKey, null);
  queryClient.removeQueries({ predicate: (q) => q.queryKey[0] !== meKey[0] });
  void router.invalidate();
});

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <TooltipProvider delayDuration={300}>
        <LocaleProvider>
          <RouterProvider router={router} />
          <ThemedToaster />
          <PluginActionConfirmHost />
        </LocaleProvider>
      </TooltipProvider>
    </QueryClientProvider>
  </StrictMode>,
);
