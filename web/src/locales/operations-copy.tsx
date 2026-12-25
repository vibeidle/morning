import { useLocale } from "./runtime";

function LiveCopy({ describe }: { describe: () => string }) {
  useLocale();
  return describe();
}

export function liveCopy(describe: () => string) {
  return <LiveCopy describe={describe} />;
}
