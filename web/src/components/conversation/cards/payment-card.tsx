import { ArrowLeftRight, Gift, Receipt, RotateCcw, Wallet } from "lucide-react";
import { useLocale } from "@/locales/runtime";
import { conversationText } from "@/locales/conversation";
import type { Payment, PaymentKind, PaymentStatus } from "@/lib/message-payload";
import { cn } from "@/lib/utils";
import { CardFrame } from "./card-frame";

function paymentKindMeta(kind: PaymentKind) {
  switch (kind) {
    case "red_packet":
      return { Icon: Gift, label: conversationText.paymentRedPacket };
    case "transfer":
      return { Icon: ArrowLeftRight, label: conversationText.paymentTransfer };
    case "request":
      return { Icon: Receipt, label: conversationText.paymentRequest };
    case "refund":
      return { Icon: RotateCcw, label: conversationText.paymentRefund };
    default:
      return { Icon: Wallet, label: conversationText.paymentPayment };
  }
}

function paymentStatusLabel(status?: PaymentStatus): string | undefined {
  switch (status) {
    case "pending":
      return conversationText.paymentPending;
    case "accepted":
      return conversationText.paymentAccepted;
    case "opened":
      return conversationText.paymentOpened;
    case "refunded":
      return conversationText.paymentRefunded;
    case "expired":
      return conversationText.paymentExpired;
    default:
      return undefined;
  }
}

/** PaymentCard renders red packets, transfers, payment requests, and refunds using warm money tokens. */
export function PaymentCard({ payment }: { payment: Payment }) {
  useLocale();
  const { Icon, label } = paymentKindMeta(payment.kind);
  const status = paymentStatusLabel(payment.status);
  const settled = payment.status === "opened" || payment.status === "accepted" || payment.status === "refunded" || payment.status === "expired";
  const amountDisplay = payment.amount
    ? [payment.currency, payment.amount].filter(Boolean).join(" ")
    : undefined;

  return (
    <CardFrame size="S" className={cn("border-border", settled && "opacity-85")}>
      <div className="flex items-center gap-3 bg-money-soft px-3.5 py-3 text-money-foreground">
        <span className="flex size-9 shrink-0 items-center justify-center rounded-control bg-card/70 text-money-foreground">
          <Icon className="size-4" aria-hidden />
        </span>
        <div className="grid min-w-0 flex-1 gap-0.5">
          {amountDisplay ? (
            <span className="truncate text-base font-semibold tabular">{amountDisplay}</span>
          ) : (
            <span className="truncate text-sm font-medium">{payment.note || label}</span>
          )}
          {amountDisplay && payment.note && (
            <span className="line-clamp-2 text-xs opacity-90 wrap-anywhere">{payment.note}</span>
          )}
        </div>
      </div>

      <div className="flex items-center justify-between gap-2 bg-card px-3.5 py-1.5 text-[11px] text-muted-foreground">
        <span>{label}</span>
        {status && <span className="font-medium">{status}</span>}
      </div>
    </CardFrame>
  );
}
