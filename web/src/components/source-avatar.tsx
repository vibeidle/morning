import { queryOptions, useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { Avatar } from "@/components/ui/display";
import { ApiError, client, unwrap, type Contact, type Group } from "@/lib/api";
import { fileHref } from "@/lib/utils";

/** Directory records change rarely; one read per contact or group serves the whole page. */
const AVATAR_STALE = 10 * 60_000;

export function directoryRecordKey(kind: "contact" | "group", channelID: string, key: string) {
  return ["directory", kind, channelID, key] as const;
}

export function directoryRecordQuery(kind: "contact" | "group", channelID: string, key: string) {
  return queryOptions({
    queryKey: directoryRecordKey(kind, channelID, key),
    staleTime: AVATAR_STALE,
    retry: false,
    queryFn: async (): Promise<Contact | Group | null> => {
      try {
        return kind === "group"
          ? await unwrap<Group>(client.GET("/api/v1/channels/{channelID}/groups/{groupID}", { params: { path: { channelID, groupID: key } } }))
          : await unwrap<Contact>(client.GET("/api/v1/channels/{channelID}/contacts/{contactID}", { params: { path: { channelID, contactID: key } } }));
      } catch (error) {
        if (error instanceof ApiError && error.status === 404) return null;
        throw error;
      }
    },
  });
}

/**
 * avatarSrc resolves a synced avatar address. media:// references go through the same-origin
 * proxy; HTTP(S) addresses are the source's own avatar URLs, shown like on the channel pages.
 */
export function avatarSrc(url: string | undefined): string | undefined {
  if (!url) return undefined;
  if (url.startsWith("media://")) return fileHref({ url });
  return /^https?:\/\//i.test(url) ? url : undefined;
}

const avatarVisibilityCallbacks = new WeakMap<Element, () => void>();
let sharedAvatarObserver: IntersectionObserver | null = null;
let sharedAvatarObserverCtor: typeof IntersectionObserver | null = null;

function getSharedAvatarObserver(): IntersectionObserver | null {
  if (typeof IntersectionObserver === "undefined") return null;
  if (!sharedAvatarObserver || sharedAvatarObserverCtor !== IntersectionObserver) {
    sharedAvatarObserver?.disconnect();
    sharedAvatarObserverCtor = IntersectionObserver;
    sharedAvatarObserver = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          if (!entry.isIntersecting) continue;
          const callback = avatarVisibilityCallbacks.get(entry.target);
          if (callback) {
            avatarVisibilityCallbacks.delete(entry.target);
            sharedAvatarObserver?.unobserve?.(entry.target);
            callback();
          }
        }
      },
      { rootMargin: "200px" },
    );
  }
  return sharedAvatarObserver;
}

/**
 * SourceAvatar shows the synced avatar of a contact or group. When prefetched is true,
 * it renders directly from the caller's channel directory cache to avoid per-row N+1 requests.
 */
export function SourceAvatar({
  channelID,
  contactID,
  groupID,
  name,
  id,
  size,
  avatarURL,
  prefetched = false,
}: {
  channelID: string;
  contactID?: string;
  groupID?: string;
  name?: string;
  id?: string;
  size: number;
  avatarURL?: string;
  prefetched?: boolean;
}) {
  const [node, setNode] = useState<HTMLSpanElement | null>(null);
  const [visible, setVisible] = useState(typeof IntersectionObserver === "undefined");
  useEffect(() => {
    if (prefetched || !node || visible) return;
    const observer = getSharedAvatarObserver();
    if (!observer) {
      setVisible(true);
      return;
    }
    avatarVisibilityCallbacks.set(node, () => setVisible(true));
    observer.observe(node);
    return () => {
      avatarVisibilityCallbacks.delete(node);
      observer.unobserve?.(node);
    };
  }, [node, prefetched, visible]);

  const kind: "contact" | "group" = groupID ? "group" : "contact";
  const key = groupID || contactID || "";
  const query = useQuery({
    ...directoryRecordQuery(kind, channelID, key),
    enabled: !prefetched && visible && !!channelID && !!key,
    select: (value) => value?.avatarURL ?? "",
  });

  const resolvedURL = prefetched ? avatarURL : query.data;
  return (
    <span ref={setNode} className="inline-flex shrink-0">
      <Avatar name={name} id={id} src={avatarSrc(resolvedURL)} size={size} />
    </span>
  );
}
