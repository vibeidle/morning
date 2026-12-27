import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowUpRight,
  Ban,
  Check,
  GitMerge,
  Hash,
  Mail,
  Pencil,
  Phone,
  RotateCcw,
  Unlink,
  UserPlus,
} from "lucide-react";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { toast } from "sonner";
import { ChannelIcon } from "@/components/channel-icon";
import { CopyableChip, mergeReasonText, presetRelationLabel } from "@/components/entities/entity-ui";
import { useEvidencePeek } from "@/components/evidence-peek";
import { EntityDetailPanels } from "@/components/plugins/entity-detail-panels";
import { SourceAvatar } from "@/components/source-avatar";
import { optionClasses } from "@/components/table/editor-ui";
import { LoadError, Skeleton, Timestamp } from "@/components/ui/display";
import {
  client,
  errorMessage,
  unwrap,
  type AnnotateIdentitiesResp,
  type Channel,
  type DirectoryPage,
  type EntityRelationItem,
  type IdentityAccountProfile,
  type IdentityDetail,
  type IdentityGroupItem,
  type IdentityMessageItem,
  type ProfileOverridesPatch,
} from "@/lib/api";
import { channelLabel } from "@/lib/channels";
import {
  invalidateEntityQueries,
  type EntityDetailTab,
  type EntityScope,
} from "@/lib/entities";
import type { PluginViewEntitySource } from "@/lib/plugin-session";
import { cn } from "@/lib/utils";
import { requestID as createRequestID } from "@/lib/workspace";
import { entitiesText } from "@/locales/entities";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";

type NoteDraftState = {
  targetKey: string;
  draft?: string;
  submittedText?: string;
  status: "idle" | "dirty" | "saving" | "saved" | "error";
};

function useIdentityNoteDraft(identityURI: string, detail: IdentityDetail | undefined) {
  const queryClient = useQueryClient();
  const targetKey = identityURI;
  const serverNote = detail?.note ?? "";

  const [state, setState] = useState<NoteDraftState>({ targetKey, status: "idle" });
  const stateRef = useRef(state);
  stateRef.current = state;
  const seqRef = useRef(0);

  useEffect(() => {
    if (stateRef.current.targetKey !== targetKey) {
      seqRef.current += 1;
      const reset: NoteDraftState = { targetKey, status: "idle" };
      stateRef.current = reset;
      setState(reset);
    }
  }, [targetKey]);

  const current = state.targetKey === targetKey ? state : { targetKey, status: "idle" as const };
  const value = current.draft !== undefined ? current.draft : serverNote;

  const updateDraft = (next: string) => {
    const updated: NoteDraftState = {
      ...stateRef.current,
      targetKey,
      draft: next,
      status: next === serverNote ? "idle" : "dirty",
    };
    stateRef.current = updated;
    setState(updated);
  };

  const discard = () => {
    seqRef.current += 1;
    const reset: NoteDraftState = { targetKey, status: "idle" };
    stateRef.current = reset;
    setState(reset);
  };

  const commit = async (explicitValue?: string) => {
    const latest = stateRef.current;
    if (latest.targetKey !== targetKey) return;
    const candidate = explicitValue !== undefined ? explicitValue : latest.draft;
    if (candidate === undefined) return;
    if (candidate === serverNote && latest.status !== "error") {
      discard();
      return;
    }
    if (latest.status === "saving" && latest.submittedText === candidate) return;

    const seq = seqRef.current + 1;
    seqRef.current = seq;
    void createRequestID();
    const savingState: NoteDraftState = {
      targetKey,
      draft: candidate,
      submittedText: candidate,
      status: "saving",
    };
    stateRef.current = savingState;
    setState(savingState);

    try {
      const updated = await unwrap<IdentityDetail>(
        client.PUT("/api/v1/identities/note", { body: { uri: targetKey, note: candidate } }),
      );
      if (stateRef.current.targetKey !== targetKey) return;
      queryClient.setQueriesData<IdentityDetail>(
        { queryKey: ["identity-detail", targetKey] },
        (prev) => (prev ? { ...prev, note: updated.note, noteSource: updated.noteSource, noteUpdatedAt: updated.noteUpdatedAt } : updated),
      );
      invalidateEntityQueries(queryClient, [targetKey]);

      if (seqRef.current === seq && stateRef.current.draft === candidate) {
        const savedState: NoteDraftState = { targetKey, status: "saved" };
        stateRef.current = savedState;
        setState(savedState);
      }
    } catch (err) {
      if (stateRef.current.targetKey === targetKey && seqRef.current === seq) {
        const errState: NoteDraftState = { ...stateRef.current, status: "error" };
        stateRef.current = errState;
        setState(errState);
      }
      toast.error(errorMessage(err));
    }
  };

  return { value, status: current.status, updateDraft, discard, commit };
}

function ProfileRow({
  label,
  overridden,
  onRestore,
  children,
}: {
  label: string;
  overridden?: boolean;
  onRestore?: () => void;
  children: ReactNode;
}) {
  return (
    <div className="grid grid-cols-1 gap-1 py-2.5 first:pt-0 last:pb-0 sm:grid-cols-[100px_1fr] sm:items-start sm:gap-3">
      <dt className="flex items-center gap-1.5 text-[11.5px] text-muted-foreground">
        <span>{label}</span>
        {overridden && onRestore && (
          <button
            type="button"
            onClick={onRestore}
            title={entitiesText.restoreSourceValue}
            aria-label={`${entitiesText.restoreSourceValue} ${label}`}
            className="inline-flex items-center gap-0.5 rounded px-1 py-0.5 text-[10px] text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
          >
            <RotateCcw className="size-2.5" aria-hidden />
          </button>
        )}
      </dt>
      <dd className="min-w-0">{children}</dd>
    </div>
  );
}

type ProfileDraft = {
  remark: string;
  gender: string;
  phones: string;
  emails: string;
  company: string;
  department: string;
  job: string;
  country: string;
  province: string;
  city: string;
  signature: string;
  remarkDescription: string;
};

function splitCSV(value: string): string[] {
  return value
    .split(/[,，\n]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

function sameStringArray(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((v, idx) => v === b[idx]);
}

function buildProfileOverridePatch(
  initial: ProfileDraft,
  draft: ProfileDraft,
): ProfileOverridesPatch {
  const patch: ProfileOverridesPatch = {};
  const stringKeys = [
    "remark",
    "gender",
    "company",
    "department",
    "job",
    "country",
    "province",
    "city",
    "signature",
    "remarkDescription",
  ] as const;

  for (const key of stringKeys) {
    const prev = initial[key].trim();
    const next = draft[key].trim();
    if (next !== prev) {
      patch[key] = next;
    }
  }

  const prevPhones = splitCSV(initial.phones);
  const nextPhones = splitCSV(draft.phones);
  if (!sameStringArray(prevPhones, nextPhones)) {
    patch.phones = nextPhones;
  }

  const prevEmails = splitCSV(initial.emails);
  const nextEmails = splitCSV(draft.emails);
  if (!sameStringArray(prevEmails, nextEmails)) {
    patch.emails = nextEmails;
  }

  return patch;
}

function uniqueNonEmpty(values: Array<string | undefined | null>): string[] {
  const out: string[] = [];
  const seen = new Set<string>();
  for (const raw of values) {
    const trimmed = raw?.trim();
    if (!trimmed || seen.has(trimmed)) continue;
    seen.add(trimmed);
    out.push(trimmed);
  }
  return out;
}

function buildProfileDraft(account: IdentityAccountProfile | undefined): ProfileDraft {
  return {
    remark: account?.remark ?? "",
    gender: account?.gender ?? "",
    phones: (account?.phones ?? []).join(", "),
    emails: (account?.emails ?? []).join(", "),
    company: account?.company ?? "",
    department: account?.department ?? "",
    job: account?.job ?? "",
    country: account?.country ?? "",
    province: account?.province ?? "",
    city: account?.city ?? "",
    signature: account?.signature ?? "",
    remarkDescription: account?.remarkDescription ?? "",
  };
}

/** EntityOverviewTab renders the group announcement, editable note, complete aggregated profile with single-account override editing, linked accounts, and right-column activity/relation previews. */
export function EntityOverviewTab({
  detail,
  scope,
  isAdmin,
  channels,
  recentMessages,
  recentMessagesLoading,
  recentMessagesError,
  onRetryRecentMessages,
  sharedGroups,
  sharedGroupsTotal,
  sharedGroupsLoading,
  sharedGroupsError,
  onRetrySharedGroups,
  relations,
  onSelectTab,
  onJumpEntity,
  onSelectAccountScope,
}: {
  detail: IdentityDetail;
  scope: EntityScope;
  isAdmin: boolean;
  channels?: readonly Channel[];
  recentMessages: readonly IdentityMessageItem[];
  recentMessagesLoading?: boolean;
  recentMessagesError?: unknown;
  onRetryRecentMessages?: () => void;
  sharedGroups: readonly IdentityGroupItem[];
  sharedGroupsTotal: number;
  sharedGroupsLoading?: boolean;
  sharedGroupsError?: unknown;
  onRetrySharedGroups?: () => void;
  relations: readonly EntityRelationItem[];
  onSelectTab: (tab: EntityDetailTab) => void;
  onJumpEntity: (uri: string) => void;
  onSelectAccountScope: (accountURI: string) => void;
}) {
  useLocale();
  const queryClient = useQueryClient();
  const evidencePeek = useEvidencePeek();

  const isGroup = detail.kind === "group";
  const isMultiAccount = (detail.person?.accounts.length ?? 0) >= 2;
  const activeAccount =
    detail.accounts?.find((acc) => acc.identityURI === detail.identityURI) ?? detail.accounts?.[0];
  const canEditProfileOverrides = isAdmin && !isGroup && (!isMultiAccount || scope === "account");

  const [editingNote, setEditingNote] = useState(false);
  const noteDraft = useIdentityNoteDraft(detail.identityURI, detail);

  const [editingProfile, setEditingProfile] = useState(false);
  const [initialProfileDraft, setInitialProfileDraft] = useState<ProfileDraft>(() =>
    buildProfileDraft(activeAccount),
  );
  const [profileDraft, setProfileDraft] = useState<ProfileDraft>(() =>
    buildProfileDraft(activeAccount),
  );

  const [linkPickerOpen, setLinkPickerOpen] = useState(false);
  const [linkSearch, setLinkSearch] = useState("");

  const linkCandidatesQuery = useQuery({
    queryKey: ["directory", "link-picker", linkSearch.trim()],
    enabled: isAdmin && !isGroup && linkPickerOpen,
    queryFn: () =>
      unwrap<DirectoryPage>(
        client.GET("/api/v1/directory", {
          params: {
            query: {
              kind: "contact",
              collapsePersons: false,
              keyword: linkSearch.trim() || undefined,
              limit: 20,
            },
          },
        }),
      ),
    retry: false,
  });

  const allMemberURIs = [
    detail.identityURI,
    ...(detail.person?.accounts.map((a) => a.identityURI) ?? []),
  ];

  const overrideMutation = useMutation({
    mutationFn: (patch: ProfileOverridesPatch) =>
      unwrap<AnnotateIdentitiesResp>(
        client.POST("/api/v1/identities/annotate", {
          body: {
            uri: detail.identityURI,
            scope: "account",
            profileOverrides: patch,
          },
        }),
      ),
    onSuccess: () => {
      invalidateEntityQueries(queryClient, allMemberURIs);
      setEditingProfile(false);
      toast.success(entitiesText.profileUpdated);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const linkMutation = useMutation({
    mutationFn: (identityURIs: string[]) =>
      unwrap(client.POST("/api/v1/persons/link", { body: { identityURIs } })),
    onSuccess: (_data, uris) => {
      invalidateEntityQueries(queryClient, [...allMemberURIs, ...uris]);
      setLinkPickerOpen(false);
      setLinkSearch("");
      toast.success(entitiesText.accountLinked);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const unlinkMutation = useMutation({
    mutationFn: (identityURI: string) =>
      unwrap(client.POST("/api/v1/persons/unlink", { body: { identityURI } })),
    onSuccess: (_data, uri) => {
      invalidateEntityQueries(queryClient, [...allMemberURIs, uri]);
      toast.success(entitiesText.accountUnlinked);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const dismissMutation = useMutation({
    mutationFn: (payload: { uriA: string; uriB: string; reason: string }) =>
      unwrap(client.POST("/api/v1/persons/exclusions", { body: payload })),
    onSuccess: (_data, payload) => {
      invalidateEntityQueries(queryClient, [payload.uriA, payload.uriB]);
      toast.success(entitiesText.mergeDismissed);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const undoDismissMutation = useMutation({
    mutationFn: (payload: { uriA: string; uriB: string }) =>
      unwrap(client.DELETE("/api/v1/persons/exclusions", { params: { query: payload } })),
    onSuccess: (_data, payload) => {
      invalidateEntityQueries(queryClient, [payload.uriA, payload.uriB]);
      toast.success(entitiesText.mergeUndone);
    },
    onError: (err) => toast.error(errorMessage(err)),
  });

  const gp = detail.groupProfile;
  const agg = detail.aggregatedProfile;
  const overriddenSet = new Set(activeAccount?.overriddenFields ?? []);
  const visibleAccounts =
    scope === "account" ? (activeAccount ? [activeAccount] : []) : (detail.accounts ?? []);

  const displayPhones =
    scope === "account" && activeAccount
      ? (activeAccount.phones ?? [])
      : uniqueNonEmpty([
          ...(agg?.phones ?? []),
          ...visibleAccounts.flatMap((acc) => acc.phones ?? []),
        ]);
  const displayEmails =
    scope === "account" && activeAccount
      ? (activeAccount.emails ?? [])
      : uniqueNonEmpty([
          ...(agg?.emails ?? []),
          ...visibleAccounts.flatMap((acc) => acc.emails ?? []),
        ]);
  const displayOrgLines =
    scope === "account" && activeAccount
      ? uniqueNonEmpty([
          [activeAccount.company, activeAccount.department, activeAccount.job]
            .filter(Boolean)
            .join(" · "),
        ])
      : uniqueNonEmpty([
          ...visibleAccounts.map((acc) =>
            [acc.company, acc.department, acc.job].filter(Boolean).join(" · "),
          ),
          visibleAccounts.length === 0
            ? [agg?.company, agg?.department, agg?.job].filter(Boolean).join(" · ")
            : undefined,
        ]);
  const displayCompanies = new Set(
    uniqueNonEmpty([
      ...visibleAccounts.map((acc) => acc.company),
      scope === "all" ? agg?.company : undefined,
    ]),
  );
  const displayEnterprises = (
    scope === "account" && activeAccount
      ? uniqueNonEmpty([activeAccount.enterpriseName])
      : uniqueNonEmpty([
          ...(agg?.enterpriseNames ?? []),
          ...visibleAccounts.map((acc) => acc.enterpriseName),
        ])
  ).filter((ent) => !displayCompanies.has(ent));
  const displayLocationLines =
    scope === "account" && activeAccount
      ? uniqueNonEmpty([
          [activeAccount.country, activeAccount.province, activeAccount.city]
            .filter(Boolean)
            .join(" · "),
        ])
      : uniqueNonEmpty([
          ...visibleAccounts.map((acc) =>
            [acc.country, acc.province, acc.city].filter(Boolean).join(" · "),
          ),
          visibleAccounts.length === 0
            ? [agg?.country, agg?.province, agg?.city].filter(Boolean).join(" · ")
            : undefined,
        ]);
  const displayGender =
    scope === "account" && activeAccount
      ? activeAccount.gender
      : (agg?.gender ?? activeAccount?.gender);
  const displayRemarks =
    scope === "account" && activeAccount
      ? uniqueNonEmpty([activeAccount.remark])
      : uniqueNonEmpty([...visibleAccounts.map((acc) => acc.remark), agg?.remark]);
  const displaySignatures =
    scope === "account" && activeAccount
      ? uniqueNonEmpty([activeAccount.signature])
      : uniqueNonEmpty([...visibleAccounts.map((acc) => acc.signature), agg?.signature]);
  const displayRemarkDescs =
    scope === "account" && activeAccount
      ? uniqueNonEmpty([activeAccount.remarkDescription])
      : uniqueNonEmpty([
          ...visibleAccounts.map((acc) => acc.remarkDescription),
          agg?.remarkDescription,
        ]);

  const genderLabel =
    displayGender === "male"
      ? entitiesText.genderMale
      : displayGender === "female"
        ? entitiesText.genderFemale
        : displayGender || "";

  const currentAccountSet = new Set([
    detail.identityURI,
    ...(detail.person?.accounts.map((a) => a.identityURI) ?? []),
  ]);
  const linkCandidates = (linkCandidatesQuery.data?.items ?? []).filter(
    (item) => !currentAccountSet.has(item.identityURI),
  );

  const pendingSuggestions = isAdmin ? (detail.pendingSuggestions ?? []) : [];
  const dismissedPairs = isAdmin ? (detail.dismissedPairs ?? []) : [];

  const channelName = (channelID: string, fallback?: string) => {
    const ch = channels?.find((c) => c.id === channelID);
    return ch ? channelLabel(ch) : fallback || channelID;
  };
  const channelIcon = (channelID?: string) =>
    channelID ? channels?.find((c) => c.id === channelID)?.icon : undefined;

  const pluginSource: PluginViewEntitySource = isGroup
    ? { channelID: detail.channelID, kind: "group", groupID: detail.sourceID }
    : { channelID: detail.channelID, kind: "contact", contactID: detail.sourceID };
  const channelObj = channels?.find((c) => c.id === detail.channelID);

  const handleSaveProfileOverrides = () => {
    const patch = buildProfileOverridePatch(initialProfileDraft, profileDraft);
    if (Object.keys(patch).length === 0) {
      setEditingProfile(false);
      return;
    }
    overrideMutation.mutate(patch);
  };

  const displayNickNames =
    scope === "account"
      ? activeAccount?.nickName?.trim()
        ? [activeAccount.nickName.trim()]
        : []
      : Array.from(
          new Set(
            (detail.accounts ?? [])
              .map((acc) => acc.nickName?.trim() ?? "")
              .filter(Boolean),
          ),
        );

  const restoreField = (patch: ProfileOverridesPatch) => {
    overrideMutation.mutate(patch);
  };

  return (
    <div role="tabpanel" aria-labelledby="tab-overview" className="mt-5 space-y-5">
      {isGroup && gp?.announcement && (
        <section
          data-group-announcement=""
          className="rounded-card border border-border bg-card px-4 py-3.5"
        >
          <div className="mb-1.5 flex items-center justify-between gap-2 text-xs">
            <span className="font-semibold text-foreground">{entitiesText.announcement}</span>
            {(gp.announcementEditor || gp.announcementPublishTime) && (
              <span className="flex items-center gap-1.5 text-[11px] text-muted-foreground tabular">
                {gp.announcementEditor && <span>{gp.announcementEditor}</span>}
                {gp.announcementEditor && gp.announcementPublishTime && <span>·</span>}
                {gp.announcementPublishTime && <Timestamp value={gp.announcementPublishTime} />}
              </span>
            )}
          </div>
          <p className="whitespace-pre-line text-xs leading-relaxed text-foreground">
            {gp.announcement}
          </p>
        </section>
      )}

      <div className="grid gap-5 lg:grid-cols-12">
        <div className="space-y-4 lg:col-span-7">
          {isAdmin && (
            <section
              data-entity-note-section=""
              className="rounded-card border border-border bg-card p-4"
            >
              <div className="mb-2 flex items-center justify-between gap-2">
                <span className="text-xs font-semibold text-foreground">{entitiesText.note}</span>
                <span className="text-[11px] text-faint tabular">
                  {noteDraft.status === "saving" ? (
                    entitiesText.noteSaving
                  ) : noteDraft.status === "saved" ? (
                    entitiesText.noteSaved
                  ) : detail.noteUpdatedAt ? (
                    <Timestamp value={detail.noteUpdatedAt} />
                  ) : null}
                </span>
              </div>

              {editingNote ? (
                <div className="space-y-2">
                  <textarea
                    value={noteDraft.value}
                    onChange={(e) => noteDraft.updateDraft(e.target.value)}
                    onBlur={() => {
                      void noteDraft.commit();
                      setEditingNote(false);
                    }}
                    onKeyDown={(e) => {
                      if ((e.metaKey || e.ctrlKey) && e.key === "Enter") {
                        e.preventDefault();
                        void noteDraft.commit();
                        setEditingNote(false);
                      } else if (e.key === "Escape") {
                        e.preventDefault();
                        e.stopPropagation();
                        noteDraft.discard();
                        setEditingNote(false);
                      }
                    }}
                    aria-label={entitiesText.note}
                    rows={4}
                    autoFocus
                    placeholder={entitiesText.notePlaceholder}
                    className="w-full rounded-control border border-input bg-background p-2.5 text-xs leading-relaxed text-foreground outline-none focus:border-ring"
                  />
                  <div className="flex items-center justify-end gap-2">
                    <button
                      type="button"
                      onMouseDown={(e) => e.preventDefault()}
                      onClick={() => {
                        noteDraft.discard();
                        setEditingNote(false);
                      }}
                      className="h-7 rounded-control border border-border px-2.5 text-xs text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
                    >
                      {entitiesText.discard}
                    </button>
                    <button
                      type="button"
                      onMouseDown={(e) => e.preventDefault()}
                      onClick={() => {
                        void noteDraft.commit();
                        setEditingNote(false);
                      }}
                      className="h-7 rounded-control bg-primary px-3 text-xs font-medium text-primary-foreground transition-opacity hover:opacity-90"
                    >
                      {entitiesText.save}
                    </button>
                  </div>
                </div>
              ) : (
                <button
                  type="button"
                  onClick={() => setEditingNote(true)}
                  className="block w-full rounded-control px-2 py-1.5 -mx-2 text-left transition-colors hover:bg-hover"
                >
                  {noteDraft.value ? (
                    <p className="whitespace-pre-line text-[13px] leading-relaxed text-foreground">
                      {noteDraft.value}
                    </p>
                  ) : (
                    <span className="text-xs text-faint">{entitiesText.clickToAddNote}</span>
                  )}
                </button>
              )}
            </section>
          )}

          <section
            data-entity-basic-profile=""
            className="rounded-card border border-border bg-card p-4"
          >
            <div className="mb-3 flex items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <span className="text-xs font-semibold text-foreground">
                  {entitiesText.basicProfile}
                </span>
                {isMultiAccount && scope === "all" && (
                  <span className="text-[11px] text-faint">
                    {formatMessage(entitiesText.aggregatedAccountsCount, {
                      count: detail.person?.accounts.length ?? 0,
                    })}
                  </span>
                )}
              </div>
              {canEditProfileOverrides && !editingProfile && (
                <button
                  type="button"
                  onClick={() => {
                    const snap = buildProfileDraft(activeAccount);
                    setInitialProfileDraft(snap);
                    setProfileDraft(snap);
                    setEditingProfile(true);
                  }}
                  className="inline-flex h-6 items-center gap-1 rounded-control border border-border px-2 text-[11px] text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
                >
                  <Pencil className="size-3" aria-hidden />
                  <span>{entitiesText.editProfileFields}</span>
                </button>
              )}
            </div>

            {editingProfile && canEditProfileOverrides ? (
              <form
                onSubmit={(e) => {
                  e.preventDefault();
                  handleSaveProfileOverrides();
                }}
                className="space-y-3 text-xs"
              >
                <div className="grid gap-2.5 sm:grid-cols-2">
                  <label className="grid gap-1">
                    <span className="text-[11px] text-muted-foreground">{entitiesText.remark}</span>
                    <input
                      value={profileDraft.remark}
                      onChange={(e) => setProfileDraft((p) => ({ ...p, remark: e.target.value }))}
                      className="h-7 rounded-control border border-input bg-background px-2 text-xs outline-none focus:border-ring"
                    />
                  </label>
                  <label className="grid gap-1">
                    <span className="text-[11px] text-muted-foreground">{entitiesText.gender}</span>
                    <select
                      value={profileDraft.gender}
                      onChange={(e) => setProfileDraft((p) => ({ ...p, gender: e.target.value }))}
                      className="h-7 rounded-control border border-input bg-background px-2 text-xs outline-none focus:border-ring"
                    >
                      <option value="">—</option>
                      <option value="male">{entitiesText.genderMale}</option>
                      <option value="female">{entitiesText.genderFemale}</option>
                    </select>
                  </label>
                  <label className="grid gap-1">
                    <span className="text-[11px] text-muted-foreground">{entitiesText.company}</span>
                    <input
                      value={profileDraft.company}
                      onChange={(e) => setProfileDraft((p) => ({ ...p, company: e.target.value }))}
                      className="h-7 rounded-control border border-input bg-background px-2 text-xs outline-none focus:border-ring"
                    />
                  </label>
                  <label className="grid gap-1">
                    <span className="text-[11px] text-muted-foreground">{entitiesText.department}</span>
                    <input
                      value={profileDraft.department}
                      onChange={(e) =>
                        setProfileDraft((p) => ({ ...p, department: e.target.value }))
                      }
                      className="h-7 rounded-control border border-input bg-background px-2 text-xs outline-none focus:border-ring"
                    />
                  </label>
                  <label className="grid gap-1">
                    <span className="text-[11px] text-muted-foreground">{entitiesText.job}</span>
                    <input
                      value={profileDraft.job}
                      onChange={(e) => setProfileDraft((p) => ({ ...p, job: e.target.value }))}
                      className="h-7 rounded-control border border-input bg-background px-2 text-xs outline-none focus:border-ring"
                    />
                  </label>
                  <label className="grid gap-1">
                    <span className="text-[11px] text-muted-foreground">{entitiesText.phones}</span>
                    <input
                      value={profileDraft.phones}
                      onChange={(e) => setProfileDraft((p) => ({ ...p, phones: e.target.value }))}
                      className="h-7 rounded-control border border-input bg-background px-2 text-xs outline-none focus:border-ring"
                    />
                  </label>
                  <label className="grid gap-1">
                    <span className="text-[11px] text-muted-foreground">{entitiesText.emails}</span>
                    <input
                      value={profileDraft.emails}
                      onChange={(e) => setProfileDraft((p) => ({ ...p, emails: e.target.value }))}
                      className="h-7 rounded-control border border-input bg-background px-2 text-xs outline-none focus:border-ring"
                    />
                  </label>
                  <label className="grid gap-1">
                    <span className="text-[11px] text-muted-foreground">{entitiesText.city}</span>
                    <input
                      value={profileDraft.city}
                      onChange={(e) => setProfileDraft((p) => ({ ...p, city: e.target.value }))}
                      className="h-7 rounded-control border border-input bg-background px-2 text-xs outline-none focus:border-ring"
                    />
                  </label>
                  <label className="grid gap-1">
                    <span className="text-[11px] text-muted-foreground">{entitiesText.province}</span>
                    <input
                      value={profileDraft.province}
                      onChange={(e) =>
                        setProfileDraft((p) => ({ ...p, province: e.target.value }))
                      }
                      className="h-7 rounded-control border border-input bg-background px-2 text-xs outline-none focus:border-ring"
                    />
                  </label>
                  <label className="grid gap-1">
                    <span className="text-[11px] text-muted-foreground">{entitiesText.country}</span>
                    <input
                      value={profileDraft.country}
                      onChange={(e) => setProfileDraft((p) => ({ ...p, country: e.target.value }))}
                      className="h-7 rounded-control border border-input bg-background px-2 text-xs outline-none focus:border-ring"
                    />
                  </label>
                  <label className="grid gap-1 sm:col-span-2">
                    <span className="text-[11px] text-muted-foreground">{entitiesText.signature}</span>
                    <input
                      value={profileDraft.signature}
                      onChange={(e) =>
                        setProfileDraft((p) => ({ ...p, signature: e.target.value }))
                      }
                      className="h-7 rounded-control border border-input bg-background px-2 text-xs outline-none focus:border-ring"
                    />
                  </label>
                  <label className="grid gap-1 sm:col-span-2">
                    <span className="text-[11px] text-muted-foreground">
                      {entitiesText.remarkDescription}
                    </span>
                    <input
                      value={profileDraft.remarkDescription}
                      onChange={(e) =>
                        setProfileDraft((p) => ({ ...p, remarkDescription: e.target.value }))
                      }
                      className="h-7 rounded-control border border-input bg-background px-2 text-xs outline-none focus:border-ring"
                    />
                  </label>
                </div>

                <div className="flex items-center justify-end gap-2">
                  <button
                    type="button"
                    onClick={() => setEditingProfile(false)}
                    className="h-7 rounded-control border border-border px-2.5 text-xs text-muted-foreground hover:bg-hover hover:text-foreground"
                  >
                    {entitiesText.cancel}
                  </button>
                  <button
                    type="submit"
                    disabled={overrideMutation.isPending}
                    className="h-7 rounded-control bg-primary px-3 text-xs font-medium text-primary-foreground hover:opacity-90 disabled:opacity-50"
                  >
                    {entitiesText.save}
                  </button>
                </div>
              </form>
            ) : isGroup ? (
              <dl className="divide-y divide-border-subtle text-xs">
                <ProfileRow label={entitiesText.channel}>
                  <span className="inline-flex items-center gap-1.5 text-foreground">
                    <ChannelIcon type={channelObj?.type ?? ""} icon={channelObj?.icon} size={13} tone="tinted" />
                    <span>{channelName(detail.channelID)}</span>
                  </span>
                </ProfileRow>
                {gp?.ownerName && (
                  <ProfileRow label={entitiesText.groupOwner}>
                    {gp.ownerURI ? (
                      <button
                        type="button"
                        onClick={() => onJumpEntity(gp.ownerURI!)}
                        className="inline-flex items-center gap-1 font-medium text-foreground hover:underline"
                      >
                        <span>{gp.ownerName}</span>
                        <ArrowUpRight className="size-3 text-muted-foreground" aria-hidden />
                      </button>
                    ) : (
                      <span className="text-foreground">{gp.ownerName}</span>
                    )}
                  </ProfileRow>
                )}
                {typeof gp?.memberCount === "number" && (
                  <ProfileRow label={entitiesText.metricMembers}>
                    <span className="text-foreground tabular">
                      {formatMessage(entitiesText.membersCountShort, { count: gp.memberCount })}
                    </span>
                  </ProfileRow>
                )}
                {gp?.remark && gp.remark !== detail.name && (
                  <ProfileRow label={entitiesText.remark}>
                    <span className="text-foreground">{gp.remark}</span>
                  </ProfileRow>
                )}
                <ProfileRow label={entitiesText.groupId}>
                  <CopyableChip value={detail.sourceID} icon={<Hash className="size-3" aria-hidden />} />
                </ProfileRow>
              </dl>
            ) : (
              <dl className="divide-y divide-border-subtle text-xs">
                <ProfileRow label={entitiesText.account}>
                  <div className="flex flex-wrap gap-1.5">
                    {detail.accounts && detail.accounts.length > 0 && scope === "all" ? (
                      detail.accounts.map((acc) => (
                        <CopyableChip
                          key={acc.identityURI}
                          value={acc.alias || acc.sourceID}
                          icon={<ChannelIcon type={acc.channelType} icon={channelIcon(acc.channelID)} size={11} tone="tinted" />}
                        />
                      ))
                    ) : (
                      <CopyableChip
                        value={activeAccount?.alias || detail.sourceID}
                        icon={<Hash className="size-3" aria-hidden />}
                      />
                    )}
                  </div>
                </ProfileRow>

                {displayRemarks.length > 0 && (
                  <ProfileRow
                    label={entitiesText.remark}
                    overridden={canEditProfileOverrides && overriddenSet.has("remark")}
                    onRestore={() => restoreField({ remark: "" })}
                  >
                    {displayRemarks.length === 1 ? (
                      <span className="text-foreground">{displayRemarks[0]}</span>
                    ) : (
                      <div className="space-y-1">
                        {displayRemarks.map((remark) => (
                          <div key={remark} className="text-foreground">
                            {remark}
                          </div>
                        ))}
                      </div>
                    )}
                  </ProfileRow>
                )}

                {displayNickNames.length > 0 && (
                  <ProfileRow label={entitiesText.nickName}>
                    <span className="text-foreground">{displayNickNames.join(" · ")}</span>
                  </ProfileRow>
                )}

                {displayPhones.length > 0 && (
                  <ProfileRow
                    label={entitiesText.phones}
                    overridden={canEditProfileOverrides && overriddenSet.has("phones")}
                    onRestore={() => restoreField({ phones: [] })}
                  >
                    <div className="flex flex-wrap gap-1.5">
                      {displayPhones.map((phone) => (
                        <CopyableChip
                          key={phone}
                          value={phone}
                          icon={<Phone className="size-3" aria-hidden />}
                        />
                      ))}
                    </div>
                  </ProfileRow>
                )}

                {displayEmails.length > 0 && (
                  <ProfileRow
                    label={entitiesText.emails}
                    overridden={canEditProfileOverrides && overriddenSet.has("emails")}
                    onRestore={() => restoreField({ emails: [] })}
                  >
                    <div className="flex flex-wrap gap-1.5">
                      {displayEmails.map((email) => (
                        <CopyableChip
                          key={email}
                          value={email}
                          icon={<Mail className="size-3" aria-hidden />}
                        />
                      ))}
                    </div>
                  </ProfileRow>
                )}

                {displayOrgLines.length > 0 && (
                  <ProfileRow
                    label={entitiesText.companyAndTitle}
                    overridden={
                      canEditProfileOverrides &&
                      (overriddenSet.has("company") ||
                        overriddenSet.has("department") ||
                        overriddenSet.has("job"))
                    }
                    onRestore={() => restoreField({ company: "", department: "", job: "" })}
                  >
                    {displayOrgLines.length === 1 ? (
                      <span className="text-foreground">{displayOrgLines[0]}</span>
                    ) : (
                      <div className="space-y-1">
                        {displayOrgLines.map((line) => (
                          <div key={line} className="text-foreground">
                            {line}
                          </div>
                        ))}
                      </div>
                    )}
                  </ProfileRow>
                )}

                {displayEnterprises.length > 0 && (
                  <ProfileRow label={entitiesText.enterprise}>
                    <span className="text-foreground">{displayEnterprises.join(" / ")}</span>
                  </ProfileRow>
                )}

                {(genderLabel || displayLocationLines.length > 0) && (
                  <ProfileRow
                    label={entitiesText.region}
                    overridden={
                      canEditProfileOverrides &&
                      (overriddenSet.has("gender") ||
                        overriddenSet.has("country") ||
                        overriddenSet.has("province") ||
                        overriddenSet.has("city"))
                    }
                    onRestore={() =>
                      restoreField({ gender: "", country: "", province: "", city: "" })
                    }
                  >
                    {displayLocationLines.length <= 1 ? (
                      <span className="text-foreground">
                        {[genderLabel, displayLocationLines[0]].filter(Boolean).join(" · ")}
                      </span>
                    ) : (
                      <div className="space-y-1">
                        {genderLabel && <div className="text-foreground">{genderLabel}</div>}
                        {displayLocationLines.map((line) => (
                          <div key={line} className="text-foreground">
                            {line}
                          </div>
                        ))}
                      </div>
                    )}
                  </ProfileRow>
                )}

                {displaySignatures.length > 0 && (
                  <ProfileRow
                    label={entitiesText.signature}
                    overridden={canEditProfileOverrides && overriddenSet.has("signature")}
                    onRestore={() => restoreField({ signature: "" })}
                  >
                    {displaySignatures.length === 1 ? (
                      <span className="leading-relaxed text-foreground">
                        {displaySignatures[0]}
                      </span>
                    ) : (
                      <div className="space-y-1 leading-relaxed">
                        {displaySignatures.map((sig) => (
                          <div key={sig} className="text-foreground">
                            {sig}
                          </div>
                        ))}
                      </div>
                    )}
                  </ProfileRow>
                )}

                {displayRemarkDescs.length > 0 && (
                  <ProfileRow
                    label={entitiesText.remarkDescription}
                    overridden={canEditProfileOverrides && overriddenSet.has("remarkDescription")}
                    onRestore={() => restoreField({ remarkDescription: "" })}
                  >
                    {displayRemarkDescs.length === 1 ? (
                      <span className="leading-relaxed text-foreground">
                        {displayRemarkDescs[0]}
                      </span>
                    ) : (
                      <div className="space-y-1 leading-relaxed">
                        {displayRemarkDescs.map((desc) => (
                          <div key={desc} className="text-foreground">
                            {desc}
                          </div>
                        ))}
                      </div>
                    )}
                  </ProfileRow>
                )}
              </dl>
            )}
          </section>

          {!isGroup && (
            <section
              data-entity-accounts-section=""
              className="rounded-card border border-border bg-card p-4"
            >
              <div className="mb-3 flex items-center justify-between gap-2">
                <h3 className="text-xs font-semibold text-foreground tabular">
                  {formatMessage(entitiesText.accountsSection, {
                    count: detail.person?.accounts.length ?? 1,
                  })}
                </h3>
                {isAdmin && (
                  <button
                    type="button"
                    onClick={() => setLinkPickerOpen((v) => !v)}
                    className="inline-flex h-6 items-center gap-1 rounded-control border border-border px-2 text-[11px] text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
                  >
                    <UserPlus className="size-3" aria-hidden />
                    <span>{linkPickerOpen ? entitiesText.cancel : entitiesText.linkAccount}</span>
                  </button>
                )}
              </div>

              {detail.person && detail.person.accounts.length >= 2 ? (
                <div className="divide-y divide-border-subtle rounded-control border border-border-subtle">
                  {detail.person.accounts.map((acc) => {
                    const accProfile = detail.accounts?.find(
                      (item) => item.identityURI === acc.identityURI,
                    );
                    return (
                      <div
                        key={acc.identityURI}
                        className="flex flex-wrap items-center justify-between gap-2 px-3 py-2.5 text-xs"
                      >
                        <div className="flex min-w-0 items-center gap-2.5">
                          <ChannelIcon
                            type={acc.channelType ?? accProfile?.channelType ?? ""}
                            icon={channelIcon(acc.channelID)}
                            size={14}
                            tone="tinted"
                          />
                          <div className="min-w-0">
                            <div className="truncate font-medium text-foreground">
                              {channelName(acc.channelID, accProfile?.channelName)}
                            </div>
                            <div className="truncate text-[11px] text-muted-foreground">
                              {[
                                acc.name,
                                accProfile?.nickName && accProfile.nickName !== acc.name
                                  ? accProfile.nickName
                                  : undefined,
                                accProfile?.alias,
                              ]
                                .filter(Boolean)
                                .join(" · ")}
                            </div>
                          </div>
                        </div>
                        <div className="flex items-center gap-1.5">
                          <button
                            type="button"
                            onClick={() => onSelectAccountScope(acc.identityURI)}
                            className="rounded-control border border-border bg-background px-2 py-1 text-[11px] text-foreground transition-colors hover:bg-hover"
                          >
                            {entitiesText.viewThisAccountOnly}
                          </button>
                          {isAdmin && (
                            <button
                              type="button"
                              disabled={unlinkMutation.isPending}
                              onClick={() => unlinkMutation.mutate(acc.identityURI)}
                              className="inline-flex items-center gap-1 rounded-control border border-border px-2 py-1 text-[11px] text-muted-foreground transition-colors hover:bg-hover hover:text-destructive disabled:opacity-50"
                            >
                              <Unlink className="size-3" aria-hidden />
                              <span>{entitiesText.unlinkAccount}</span>
                            </button>
                          )}
                        </div>
                      </div>
                    );
                  })}
                </div>
              ) : (
                <div className="flex items-center gap-2 rounded-control border border-border-subtle bg-muted/15 px-3 py-2.5 text-xs text-muted-foreground">
                  <ChannelIcon
                    type={activeAccount?.channelType ?? channelObj?.type ?? ""}
                    icon={channelIcon(activeAccount?.channelID ?? detail.channelID)}
                    size={13}
                    tone="tinted"
                  />
                  <span>{channelName(detail.channelID, activeAccount?.channelName || detail.channelName)}</span>
                  <span className="truncate font-mono text-[11px]">
                    · {activeAccount?.alias || detail.sourceID}
                  </span>
                </div>
              )}

              {isAdmin && linkPickerOpen && (
                <div className="mt-3 space-y-2 rounded-control border border-border bg-muted/20 p-2.5">
                  <input
                    value={linkSearch}
                    onChange={(e) => setLinkSearch(e.target.value)}
                    placeholder={entitiesText.searchContactsToLink}
                    aria-label={entitiesText.searchContactsToLink}
                    autoFocus
                    className="h-7 w-full rounded-control border border-input bg-background px-2 text-xs outline-none focus:border-ring"
                  />
                  {linkCandidates.length === 0 ? (
                    <p className="px-1 text-xs text-muted-foreground">
                      {entitiesText.noLinkableContacts}
                    </p>
                  ) : (
                    <div className="max-h-40 space-y-1 overflow-y-auto">
                      {linkCandidates.map((cand) => (
                        <div
                          key={cand.identityURI}
                          className="flex items-center justify-between gap-2 rounded-control px-2 py-1.5 text-xs hover:bg-hover"
                        >
                          <div className="flex min-w-0 items-center gap-2">
                            <SourceAvatar
                              channelID={cand.channelID}
                              contactID={cand.sourceID}
                              name={cand.name || cand.sourceID}
                              id={cand.identityURI}
                              avatarURL={cand.avatarURL}
                              size={22}
                              prefetched
                            />
                            <div className="min-w-0">
                              <div className="truncate font-medium text-foreground">
                                {cand.name || cand.sourceID}
                              </div>
                              <div className="truncate text-[11px] text-muted-foreground">
                                {channelName(cand.channelID)}
                              </div>
                            </div>
                          </div>
                          <button
                            type="button"
                            disabled={linkMutation.isPending}
                            onClick={() =>
                              linkMutation.mutate([detail.identityURI, cand.identityURI])
                            }
                            className="h-6 shrink-0 rounded-control bg-primary px-2 text-[11px] font-medium text-primary-foreground hover:opacity-90 disabled:opacity-50"
                          >
                            {entitiesText.linkAccount}
                          </button>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              )}

              {pendingSuggestions.length > 0 && (
                <div className="mt-4 space-y-2 border-t border-border-subtle pt-3">
                  <div className="flex items-center gap-1.5 text-xs font-medium text-foreground">
                    <GitMerge className="size-3.5 text-warning" aria-hidden />
                    <span>{entitiesText.mergeSuggestions}</span>
                  </div>
                  {pendingSuggestions.map((s) => {
                    const other =
                      s.accounts.find((acc) => !currentAccountSet.has(acc.identityURI)) ??
                      s.accounts[1];
                    if (!other) return null;
                    const reasonLabel = mergeReasonText(s.reason, s.matchedValue);
                    return (
                      <div
                        key={`${other.identityURI}:${s.reason}`}
                        className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-border bg-muted/20 px-3 py-2.5 text-xs"
                      >
                        <div className="flex min-w-0 items-center gap-2.5">
                          <SourceAvatar
                            channelID={other.channelID}
                            contactID={other.sourceID}
                            name={other.name || other.sourceID}
                            id={other.identityURI}
                            avatarURL={other.avatarURL}
                            size={26}
                            prefetched
                          />
                          <div className="min-w-0">
                            <div className="truncate font-medium text-foreground">
                              {other.name || other.sourceID} · {channelName(other.channelID)}
                            </div>
                            <div className="text-[11px] text-muted-foreground">{reasonLabel}</div>
                          </div>
                        </div>
                        <div className="flex items-center gap-1.5">
                          <button
                            type="button"
                            disabled={dismissMutation.isPending}
                            onClick={() =>
                              dismissMutation.mutate({
                                uriA: detail.identityURI,
                                uriB: other.identityURI,
                                reason: reasonLabel,
                              })
                            }
                            className="inline-flex h-7 items-center gap-1 rounded-control border border-border bg-background px-2 text-[11px] text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
                          >
                            <Ban className="size-3" aria-hidden />
                            <span>{entitiesText.notSamePerson}</span>
                          </button>
                          <button
                            type="button"
                            disabled={linkMutation.isPending}
                            onClick={() =>
                              linkMutation.mutate([detail.identityURI, other.identityURI])
                            }
                            className="inline-flex h-7 items-center gap-1 rounded-control bg-primary px-2.5 text-[11px] font-medium text-primary-foreground transition-opacity hover:opacity-90"
                          >
                            <Check className="size-3" aria-hidden />
                            <span>{entitiesText.mergeConfirm}</span>
                          </button>
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}

              {dismissedPairs.length > 0 && (
                <div className="mt-3 space-y-1.5 border-t border-border-subtle pt-3">
                  <div className="text-[11px] font-medium text-muted-foreground">
                    {formatMessage(entitiesText.dismissedHeading, { count: dismissedPairs.length })}
                  </div>
                  {dismissedPairs.map((pair) => {
                    const otherURI =
                      pair.uriA === detail.identityURI ? pair.uriB : pair.uriA;
                    return (
                      <div
                        key={`${pair.uriA}::${pair.uriB}`}
                        className="flex items-center justify-between gap-2 rounded-control bg-muted/20 px-2.5 py-1.5 text-[11px] text-muted-foreground"
                      >
                        <span className="truncate">≠ {otherURI}</span>
                        <button
                          type="button"
                          disabled={undoDismissMutation.isPending}
                          onClick={() =>
                            undoDismissMutation.mutate({ uriA: pair.uriA, uriB: pair.uriB })
                          }
                          className="inline-flex shrink-0 items-center gap-1 text-foreground hover:underline"
                        >
                          <RotateCcw className="size-3" aria-hidden />
                          <span>{entitiesText.mergeUndoDismiss}</span>
                        </button>
                      </div>
                    );
                  })}
                </div>
              )}
            </section>
          )}

          <EntityDetailPanels
            identityURI={detail.identityURI}
            source={pluginSource}
            channelID={detail.channelID}
            channelType={channelObj?.type ?? activeAccount?.channelType ?? ""}
          />
        </div>

        <div className="space-y-4 lg:col-span-5">
          <section className="rounded-card border border-border bg-card p-4">
            <div className="mb-2.5 flex items-center justify-between">
              <span className="text-xs font-semibold text-foreground">
                {entitiesText.recentMessages}
              </span>
              {recentMessages.length > 0 && (
                <button
                  type="button"
                  onClick={() => onSelectTab("messages")}
                  className="text-[11px] text-muted-foreground transition-colors hover:text-foreground"
                >
                  {entitiesText.viewAll} →
                </button>
              )}
            </div>
            {recentMessagesLoading && recentMessages.length === 0 ? (
              <div className="space-y-2 py-1" data-recent-messages-skeleton="">
                <Skeleton className="h-11" />
                <Skeleton className="h-11" />
                <Skeleton className="h-11" />
              </div>
            ) : recentMessagesError && recentMessages.length === 0 ? (
              <LoadError
                resource="messages"
                error={recentMessagesError}
                onRetry={() => onRetryRecentMessages?.()}
              />
            ) : recentMessages.length === 0 ? (
              <div className="py-4 text-center text-xs text-faint">
                {entitiesText.noRecentMessages}
              </div>
            ) : (
              <div className="divide-y divide-border-subtle">
                {recentMessages.slice(0, 3).map((msg) => (
                  <button
                    key={`${msg.channelID}:${msg.sessionID}:${msg.messageID}`}
                    type="button"
                    onClick={() => {
                      if (evidencePeek.available && msg.messageURI) {
                        evidencePeek.openEvidence(msg.messageURI);
                      }
                    }}
                    className="block w-full py-2.5 text-left transition-colors first:pt-0 last:pb-0 hover:opacity-80"
                  >
                    <div className="mb-1 flex items-center justify-between gap-2 text-[11px] text-muted-foreground">
                      <span className="flex min-w-0 items-center gap-1 font-medium text-foreground/85">
                        <ChannelIcon type={msg.channelType} icon={channelIcon(msg.channelID)} size={11} tone="tinted" />
                        <span className="truncate">{msg.sessionName || msg.sessionID}</span>
                      </span>
                      <span className="shrink-0 tabular">
                        <Timestamp value={msg.time} />
                      </span>
                    </div>
                    <p className="line-clamp-2 text-xs leading-relaxed text-muted-foreground">
                      {msg.content}
                    </p>
                  </button>
                ))}
              </div>
            )}
          </section>

          {!isGroup && (
            <section className="rounded-card border border-border bg-card p-4">
              <div className="mb-2.5 flex items-center justify-between">
                <span className="text-xs font-semibold text-foreground">
                  {entitiesText.activeGroups}
                </span>
                {sharedGroupsTotal > 0 && (
                  <button
                    type="button"
                    onClick={() => onSelectTab("relations")}
                    className="text-[11px] text-muted-foreground transition-colors hover:text-foreground"
                  >
                    {entitiesText.viewAll} {sharedGroupsTotal} →
                  </button>
                )}
              </div>
              {sharedGroupsLoading && sharedGroups.length === 0 ? (
                <div className="space-y-2 py-1">
                  <Skeleton className="h-7" />
                  <Skeleton className="h-7" />
                </div>
              ) : sharedGroupsError && sharedGroups.length === 0 ? (
                <LoadError
                  resource="groups"
                  error={sharedGroupsError}
                  onRetry={() => onRetrySharedGroups?.()}
                />
              ) : sharedGroups.length === 0 ? (
                <div className="py-4 text-center text-xs text-faint">
                  {entitiesText.noSharedGroups}
                </div>
              ) : (
                <div className="space-y-1">
                  {sharedGroups.slice(0, 4).map((group) => (
                    <button
                      key={group.groupURI}
                      type="button"
                      onClick={() => onJumpEntity(group.groupURI)}
                      className="flex w-full items-center gap-2 rounded-control px-2 py-1.5 -mx-2 text-left text-xs transition-colors hover:bg-hover"
                    >
                      <ChannelIcon type={group.channelType} icon={channelIcon(group.channelID)} size={13} tone="tinted" />
                      <span className="min-w-0 flex-1 truncate font-medium text-foreground">
                        {group.groupName || group.groupID}
                      </span>
                      {typeof group.memberCount === "number" && (
                        <span className="shrink-0 text-[11px] text-faint tabular">
                          {formatMessage(entitiesText.membersCountShort, {
                            count: group.memberCount,
                          })}
                        </span>
                      )}
                    </button>
                  ))}
                </div>
              )}
            </section>
          )}

          {relations.length > 0 && (
            <section className="rounded-card border border-border bg-card p-4">
              <div className="mb-2.5 flex items-center justify-between">
                <span className="text-xs font-semibold text-foreground">
                  {entitiesText.keyRelations}
                </span>
                <button
                  type="button"
                  onClick={() => onSelectTab("relations")}
                  className="text-[11px] text-muted-foreground transition-colors hover:text-foreground"
                >
                  {entitiesText.viewAll} →
                </button>
              </div>
              <div className="space-y-1">
                {relations.slice(0, 4).map((rel) => {
                  const badgeLabel = presetRelationLabel(rel.category, rel.direction, rel.label);
                  return (
                    <button
                      key={rel.relationIDs.join(",")}
                      type="button"
                      onClick={() => onJumpEntity(rel.peer.identityURI)}
                      className="flex w-full items-center gap-2 rounded-control px-2 py-1.5 -mx-2 text-left text-xs transition-colors hover:bg-hover"
                    >
                      <SourceAvatar
                        channelID={rel.peer.channelID}
                        contactID={rel.peer.kind === "contact" ? rel.peer.sourceID : undefined}
                        groupID={rel.peer.kind === "group" ? rel.peer.sourceID : undefined}
                        name={rel.peer.name || rel.peer.sourceID}
                        id={rel.peer.identityURI}
                        avatarURL={rel.peer.avatarURL}
                        size={20}
                        prefetched
                      />
                      <span className="min-w-0 flex-1 truncate font-medium text-foreground">
                        {rel.peer.name || rel.peer.sourceID}
                      </span>
                      {badgeLabel && (
                        <span
                          className={cn(
                            "shrink-0 rounded-chip px-1.5 py-0.5 text-[10px] font-medium",
                            optionClasses[7],
                          )}
                        >
                          {badgeLabel}
                        </span>
                      )}
                    </button>
                  );
                })}
              </div>
            </section>
          )}
        </div>
      </div>
    </div>
  );
}
