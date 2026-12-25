import {
  Calendar,
  CloudOff,
  Database,
  Download,
  Filter,
  Info,
  PanelRight,
  Plus,
  RefreshCw,
  Search,
  Settings,
  Users,
  type LucideIcon,
} from "lucide-react";
import type { HostHeaderIcon } from "@/lib/plugin-session";

export const HEADER_ICON_MAP: Record<HostHeaderIcon, LucideIcon> = {
  search: Search,
  info: Info,
  refresh: RefreshCw,
  users: Users,
  calendar: Calendar,
  filter: Filter,
  plus: Plus,
  download: Download,
  "cloud-off": CloudOff,
  database: Database,
  settings: Settings,
  "panel-right": PanelRight,
};
