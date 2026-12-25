import { ArrowUpRight, Calendar, CircleChevronDown, Clock, File, Hash, Link, List, MessageSquare, MessagesSquare, Paperclip, SquareCheck, TextAlignStart, Type, UserRound, Users, type LucideIcon } from "lucide-react";
import type { Kind } from "@/lib/workspace-fields";

const icons: Record<Kind, LucideIcon> = {
  text: TextAlignStart,
  number: Hash,
  checkbox: SquareCheck,
  date: Calendar,
  select: CircleChevronDown,
  multiSelect: List,
  url: Link,
  file: File,
  attachment: Paperclip,
  relation: ArrowUpRight,
  identity: Users,
  message: MessageSquare,
  session: MessagesSquare,
  createdAt: Clock,
  updatedAt: Clock,
  createdBy: UserRound,
  updatedBy: UserRound,
};

export function FieldIcon({ kind, primary = false, className = "size-3.5" }: { kind: string; primary?: boolean; className?: string }) {
  const Icon = primary && kind === "text" ? Type : icons[kind as Kind] ?? TextAlignStart;
  return <Icon aria-hidden="true" className={className} />;
}
