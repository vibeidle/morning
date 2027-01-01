// @ts-check
/// <reference path="./morning.d.ts" />
(() => {
  "use strict";
  /** @type {Map<string, { resolve: (value: any) => void, reject: (reason?: unknown) => void, cleanup?: () => void }>} */
  const pending = new Map();
  /** @type {Set<(theme: MorningTheme) => void>} */
  const subscribers = new Set();
  /** @type {Set<(visibility: MorningViewVisibility) => void>} */
  const visibilitySubscribers = new Set();
  /** @type {Set<(context: MorningViewContext) => void>} */
  const contextSubscribers = new Set();
  /** @type {Set<(text: string) => boolean | void>} */
  const draftInsertSubscribers = new Set();
  /** @type {Set<(event: MorningViewEvent<any>) => void>} */
  const eventSubscribers = new Set();
  /** @type {Set<(event: MorningViewActionEvent) => void>} */
  const actionSubscribers = new Set();
  /** @type {Set<(frame: MorningViewUploadFrame) => void>} */
  const uploadSubscribers = new Set();
  const IGNORED_ERRORS = [
    /^ResizeObserver loop completed with undelivered notifications\.?$/i,
    /^ResizeObserver loop limit exceeded\.?$/i,
  ];
  const EXTENSION_SOURCE_URL = /^(?:chrome-extension|moz-extension|safari-web-extension|safari-extension|edge-extension):\/\/[^/\s:]+(?:\/\S*)?$/i;
  const EXTENSION_FRAME_LOCATION = /^(?:chrome-extension|moz-extension|safari-web-extension|safari-extension|edge-extension):\/\/[^/\s:]+(?:\/\S*)?:\d+(?::\d+)?$/i;
  const V8_ERROR_HEADER = /^(?:[A-Za-z_$][A-Za-z0-9_$.]*:(?:\s.*)?|[A-Za-z_$][A-Za-z0-9_$.]*(?:Error|Exception))$/;
  const V8_PAREN_FRAME = /^at\s+.+\(([^()]+)\)$/;
  const V8_BARE_FRAME = /^at\s+(?:async\s+)?(\S+)$/;
  const BARE_URL_FRAME = /^(?:[a-z][a-z0-9+.-]*:\/\/|blob:)\S+:\d+(?::\d+)?$/i;
  const AT_FRAME = /^(?:(?:(?:async|bound|get|set)\s+)?[^\s@]+|(?:global|module|eval)\s+code)?@(\S+|\[native code\])$/i;
  const LOOSE_AT_FRAME = /^[^@]*@(\S+)$/;
  const LOCATION_WITH_LINE = /:\d+(?::\d+)?$/;
  const SCHEME_LOCATION = /^(?:[a-z][a-z0-9+.-]*:\/\/|blob:)/i;
  /** @param {string} text */
  function analyzeStackFrames(text) {
    const trimmed = text.trim();
    if (!trimmed) return {valid: false, extensionFrames: 0, otherFrames: 0};
    const lines = trimmed.split(/\r?\n/);
    let valid = true;
    let hasV8Header = false;
    let sawV8Frame = false;
    let sawNonV8Frame = false;
    let extensionFrames = 0;
    let otherFrames = 0;
    for (let i = 0; i < lines.length; i += 1) {
      const line = lines[i].trim();
      if (!line) {
        valid = false;
        continue;
      }
      if (/^at\s+/.test(line)) {
        sawV8Frame = true;
        const parenMatch = V8_PAREN_FRAME.exec(line);
        if (parenMatch) {
          const loc = parenMatch[1].trim();
          if (loc === "<anonymous>" || loc === "native") continue;
          if (EXTENSION_FRAME_LOCATION.test(loc)) extensionFrames += 1;
          else otherFrames += 1;
          continue;
        }
        const bareMatch = V8_BARE_FRAME.exec(line);
        if (bareMatch && EXTENSION_FRAME_LOCATION.test(bareMatch[1])) extensionFrames += 1;
        else otherFrames += 1;
        continue;
      }
      if (BARE_URL_FRAME.test(line)) {
        sawNonV8Frame = true;
        if (EXTENSION_FRAME_LOCATION.test(line)) extensionFrames += 1;
        else otherFrames += 1;
        continue;
      }
      const atMatch = AT_FRAME.exec(line);
      if (atMatch) {
        const loc = atMatch[1].trim();
        if (loc === "[native code]") {
          sawNonV8Frame = true;
          continue;
        }
        if (LOCATION_WITH_LINE.test(loc) || SCHEME_LOCATION.test(loc)) {
          sawNonV8Frame = true;
          if (EXTENSION_FRAME_LOCATION.test(loc)) extensionFrames += 1;
          else otherFrames += 1;
          continue;
        }
      }
      if (i === 0 && lines.length > 1 && V8_ERROR_HEADER.test(line)) {
        hasV8Header = true;
        continue;
      }
      const looseAtMatch = LOOSE_AT_FRAME.exec(line);
      if (looseAtMatch) {
        const loc = looseAtMatch[1].trim();
        if ((LOCATION_WITH_LINE.test(loc) || SCHEME_LOCATION.test(loc)) && !EXTENSION_FRAME_LOCATION.test(loc)) {
          otherFrames += 1;
        }
      }
      valid = false;
    }
    if (sawV8Frame && sawNonV8Frame) valid = false;
    if (hasV8Header && !sawV8Frame) valid = false;
    return {valid, extensionFrames, otherFrames};
  }
  /** @param {string} text */
  const isExtensionOnlyStack = text => {
    const {valid, extensionFrames, otherFrames} = analyzeStackFrames(text);
    return valid && extensionFrames > 0 && otherFrames === 0;
  };
  /** @param {ErrorEvent} event */
  const isExtensionErrorEvent = event => {
    const filename = typeof event.filename === "string" ? event.filename.trim() : "";
    if (filename && !EXTENSION_SOURCE_URL.test(filename)) return false;
    const stack = event.error && typeof event.error.stack === "string" ? event.error.stack : "";
    if (stack) {
      const {valid, extensionFrames, otherFrames} = analyzeStackFrames(stack);
      if (otherFrames > 0) return false;
      if (valid && extensionFrames > 0) return true;
    }
    return EXTENSION_SOURCE_URL.test(filename);
  };
  /** @param {unknown} text */
  const isIgnoredError = text => {
    const normalized = String(text || "").trim();
    return IGNORED_ERRORS.some(pattern => pattern.test(normalized)) || isExtensionOnlyStack(normalized);
  };
  const FILE_ID_ALPHABET = "0123456789abcdefghjkmnpqrstvwxyz";
  const FILE_CONTROL = /[\u0000-\u001f\u007f]/;
  /** @param {string} value */
  const utf8Bytes = value => (typeof TextEncoder === "function" ? new TextEncoder().encode(value).length : value.length);
  /** @param {unknown} value */
  function validFileID(value) {
    if (typeof value !== "string" || !value.startsWith("file_")) return false;
    const suffix = value.slice(5);
    if (!/^[0-7][0-9a-hjkmnp-tv-z]{25}$/.test(suffix)) return false;
    let bits = 0n;
    for (let i = 0; i < suffix.length; i += 1) {
      bits = (bits << 5n) | BigInt(FILE_ID_ALPHABET.indexOf(suffix[i]));
    }
    return ((bits >> 76n) & 15n) === 7n && ((bits >> 62n) & 3n) === 2n;
  }
  /** @param {unknown} ref */
  function parseFileRefPath(ref) {
    if (typeof ref !== "string" || !ref) throw new Error("Invalid file reference.");
    const raw = ref.startsWith("media://") ? ref : ref.startsWith("file_") ? "media://" + ref : "";
    if (!raw || utf8Bytes(raw) > 4096 || FILE_CONTROL.test(raw)) {
      throw new Error("Invalid file reference.");
    }
    const match = /^media:\/\/([^/?#]+)((?:\/[^?#]*)?)(?:\?([^#]+))?$/.exec(raw);
    if (!match) throw new Error("Invalid file reference.");
    const authority = match[1];
    const restPath = match[2];
    const query = match[3];
    const parts = restPath ? restPath.slice(1).split("/") : [];
    let fileID = authority;
    const dot = fileID.indexOf(".");
    if (dot >= 0) {
      const ext = fileID.slice(dot + 1);
      fileID = fileID.slice(0, dot);
      if (!ext || utf8Bytes(ext) > 255 || ext === "." || ext === ".." || !/^[A-Za-z0-9._+-]+$/.test(ext)) {
        throw new Error("Invalid file reference.");
      }
    }
    if (!validFileID(fileID) || parts.length > 1) {
      throw new Error("Invalid file reference.");
    }
    if (parts.length === 1) {
      let name;
      try { name = decodeURIComponent(parts[0]); } catch { throw new Error("Invalid file reference."); }
      if (!name || utf8Bytes(name) > 255 || /[/\\]/.test(name) || name === "." || name === ".." || FILE_CONTROL.test(name)) {
        throw new Error("Invalid file reference.");
      }
    }
    if (query !== undefined) {
      if (query.includes(";")) throw new Error("Invalid file reference.");
      let decodedQuery;
      try { decodedQuery = decodeURIComponent(query.replace(/\+/g, " ")); } catch { throw new Error("Invalid file reference."); }
      if (FILE_CONTROL.test(decodedQuery)) throw new Error("Invalid file reference.");
    }
    return raw.slice("media://".length);
  }
  /** @param {unknown} px */
  const normalizeHeight = px => {
    const n = Number(px);
    return Number.isFinite(n) ? Math.max(0, Math.ceil(n)) : 0;
  };
  let counter = 0;
  /** @type {MorningTheme} */
  let theme = Object.freeze({});
  /** @type {MorningViewContext} */
  let viewContext = Object.freeze({slot: "page", contextRevision: 0});
  /** @type {Set<string>} */
  let capabilities = new Set();
  /** @type {MorningViewVisibility} */
  let visibility = "visible";
  /** @type {ResizeObserver | null} */
  let resizeObserver = null;
  let resizeFrame = 0;
  let lastAutoHeight = -1;
  let autoHeightActive = false;
  let autoHeightFlowRootApplied = false;
  let autoHeightPrevBodyDisplay = "";
  const channel = new MessageChannel();
  const post = channel.port1.postMessage.bind(channel.port1);
  const textDecoder = typeof TextDecoder === "function" ? new TextDecoder() : null;
  /**
   * @param {{ op: MorningViewBridgeOp } & Record<string, unknown>} message
   * @param {AbortSignal} [signal]
   * @returns {Promise<any>}
   */
  const send = (message, signal) => new Promise((resolve, reject) => {
    if (signal && signal.aborted) {
      reject(new DOMException("Aborted", "AbortError"));
      return;
    }
    const id = String(++counter);
    /** @type {(() => void) | undefined} */
    let cleanup;
    if (signal) {
      const onAbort = () => {
        const entry = pending.get(id);
        if (!entry) return;
        pending.delete(id);
        if (entry.cleanup) entry.cleanup();
        post({id: String(++counter), op: "abort", requestID: id});
        reject(new DOMException("Aborted", "AbortError"));
      };
      signal.addEventListener("abort", onAbort, {once: true});
      cleanup = () => signal.removeEventListener("abort", onAbort);
    }
    pending.set(id, {resolve, reject, cleanup});
    post({id, ...message});
  });
  /** @param {unknown} next */
  function applyTheme(next) {
    if (!next || typeof next !== "object") return;
    theme = Object.freeze({.../** @type {MorningTheme} */ (next)});
    const root = document.documentElement;
    for (const [name, raw] of Object.entries(theme)) {
      if (typeof raw !== "string") continue;
      const value = raw.trim();
      if (name === "colorScheme") {
        root.style.colorScheme = value;
        root.dataset.theme = value;
        root.classList.toggle("dark", value === "dark");
      } else {
        root.style.setProperty("--morning-" + name, value);
      }
    }
    subscribers.forEach(fn => { try { fn(theme); } catch {} });
  }
  function ensureAutoHeightBodyBFC() {
    const body = document.body;
    if (!body || !body.style || autoHeightFlowRootApplied) return;
    if (typeof getComputedStyle === "function") {
      const cs = getComputedStyle(body);
      if (cs && cs.display === "block") {
        autoHeightPrevBodyDisplay = body.style.display || "";
        body.style.display = "flow-root";
        autoHeightFlowRootApplied = true;
      }
    }
  }
  function restoreAutoHeightBodyBFC() {
    if (!autoHeightFlowRootApplied) return;
    autoHeightFlowRootApplied = false;
    const body = document.body;
    if (body && body.style && body.style.display === "flow-root") {
      body.style.display = autoHeightPrevBodyDisplay;
    }
    autoHeightPrevBodyDisplay = "";
  }
  function measureAutoHeight() {
    const body = document.body;
    if (!body) {
      const docEl = document.documentElement;
      return docEl && docEl.getBoundingClientRect ? docEl.getBoundingClientRect().height : 0;
    }
    ensureAutoHeightBodyBFC();
    const rectHeight = body.getBoundingClientRect ? body.getBoundingClientRect().height : 0;
    const offsetHeight = typeof body.offsetHeight === "number" ? body.offsetHeight : 0;
    const scrollHeight = typeof body.scrollHeight === "number" ? body.scrollHeight : 0;
    let marginY = 0;
    if (typeof getComputedStyle === "function") {
      const cs = getComputedStyle(body);
      marginY = (parseFloat(cs.marginTop) || 0) + (parseFloat(cs.marginBottom) || 0);
    }
    return Math.max(rectHeight, offsetHeight, scrollHeight) + marginY;
  }
  function reportAutoHeight() {
    if (!autoHeightActive) return;
    const height = normalizeHeight(measureAutoHeight());
    if (height === lastAutoHeight) return;
    lastAutoHeight = height;
    send({op: "ui", action: "setHeight", height}).catch(() => {});
  }
  function scheduleAutoHeight() {
    if (!autoHeightActive || resizeFrame) return;
    /** @type {(fn: FrameRequestCallback) => number} */
    const schedule = typeof requestAnimationFrame === "function" ? requestAnimationFrame : fn => setTimeout(fn, 16);
    resizeFrame = schedule(() => {
      resizeFrame = 0;
      reportAutoHeight();
    });
  }
  function stopAutoHeight() {
    autoHeightActive = false;
    lastAutoHeight = -1;
    restoreAutoHeightBodyBFC();
    if (resizeObserver) {
      try { resizeObserver.disconnect(); } catch {}
      resizeObserver = null;
    }
    if (resizeFrame) {
      if (typeof cancelAnimationFrame === "function") cancelAnimationFrame(resizeFrame);
      else clearTimeout(resizeFrame);
      resizeFrame = 0;
    }
  }
  function startAutoHeight() {
    autoHeightActive = true;
    ensureAutoHeightBodyBFC();
    if (typeof ResizeObserver === "function" && !resizeObserver) {
      resizeObserver = new ResizeObserver(() => scheduleAutoHeight());
      if (document.body) resizeObserver.observe(document.body);
      else if (document.documentElement) resizeObserver.observe(document.documentElement);
    } else if (resizeObserver && document.body) {
      try { resizeObserver.observe(document.body); } catch {}
    }
    if (!document.body && typeof document.addEventListener === "function") {
      document.addEventListener("DOMContentLoaded", () => {
        if (autoHeightActive && resizeObserver && document.body) {
          ensureAutoHeightBodyBFC();
          try { resizeObserver.observe(document.body); } catch {}
          scheduleAutoHeight();
        }
      }, {once: true});
    }
    scheduleAutoHeight();
  }
  /** @param {unknown} next */
  function applyContext(next) {
    if (!next || typeof next !== "object") return;
    const ctx = /** @type {MorningViewContext} */ (next);
    viewContext = Object.freeze({...ctx});
    const root = document.documentElement;
    const layout = ctx.layout;
    if (layout && typeof layout === "object") {
      root.toggleAttribute("data-morning-docked", Boolean(layout.docked));
      root.toggleAttribute("data-morning-subnav", Boolean(layout.subnav));
      root.toggleAttribute("data-morning-wide", Boolean(layout.wide));
    }
    if (ctx.slot === "entity.detail" || ctx.slot === "dashboard.widget" || ctx.slot === "record.detail") {
      startAutoHeight();
    } else if (autoHeightActive) {
      stopAutoHeight();
    }
    contextSubscribers.forEach(fn => { try { fn(viewContext); } catch {} });
  }
  /** @param {unknown} next */
  function applyCapabilities(next) {
    if (!Array.isArray(next)) return;
    capabilities = new Set(next.filter(item => typeof item === "string"));
  }
  /** @param {any} message */
  function decodeTransferEnvelope(message) {
    const raw = textDecoder ? textDecoder.decode(message.buffer) : String.fromCharCode(...new Uint8Array(message.buffer));
    const envelope = JSON.parse(raw);
    if (!envelope || typeof envelope !== "object" || envelope.code !== "ok") {
      /** @type {MorningBridgeError} */
      const err = new Error((envelope && typeof envelope.message === "string" && envelope.message) || "Invalid API response envelope.");
      if (envelope && typeof envelope.code === "string") err.code = envelope.code;
      if (envelope && envelope.data !== undefined) err.data = envelope.data;
      throw err;
    }
    let val = envelope.data;
    if (message.unwrapOutput) {
      const rawOut = val && typeof val === "object" ? val.output : "";
      try { val = JSON.parse(rawOut ?? ""); } catch { val = rawOut; }
    }
    if (message.wrapData) {
      val = message.source === "backup" ? {data: val, source: "backup"} : {data: val};
    }
    return val;
  }
  /** @param {any} message */
  function receive(message) {
    if (!message || message.type !== "morning-plugin") return;
    if (message.event === "theme") {
      applyTheme(message.value);
      applyCapabilities(message.capabilities);
      if (message.context && typeof message.context === "object") {
        applyContext(message.context);
      }
    } else if (message.event === "css.update" && typeof message.value === "string") {
      try {
        const existingStyles = document.querySelectorAll ? document.querySelectorAll("style") : [];
        for (let i = 0; i < existingStyles.length; i++) {
          const el = existingStyles[i];
          if (el.hasAttribute && el.hasAttribute("data-morning-live-css")) continue;
          const text = el.textContent || "";
          if (text.includes("@layer morning-base") || text.includes("@layer morning-kit")) continue;
          if (el.parentNode) el.parentNode.removeChild(el);
        }
        let styleEl = document.querySelector("style[data-morning-live-css]");
        if (!styleEl) {
          styleEl = document.createElement("style");
          styleEl.setAttribute("data-morning-live-css", "1");
          document.head.appendChild(styleEl);
        }
        styleEl.textContent = message.value;
      } catch {}
    } else if (message.event === "visibility" && (message.value === "visible" || message.value === "hidden")) {
      visibility = message.value;
      visibilitySubscribers.forEach(fn => { try { fn(visibility); } catch {} });
    } else if (message.event === "context" && message.value && typeof message.value === "object") {
      applyCapabilities(message.capabilities);
      applyContext(message.value);
    } else if (message.event === "draft.insert" && typeof message.value === "string") {
      let handled = false;
      draftInsertSubscribers.forEach(fn => {
        try {
          if (fn(message.value) !== false) handled = true;
        } catch {}
      });
      if (typeof message.ackID === "string" && message.ackID) {
        post({type: "morning-plugin", id: message.ackID, op: "events", value: {inserted: handled}});
      }
    } else if (message.event === "channel.event" && message.value && typeof message.value === "object") {
      eventSubscribers.forEach(fn => { try { fn(message.value); } catch {} });
    } else if (message.event === "ui.action" && message.value && typeof message.value === "object") {
      actionSubscribers.forEach(fn => { try { fn(message.value); } catch {} });
    } else if (message.event === "files.upload" && message.value && typeof message.value === "object") {
      uploadSubscribers.forEach(fn => { try { fn(message.value); } catch {} });
    } else if (typeof message.id === "string" && pending.has(message.id)) {
      const p = pending.get(message.id);
      pending.delete(message.id);
      if (!p) return;
      if (p.cleanup) p.cleanup();
      if (message.error) {
        /** @type {MorningBridgeError} */
        const err = new Error(message.error);
        if (typeof message.status === "number") err.status = message.status;
        if (typeof message.code === "string") err.code = message.code;
        if (message.data !== undefined) err.data = message.data;
        if (message.current !== undefined) err.current = message.current;
        p.reject(err);
      } else if (
        message.transfer === "json-envelope" &&
        (message.buffer instanceof ArrayBuffer || Object.prototype.toString.call(message.buffer) === "[object ArrayBuffer]")
      ) {
        try {
          p.resolve(decodeTransferEnvelope(message));
        } catch (err) {
          p.reject(err);
        }
      } else {
        p.resolve(message.value);
      }
    }
  }
  channel.port1.onmessage = event => receive(event.data);
  parent.postMessage({type: "morning-plugin-connect"}, "*", [channel.port2]);
  /** @param {Record<string, unknown> | undefined} options */
  function stripSignal(options) {
    if (!options || typeof options !== "object" || !("signal" in options)) return {clean: options, signal: undefined};
    const {signal, ...rest} = options;
    return {clean: rest, signal: /** @type {AbortSignal | undefined} */ (signal)};
  }
  /** @type {MorningViewBridge} */
  const api = {
    has(capability) { return typeof capability === "string" && capabilities.has(capability); },
    call(name, args = {}) { return send({op: "http", kind: "call", name, args}); },
    openMessage(ref, options) { return send(options === undefined ? {op: "ui", action: "openMessage", ref} : {op: "ui", action: "openMessage", ref, options}); },
    openEntity(identityURI) { return send({op: "ui", action: "openEntity", identityURI}); },
    openPage(pageID, options) { return api.ui.openPage(pageID, options); },
    openExternal(url) { return send({op: "ui", action: "openExternal", url}); },
    api: Object.freeze({
      /** @type {MorningViewAPI["get"]} */
      get(path, options) {
        const {clean, signal} = stripSignal(/** @type {any} */ (options));
        return send(clean === undefined ? {op: "http", kind: "api.get", path} : {op: "http", kind: "api.get", path, options: clean}, signal);
      },
      /** @type {MorningViewAPI["post"]} */
      post(path, options) {
        const {clean, signal} = stripSignal(/** @type {any} */ (options));
        return send(clean === undefined ? {op: "http", kind: "api.post", path} : {op: "http", kind: "api.post", path, options: clean}, signal);
      },
    }),
    files: Object.freeze({
      /** @type {MorningViewFiles["url"]} */
      url(ref) {
        const filePath = parseFileRefPath(ref);
        return new URL("/files/" + filePath, document.baseURI).toString();
      },
      /** @type {MorningViewFiles["get"]} */
      get(ref, options) {
        return send(options === undefined ? {op: "files", action: "get", ref} : {op: "files", action: "get", ref, options}).then(value => value instanceof Blob ? value : new Blob([value]));
      },
      /** @type {MorningViewFiles["choose"]} */
      choose(options) {
        return send(options === undefined ? {op: "files", action: "choose"} : {op: "files", action: "choose", options});
      },
      /** @type {MorningViewFiles["upload"]} */
      upload(blob, options) {
        return send(options === undefined ? {op: "files", action: "upload", blob} : {op: "files", action: "upload", blob, options});
      },
      /** @type {MorningViewFiles["cancel"]} */
      cancel(uploadID) {
        return send({op: "files", action: "cancel", uploadID});
      },
      /** @type {MorningViewFiles["onUpload"]} */
      onUpload(fn) {
        uploadSubscribers.add(fn);
        return () => uploadSubscribers.delete(fn);
      },
      /** @type {MorningViewFiles["save"]} */
      save(options) {
        return send({op: "files", action: "save", options});
      },
    }),
    ui: Object.freeze({
      /** @type {MorningViewUI["setHeader"]} */
      setHeader(header) {
        return send({op: "ui", action: "setHeader", header});
      },
      /** @type {MorningViewUI["onAction"]} */
      onAction(fn) {
        actionSubscribers.add(fn);
        return () => actionSubscribers.delete(fn);
      },
      /** @type {MorningViewUI["setRoute"]} */
      setRoute(route = {}, options) {
        return send(options === undefined ? {op: "ui", action: "setRoute", route} : {op: "ui", action: "setRoute", route, options});
      },
      /** @type {MorningViewUI["setSubnavOpen"]} */
      setSubnavOpen(open) {
        return send({op: "ui", action: "setSubnavOpen", open: Boolean(open)});
      },
      /** @type {MorningViewUI["setHeight"]} */
      setHeight(height) {
        const next = normalizeHeight(height);
        lastAutoHeight = next;
        return send({op: "ui", action: "setHeight", height: next});
      },
      /** @type {MorningViewUI["toast"]} */
      toast(payload) {
        return send({op: "ui", action: "toast", toast: payload});
      },
      /** @type {MorningViewUI["copyText"]} */
      copyText(text) {
        return send({op: "ui", action: "copyText", text});
      },
      /** @type {MorningViewUI["insertDraft"]} */
      insertDraft(text, options) {
        return send(options === undefined ? {op: "ui", action: "insertDraft", text} : {op: "ui", action: "insertDraft", text, options});
      },
      /** @type {MorningViewUI["invokeAction"]} */
      invokeAction(actionID, payload) {
        return send(payload === undefined ? {op: "ui", action: "invokeAction", actionID} : {op: "ui", action: "invokeAction", actionID, payload});
      },
      /** @type {MorningViewUI["openPage"]} */
      openPage(pageID, options) {
        return send(options === undefined ? {op: "ui", action: "openPage", pageID} : {op: "ui", action: "openPage", pageID, options});
      },
      /** @type {MorningViewUI["askAssistant"]} */
      askAssistant(options) {
        return send({op: "ui", action: "askAssistant", options});
      },
      /** @type {MorningViewUI["onDraftInsert"]} */
      onDraftInsert(fn) {
        draftInsertSubscribers.add(fn);
        return () => draftInsertSubscribers.delete(fn);
      },
    }),
    kv: Object.freeze({
      get: /** @type {MorningViewKV["get"]} */ ((key = undefined) => {
        return send(key === undefined ? {op: "http", kind: "kv.get"} : {op: "http", kind: "kv.get", key});
      }),
      /** @type {MorningViewKV["list"]} */
      list(options) {
        return send(options === undefined ? {op: "http", kind: "kv.list"} : {op: "http", kind: "kv.list", options});
      },
      /** @type {MorningViewKV["set"]} */
      set(key, value, expectedRevision) {
        return send(expectedRevision === undefined ? {op: "http", kind: "kv.set", key, value} : {op: "http", kind: "kv.set", key, value, expectedRevision});
      },
      /** @type {MorningViewKV["patch"]} */
      patch(ops) {
        return send({op: "http", kind: "kv.patch", ops});
      },
      /** @type {MorningViewKV["delete"]} */
      delete(key, expectedRevision) {
        return send(expectedRevision === undefined ? {op: "http", kind: "kv.delete", key} : {op: "http", kind: "kv.delete", key, expectedRevision});
      },
    }),
    table: Object.freeze({
      /** @type {MorningViewTable["getSchema"]} */
      getSchema(tableID) {
        return send(tableID === undefined ? {op: "http", kind: "table.getSchema"} : {op: "http", kind: "table.getSchema", tableID});
      },
      /** @type {MorningViewTable["queryWindow"]} */
      queryWindow(query = {}, tableID) {
        return send(tableID === undefined ? {op: "http", kind: "table.queryWindow", query} : {op: "http", kind: "table.queryWindow", query, tableID});
      },
      /** @type {MorningViewTable["queryStats"]} */
      queryStats(query = {}, tableID) {
        return send(tableID === undefined ? {op: "http", kind: "table.queryStats", query} : {op: "http", kind: "table.queryStats", query, tableID});
      },
      /** @type {MorningViewTable["mutateRows"]} */
      mutateRows(payload = {}, tableID) {
        return send(tableID === undefined ? {op: "http", kind: "table.mutateRows", payload} : {op: "http", kind: "table.mutateRows", payload, tableID});
      },
      /** @type {MorningViewTable["openRecord"]} */
      openRecord(rowID, tableID) {
        return send(tableID === undefined ? {op: "ui", action: "openRecord", rowID} : {op: "ui", action: "openRecord", rowID, tableID});
      },
    }),
    publishContext(payload) {
      return send({op: "ui", action: "publishContext", context: payload});
    },
    onDraftInsert(fn) { draftInsertSubscribers.add(fn); return () => draftInsertSubscribers.delete(fn); },
    onEvent(fn) { eventSubscribers.add(fn); return () => eventSubscribers.delete(fn); },
    get theme() { return theme; },
    onTheme(fn) { subscribers.add(fn); fn(theme); return () => subscribers.delete(fn); },
    get context() { return viewContext; },
    onContext(fn) { contextSubscribers.add(fn); fn(viewContext); return () => contextSubscribers.delete(fn); },
    get visibility() { return visibility; },
    onVisibility(fn) { visibilitySubscribers.add(fn); fn(visibility); return () => visibilitySubscribers.delete(fn); },
  };
  Object.defineProperty(window, "morning", {value: Object.freeze(api)});
  let errors = 0;
  let readySent = false;
  let startupCrashed = false;
  /** @param {unknown} text */
  const report = text => {
    if (isIgnoredError(text)) return;
    if (errors++ < 100) send({op: "lifecycle", action: "console", text: String(text).slice(0, 4096)}).catch(() => {});
  };
  /** @param {unknown} text */
  const reportStartupError = text => {
    if (isIgnoredError(text)) return;
    const msg = String(text).slice(0, 4096);
    report(msg);
    if (!readySent && !startupCrashed) {
      startupCrashed = true;
      send({op: "lifecycle", action: "error", text: msg}).catch(() => {});
    }
  };
  const original = console.error.bind(console);
  console.error = (...args) => { original(...args); report(args.map(String).join(" ")); };
  addEventListener("error", e => {
    if (!(e instanceof ErrorEvent)) return;
    if (!e.filename && !e.lineno && !e.colno && !e.error && /^Script error\.?$/i.test(String(e.message || "").trim())) return;
    if (isExtensionErrorEvent(e)) return;
    const text = e.message || (e.error && (e.error.stack || String(e.error))) || "Uncaught error";
    if (isIgnoredError(text)) return;
    reportStartupError(text);
  }, true);
  addEventListener("unhandledrejection", e => reportStartupError(e.reason?.stack || e.reason));
  addEventListener("keydown", e => {
    if (e.defaultPrevented || e.isComposing || e.altKey) return;
    if (!(e.metaKey || e.ctrlKey) || (e.metaKey && e.ctrlKey)) return;
    const key = String(e.key || "").toLowerCase();
    /** @type {MorningHostShortcut | ""} */
    let shortcut = "";
    if (!e.shiftKey && key === "k") shortcut = "mod+k";
    else if (!e.shiftKey && key === ",") shortcut = "mod+,";
    else if (!e.shiftKey && (e.code === "Backslash" || key === "\\")) shortcut = "mod+\\";
    else if (e.shiftKey && (e.code === "Backslash" || key === "\\" || key === "|")) shortcut = "mod+shift+\\";
    if (!shortcut) return;
    e.preventDefault();
    send({op: "ui", action: "shortcut", shortcut}).catch(() => {});
  });
  /** @param {boolean} active */
  function notifyTypingState(active) {
    try { channel.port1.postMessage({type: "morning-plugin", event: "ui.typing", value: Boolean(active)}); } catch {}
  }
  /** @param {EventTarget | null} el */
  function isEditableTarget(el) {
    if (!el || !(el instanceof HTMLElement)) return false;
    const tag = el.tagName;
    return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || el.isContentEditable;
  }
  if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
    document.addEventListener("focusin", e => { if (isEditableTarget(e.target)) notifyTypingState(true); }, true);
    document.addEventListener("focusout", () => {
      setTimeout(() => { notifyTypingState(isEditableTarget(document.activeElement)); }, 0);
    }, true);
    document.addEventListener("input", e => { if (isEditableTarget(e.target)) notifyTypingState(true); }, true);
  }
  addEventListener("DOMContentLoaded", () => {
    if (startupCrashed) return;
    if (autoHeightActive) startAutoHeight();
    readySent = true;
    send({op: "lifecycle", action: "ready"}).then(receive).catch(report);
  }, {once: true});
})();
