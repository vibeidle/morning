import { Table, Td, Th } from "@/components/common";
import { useRemotesCopy } from "@/components/remotes/connect-device-dialog";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogFooter, DialogHeader } from "@/components/ui/dialog";

/** ImpactMatrixDialog displays the complete side-by-side impact matrix across offline, disconnect, disable, and removal actions. */
export function ImpactMatrixDialog({
  open,
  onOpenChange,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const copy = useRemotesCopy();
  const rows: readonly [string, string, string, string, string, string, string][] = [
    [copy.impactRowCreds, copy.impactValKept, copy.impactValKept, copy.impactValKept, copy.impactValKept, copy.impactValDeleted, copy.impactValDeleted],
    [copy.impactRowAutoReconnect, copy.impactValYes, copy.impactValNo, copy.impactValUnaffected, copy.impactValUnaffected, copy.impactValNo, copy.impactValNo],
    [copy.impactRowSidebar, copy.impactValShowOffline, copy.impactValShowOffline, copy.impactValRemoved, copy.impactValRemoved, copy.impactValRemoved, copy.impactValRemoved],
    [copy.impactRowCache, copy.impactValKept, copy.impactValKept, copy.impactValHidden, copy.impactValDeleted, copy.impactValDeleted, copy.impactValDeleted],
    [copy.impactRowL2, copy.impactValNormal, copy.impactValNormal, copy.impactValArchived, copy.impactValArchived, copy.impactValArchived, copy.impactValRecordsDeleted],
    [copy.impactRowHistory, copy.impactValTempUnreadable, copy.impactValTempUnreadable, copy.impactValUnreadable, copy.impactValUnreadable, copy.impactValUnreadable, copy.impactValUnreadable],
    [copy.impactRowAuto, copy.impactValNoNewMsgs, copy.impactValNoNewMsgs, copy.impactValSourceUnavailable, copy.impactValSourceUnavailable, copy.impactValSourceUnavailable, copy.impactValSourceUnavailable],
    [copy.impactRowDocs, copy.impactValKept, copy.impactValKept, copy.impactValKept, copy.impactValKept, copy.impactValKept, copy.impactValKept],
    [copy.impactRowRestore, copy.impactValYes, copy.impactValYes, copy.impactValYes, copy.impactValYes, copy.impactValYes, copy.impactValNo],
  ];

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent wide className="max-w-4xl">
        <DialogHeader title={copy.impactMatrixTitle} />
        <Table>
          <thead>
            <tr>
              <Th>{copy.impactColAction}</Th>
              <Th>{copy.impactColOffline}</Th>
              <Th>{copy.impactColDisconnect}</Th>
              <Th>{copy.impactColDisable}</Th>
              <Th>{copy.impactColDisablePurge}</Th>
              <Th>{copy.impactColRemoveStd}</Th>
              <Th>{copy.impactColRemoveDeep}</Th>
            </tr>
          </thead>
          <tbody>
            {rows.map(([label, ...values]) => (
              <tr key={label}>
                <Td className="font-medium whitespace-nowrap text-foreground">{label}</Td>
                {values.map((val, idx) => (
                  <Td key={idx} className="text-xs whitespace-nowrap text-muted-foreground">{val}</Td>
                ))}
              </tr>
            ))}
          </tbody>
        </Table>
        <DialogFooter>
          <Button type="button" onClick={() => onOpenChange(false)}>{copy.close}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
