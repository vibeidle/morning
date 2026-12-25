import { useQuery, useQueryClient } from "@tanstack/react-query";
import { lazy, Suspense, useState } from "react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/display";
import { Switch } from "@/components/ui/form";
import { client, errorMessage, unwrap, type Schemas } from "@/lib/api";
import { copyTextToClipboard } from "@/lib/clipboard";
import type { PluginDetail } from "@/lib/plugin-helpers";
import { pluginFilesQuery, pluginKeys } from "@/lib/plugins";
import { formatMessage } from "@/locales/format-message";
import { pt } from "@/locales/plugins";

const Markdown = lazy(() => import("@/components/markdown"));

function SkillCard({
  pluginName,
  versionKey,
  skill,
  onCopySkill,
}: {
  pluginName: string;
  versionKey: string;
  skill: PluginDetail["skills"][number];
  onCopySkill: (skill: PluginDetail["skills"][number]) => void;
}) {
  const queryClient = useQueryClient();
  const [busy, setBusy] = useState(false);

  const fullID = skill.id.includes(".") ? skill.id : `${pluginName}.${skill.id}`;
  const command = `/${fullID}`;

  const fileQuery = useQuery({
    ...pluginFilesQuery(pluginName, skill.file, versionKey),
    enabled: Boolean(skill.file),
  });

  const skillDetailQuery = useQuery({
    queryKey: ["skill-detail", fullID],
    enabled: !skill.file,
    retry: false,
    queryFn: async () =>
      unwrap<Schemas["http.SkillResp"]>(
        client.GET("/api/v1/skills/{id}", { params: { path: { id: fullID } } }),
      ),
  });

  const markdown =
    fileQuery.data?.content ||
    skillDetailQuery.data?.content ||
    skill.description ||
    "";

  const handleToggle = async () => {
    if (busy) return;
    setBusy(true);
    const nextDisabled = !skill.disabled;
    try {
      await unwrap(
        client.PUT("/api/v1/skills/{id}", {
          params: { path: { id: fullID } },
          body: { disabled: nextDisabled },
        }),
      );
      await queryClient.invalidateQueries({ queryKey: pluginKeys.detail(pluginName) });
      toast.success(
        formatMessage(pt(nextDisabled ? "SkillsDisabledToast" : "SkillsEnabledToast"), {
          name: skill.name,
        }),
      );
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="overflow-hidden rounded-card border border-border bg-card">
      <div className="flex flex-wrap items-center gap-3 px-5 py-3.5">
        <div className="flex min-w-[220px] flex-1 flex-wrap items-center gap-2.5">
          <h2 className="text-[15px] font-semibold text-foreground">{skill.name}</h2>
          <button
            type="button"
            title={pt("CopyCommand")}
            onClick={() => {
              void copyTextToClipboard(command)
                .then(() => toast.success(pt("CopiedCommandToast")))
                .catch(() => toast.error(pt("CopyFailed")));
            }}
            className="inline-flex h-5 items-center rounded-[4px] bg-muted px-1.5 font-mono text-xs text-muted-foreground transition-colors hover:text-foreground"
          >
            {command}
          </button>
        </div>

        <div className="flex shrink-0 items-center gap-3.5">
          <Button size="sm" variant="outline" onClick={() => onCopySkill(skill)}>
            {pt("Copy")}
          </Button>
          <Switch
            checked={!skill.disabled}
            disabled={busy}
            aria-label={formatMessage(pt("SkillsEnableLabel"), { name: skill.name })}
            onCheckedChange={() => void handleToggle()}
          />
        </div>
      </div>

      <div className="border-t border-border-subtle p-5 text-sm leading-relaxed text-foreground">
        {fileQuery.isPending && skill.file ? (
          <Skeleton className="h-24" />
        ) : (
          <Suspense fallback={<Skeleton className="h-24" />}>
            <Markdown text={markdown} />
          </Suspense>
        )}
      </div>
    </section>
  );
}

export function DetailSkillsTab({
  detail,
  onCopySkill,
}: {
  detail: PluginDetail;
  onCopySkill: (skill: PluginDetail["skills"][number]) => void;
}) {
  if (detail.skills.length === 0) {
    return (
      <div className="max-w-[800px] rounded-card border border-border bg-card px-4 py-3 text-sm text-muted-foreground">
        {pt("SkillsEmpty")}
      </div>
    );
  }

  const versionKey = `${detail.digest ?? ""}:${detail.epoch ?? ""}`;

  return (
    <div className="grid max-w-[800px] gap-5">
      {detail.skills.map((skill) => (
        <SkillCard
          key={skill.id}
          pluginName={detail.name}
          versionKey={versionKey}
          skill={skill}
          onCopySkill={onCopySkill}
        />
      ))}
    </div>
  );
}
