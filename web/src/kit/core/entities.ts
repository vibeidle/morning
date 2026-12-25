let offscreenDoc: Document | undefined;
let offscreenTextarea: HTMLTextAreaElement | undefined;

function getDecoderTextarea(): HTMLTextAreaElement {
  if (!offscreenTextarea) {
    offscreenDoc = document.implementation.createHTMLDocument("");
    offscreenTextarea = offscreenDoc.createElement("textarea");
  }
  return offscreenTextarea;
}

/** Decodes HTML5 character references using an offscreen <textarea> RCDATA parser without interpreting HTML tags. */
export function decodeHtmlEntities(input: string): string {
  if (!input || !input.includes("&")) return input;
  const textarea = getDecoderTextarea();
  // eslint-disable-next-line morning/kit-unsafe-apis
  textarea.innerHTML = input.replaceAll("<", "&lt;");
  const decoded = textarea.value;
  textarea.textContent = "";
  return decoded;
}
