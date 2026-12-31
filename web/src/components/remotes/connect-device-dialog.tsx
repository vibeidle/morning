import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";
import { ErrorState } from "@/components/ui/display";
import { Field, Input } from "@/components/ui/form";
import { client, unwrap } from "@/lib/api";
import { remoteKeys, type RemoteDevice } from "@/lib/remotes";
import { remotesChinese, remotesEnglish } from "@/locales/remotes";
import { useLocale } from "@/locales/runtime";

export function useRemotesCopy() {
  return useLocale() === "zh-Hans" ? remotesChinese : remotesEnglish;
}

/** RemoteAliasDialog edits the local-only display alias of a remote device. */
export function RemoteAliasDialog({
  remote,
  open,
  onOpenChange,
}: {
  remote: RemoteDevice;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const copy = useRemotesCopy();
  const queryClient = useQueryClient();
  const [alias, setAlias] = useState(remote.alias ?? "");

  const save = useMutation({
    mutationFn: () =>
      unwrap<RemoteDevice>(
        client.PUT("/api/v1/remotes/{ref}", {
          params: { path: { ref: remote.id } },
          body: { alias: alias.trim() },
        }),
      ),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: remoteKeys.list() });
      void queryClient.invalidateQueries({ queryKey: remoteKeys.detail(remote.id) });
      onOpenChange(false);
    },
  });

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <DialogHeader title={copy.aliasTitle} description={copy.aliasHint} />
        <form
          onSubmit={(event) => {
            event.preventDefault();
            save.mutate();
          }}
          className="grid gap-4"
        >
          <Field label={copy.localAlias} hint={copy.aliasValidation}>
            {(props) => <Input {...props} value={alias} onChange={(event) => setAlias(event.target.value)} />}
          </Field>
          {save.error && <ErrorState error={save.error} />}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
              {copy.cancel}
            </Button>
            <Button type="submit" disabled={save.isPending}>
              {copy.saveAlias}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
