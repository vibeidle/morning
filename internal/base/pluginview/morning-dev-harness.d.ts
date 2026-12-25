// TypeScript declarations for the standalone Morning view development harness (morning-dev-harness.js).
/// <reference path="./morning.d.ts" />

export interface MorningDevHarnessOptions {
  context?: Partial<MorningViewContext>;
  theme?: MorningTheme;
  capabilities?: readonly MorningViewCapability[];
  initialKV?: Readonly<Record<string, string>>;
  apiGet?: (
    path: string,
    options?: MorningChannelApiGetOptions,
  ) => Promise<MorningChannelApiGetResult<unknown>> | MorningChannelApiGetResult<unknown>;
  apiPost?: (
    path: string,
    options?: MorningChannelApiPostOptions,
  ) => Promise<MorningChannelApiPostResult<unknown>> | MorningChannelApiPostResult<unknown>;
  call?: (name: string, args?: Record<string, unknown>) => Promise<unknown> | unknown;
  onSetHeader?: (header: MorningViewHeaderSpec) => void;
  onSetRoute?: (route: MorningViewRoute, options?: MorningViewRouteOptions) => void;
  onAskAssistant?: (options: MorningAskAssistantOptions) => void;
  onToast?: (payload: MorningToastPayload) => void;
  onOpenPage?: (pageID: string, options?: MorningOpenPageOptions) => void;
  onOpenMessage?: (ref: string, options?: MorningOpenMessageOptions) => void;
  onOpenEntity?: (identityURI: string) => void;
  onOpenExternal?: (url: string) => void;
  filesChoose?: (
    options?: MorningFileChooseOptions,
  ) => Promise<MorningViewUploadInfo[]> | MorningViewUploadInfo[];
  filesBaseUrl?: string;
}

export interface MorningDevHarnessController {
  readonly bridge: MorningViewBridge;
  setContext(patch: Partial<MorningViewContext>, bumpRevision?: boolean): MorningViewContext;
  setTheme(theme: MorningTheme): MorningTheme;
  setVisibility(visibility: MorningViewVisibility): void;
  emitEvent<T = unknown>(event: MorningViewEvent<T>): void;
  emitAction(event: MorningViewActionEvent): void;
  emitDraftInsert(text: string): boolean;
  getKVSnapshot(): Record<string, MorningKVEntry>;
  uninstall(): void;
}

export declare function createMockMorningBridge(
  options?: MorningDevHarnessOptions,
): MorningDevHarnessController;

export declare function installMorningDevHarness(
  options?: MorningDevHarnessOptions,
): MorningDevHarnessController;
