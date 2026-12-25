import { createContext, useContext } from "react";

export type EvidencePeekContextValue = {
  available: boolean;
  activeURI: string | undefined;
  openEvidence: (uri: string) => void;
  closeEvidence: () => void;
};

const defaultContext: EvidencePeekContextValue = {
  available: false,
  activeURI: undefined,
  openEvidence: () => {},
  closeEvidence: () => {},
};

export const EvidencePeekContext = createContext<EvidencePeekContextValue>(defaultContext);

/** useEvidencePeek exposes the global stack-top EvidencePeek drawer controller. */
export function useEvidencePeek() {
  return useContext(EvidencePeekContext);
}
