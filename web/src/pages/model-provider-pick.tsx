import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useMemo } from "react";
import { ProviderPresetPicker, useModelsText } from "@/components/settings/models-panel";
import { SettingsDedicatedFormPage } from "@/components/settings/settings-page-layout";
import { Button } from "@/components/ui/button";
import { LoadError, Skeleton } from "@/components/ui/display";
import { modelPresetsQuery, modelProvidersQuery } from "@/lib/models";
import { formatMessage } from "@/locales/format-message";
import { useLocale } from "@/locales/runtime";
import { shellText } from "@/locales/workspace";

export default function ModelProviderPickPage() {
  useLocale();
  const t = useModelsText();
  const navigate = useNavigate();
  const presets = useQuery(modelPresetsQuery());
  const providers = useQuery(modelProvidersQuery());

  const existingPresetIDs = useMemo(
    () => new Set((providers.data ?? []).map((p) => p.preset)),
    [providers.data],
  );

  return (
    <SettingsDedicatedFormPage
      title={t.addProvider}
      crumbs={[{ label: shellText("ShellModels"), link: { to: "/ai/models" } }]}
      footerLeft={<span>{formatMessage(t.stepOfTwo, { step: 1 })}</span>}
      footerRight={
        <Button type="button" variant="outline" onClick={() => void navigate({ to: "/ai/models" })}>
          {t.cancel}
        </Button>
      }
    >
      {presets.error ? (
        <LoadError resource="providers" error={presets.error} onRetry={() => void presets.refetch()} />
      ) : presets.isPending ? (
        <div className="grid gap-4">
          <Skeleton className="h-9 w-full" />
          <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
            <Skeleton className="h-10" />
            <Skeleton className="h-10" />
            <Skeleton className="h-10" />
            <Skeleton className="h-10" />
          </div>
        </div>
      ) : (
        <ProviderPresetPicker
          presets={presets.data ?? []}
          existingPresetIDs={existingPresetIDs}
          onSelectPreset={(presetID) =>
            void navigate({ to: "/ai/models/new/$preset", params: { preset: presetID }, search: {} })
          }
          onSelectCustom={() =>
            void navigate({ to: "/ai/models/new/$preset", params: { preset: "custom" }, search: {} })
          }
        />
      )}
    </SettingsDedicatedFormPage>
  );
}
