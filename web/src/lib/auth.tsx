import { QueryClientContext, queryOptions, useQuery, useQueryClient } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import { useCallback, useContext, useEffect, useSyncExternalStore } from "react";
import { ApiError, canViewWorkspacePlugins, client, unwrap, type Principal } from "./api";
export { canViewWorkspacePlugins };
import { hasLocalAdministrator } from "./bridge";

export const meKey = ["me"] as const;

export function useLoginReturn(href?: string) {
  const router = useRouter();
  useEffect(() => { if (href) router.history.replace(href); }, [router, href]);
}

/**
 * meQuery resolves the current account from the HttpOnly Cookie via GET /me. The browser
 * never reads the Cookie; 401/403 resolve to null so the route guard can redirect to login.
 */
export const meQuery = queryOptions({
  queryKey: meKey,
  queryFn: async (): Promise<Principal | null> => {
    try {
      return await unwrap<Principal>(client.GET("/api/v1/me"));
    } catch (error) {
      if (error instanceof ApiError && (error.status === 401 || error.status === 403)) return null;
      throw error;
    }
  },
  staleTime: 60_000,
  retry: false,
});

type Session = {
  user: Principal | undefined;
  isAdmin: boolean;
  localAdministrator: boolean;
  logout: () => Promise<void>;
};

/** useSession reads the cached account; console routes only render after the guard resolved it. */
export function useSession(): Session {
  const queryClient = useQueryClient();
  const { data } = useQuery(meQuery);
  const user = data ?? undefined;
  return {
    user,
    isAdmin: user?.admin === true,
    localAdministrator: hasLocalAdministrator(),
    logout: async () => {
      try {
        await client.POST("/api/v1/logout");
      } finally {
        queryClient.setQueryData(meKey, null);
        queryClient.removeQueries({ predicate: (q) => q.queryKey[0] !== meKey[0] });
      }
    },
  };
}

/**
 * useCachedPrincipal reads the cached account from `meKey` without issuing a network `/api/v1/me`
 * request, and safely returns `undefined` when rendered outside `QueryClientProvider`.
 */
export function useCachedPrincipal(): Principal | null | undefined {
  const queryClient = useContext(QueryClientContext);
  const subscribe = useCallback(
    (onStoreChange: () => void) => {
      if (!queryClient) return () => {};
      let prev = queryClient.getQueryData<Principal | null>(meKey);
      return queryClient.getQueryCache().subscribe((event) => {
        if (event.query.queryKey[0] !== meKey[0]) return;
        const next = queryClient.getQueryData<Principal | null>(meKey);
        if (!Object.is(prev, next)) {
          prev = next;
          onStoreChange();
        }
      });
    },
    [queryClient],
  );
  const getSnapshot = useCallback(
    () => queryClient?.getQueryData<Principal | null>(meKey),
    [queryClient],
  );
  return useSyncExternalStore(subscribe, getSnapshot, () => undefined);
}

/**
 * useOptionalAdmin reads the cached administrator flag from `meKey` without issuing a network
 * `/api/v1/me` request, and safely returns `false` when rendered outside `QueryClientProvider`.
 */
export function useOptionalAdmin(): boolean {
  return useCachedPrincipal()?.admin === true;
}

/** Channel grants are reread from the current console principal. */
export function canReadChannel(user: Principal | undefined, channelID: string): boolean {
  return !!user && (user.admin || user.allChannels || user.channelPermissions.some((grant) => grant.channelID === channelID));
}

/** canReadAnyChannel reports whether the principal has read access to at least one Channel. */
export function canReadAnyChannel(user: Principal | undefined): boolean {
  return !!user && (user.admin || user.allChannels || (user.channelPermissions?.length ?? 0) > 0);
}

export function canWriteChannel(user: Principal | undefined, channelID: string): boolean {
  if (!user) return false;
  if (user.admin) return true;
  if (user.allChannels) return !user.allChannelsReadOnly;
  return user.channelPermissions.some((grant) => grant.channelID === channelID && !grant.readOnly);
}
