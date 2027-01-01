import { registerHooks } from "node:module";

const locales = new URL("../src/locales/", import.meta.url);
registerHooks({
  resolve(specifier, context, nextResolve) {
    return nextResolve(context.parentURL?.startsWith(locales.href) && specifier === "./locale-state" ? "./locale-state.ts" : specifier, context);
  },
});

const [system, library, files, assistant, chat] = await Promise.all([
  import("../src/locales/admin-system.ts"),
  import("../src/locales/library.ts"),
  import("../src/locales/files.ts"),
  import("../src/locales/assistant.ts"),
  import("../src/locales/chat.ts"),
]);
const locale = process.argv[2];
if (locale !== "en" && locale !== "zh-Hans" && locale !== "zh-CN") throw new Error(`Unsupported probe locale: ${locale}`);
const select = (english, chinese) => locale === "en" ? english : chinese;
const systemText = select(system.adminSystemEnglish, system.adminSystemChinese);
const shell = select(library.libraryEnglish, library.libraryChinese);
const labels = {
  SystemTitle: shell.ShellGeneral,
  ListenScope: systemText.listenScope,
  CopyLocalAddress: systemText.copyLocalAddress,
  AddressUnavailable: systemText.addressUnavailable,
  OpenLogFolder: systemText.openLogFolder,
  Copy: systemText.copy,
  Copied: systemText.copied,
  OpenInBrowser: systemText.openInBrowser,
  Settings: shell.ShellSettings,
  Language: shell.ShellLanguage,
  ChangeLanguage: systemText.changeLanguage,
  Library: shell.ShellLibrary,
  RowMenu: shell.RowMenu,
  FullPage: shell.FullPage,
  Saved: shell.Saved,
  Saving: shell.Sending,
  KeepEditing: shell.KeepEditing,
  Discard: shell.Discard,
  ChooseFiles: select(files.filesEnglish, files.filesChinese).chooseFiles,
  AttachFile: shell.AssistantAttach,
  CancelUpload: shell.CancelUpload,
  DropFolderRefused: shell.DropFolderRefused,
  PasteTooLarge: shell.PasteTooLarge,
  SendAssistant: select(assistant.assistantEnglish, assistant.assistantChinese).send,
  SendChat: select(chat.chatEnglish, chat.chatChinese).send,
};
if (Object.values(labels).some(label => !label)) throw new Error("Missing Web catalog label");
console.log(JSON.stringify(labels));
