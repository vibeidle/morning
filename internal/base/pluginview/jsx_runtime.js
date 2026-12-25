// Morning built-in lightweight Preact/React-compatible JSX runtime (MIT-compatible).
const FRAGMENT = Symbol.for("morning.fragment");
const VNODE_BRAND = Symbol.for("morning.vnode");
const SVG_NS = "http://www.w3.org/2000/svg";
const EMPTY_OBJ = {};
const EMPTY_ARR = [];

export const options = {};
export const Fragment = FRAGMENT;

function isNilOrBool(v) {
  return v == null || typeof v === "boolean";
}

function flattenChildren(input, out) {
  if (isNilOrBool(input)) return out;
  if (Array.isArray(input)) {
    for (let i = 0; i < input.length; i++) {
      flattenChildren(input[i], out);
    }
    return out;
  }
  out.push(input);
  return out;
}

export function createElement(type, props, ...children) {
  const normalized = {};
  let key = null;
  let ref = null;
  if (props != null) {
    for (const k in props) {
      if (k === "key") {
        key = props[k];
      } else if (k === "ref") {
        ref = props[k];
      } else {
        normalized[k] = props[k];
      }
    }
  }
  if (children.length === 1) {
    normalized.children = children[0];
  } else if (children.length > 1) {
    normalized.children = children;
  }
  return {
    $$typeof: VNODE_BRAND,
    type,
    props: normalized,
    key,
    ref,
  };
}

export const h = createElement;

export function jsx(type, props, key) {
  const normalized = {};
  let ref = null;
  let resolvedKey = key !== undefined ? key : null;
  if (props != null) {
    for (const k in props) {
      if (k === "key") {
        if (resolvedKey === null) resolvedKey = props[k];
      } else if (k === "ref") {
        ref = props[k];
      } else {
        normalized[k] = props[k];
      }
    }
  }
  return {
    $$typeof: VNODE_BRAND,
    type,
    props: normalized,
    key: resolvedKey,
    ref,
  };
}

export const jsxs = jsx;
export const jsxDEV = jsx;

export function isValidElement(v) {
  return v != null && typeof v === "object" && v.$$typeof === VNODE_BRAND;
}

export function cloneElement(vnode, props, ...children) {
  if (!isValidElement(vnode)) return vnode;
  const merged = Object.assign({}, vnode.props);
  let key = vnode.key;
  let ref = vnode.ref;
  if (props != null) {
    for (const k in props) {
      if (k === "key") key = props[k];
      else if (k === "ref") ref = props[k];
      else merged[k] = props[k];
    }
  }
  if (children.length === 1) merged.children = children[0];
  else if (children.length > 1) merged.children = children;
  return {
    $$typeof: VNODE_BRAND,
    type: vnode.type,
    props: merged,
    key,
    ref,
  };
}

export function toChildArray(children) {
  return flattenChildren(children, []);
}

export const Children = {
  map(children, fn, ctx) {
    return toChildArray(children).map((c, i) => fn.call(ctx, c, i));
  },
  forEach(children, fn, ctx) {
    toChildArray(children).forEach((c, i) => fn.call(ctx, c, i));
  },
  count(children) {
    return toChildArray(children).length;
  },
  only(children) {
    const arr = toChildArray(children);
    if (arr.length !== 1) throw new Error("Children.only expected a single child");
    return arr[0];
  },
  toArray: toChildArray,
};

export function createRef() {
  return { current: null };
}

export function forwardRef(renderFn) {
  function Forwarded(props) {
    return renderFn(props, props && props.__morningRef !== undefined ? props.__morningRef : null);
  }
  Forwarded.__morningForwardRef = true;
  return Forwarded;
}

function shallowEqual(a, b) {
  if (Object.is(a, b)) return true;
  if (!a || !b || typeof a !== "object" || typeof b !== "object") return false;
  const aKeys = Object.keys(a);
  const bKeys = Object.keys(b);
  if (aKeys.length !== bKeys.length) return false;
  for (let i = 0; i < aKeys.length; i++) {
    const k = aKeys[i];
    if (!Object.prototype.hasOwnProperty.call(b, k) || !Object.is(a[k], b[k])) return false;
  }
  return true;
}

export function memo(comp, compare) {
  const eq = compare || shallowEqual;
  function Memoized(props) {
    return createElement(comp, props);
  }
  Memoized.__morningMemo = { comp, eq };
  return Memoized;
}

export class Component {
  constructor(props, context) {
    this.props = props;
    this.context = context;
    this.state = this.state || {};
    this.__inst = null;
    this.__nextState = undefined;
    this.__forceUpdate = false;
  }
  setState(update, cb) {
    const baseState = this.__nextState !== undefined ? this.__nextState : this.state;
    const next = typeof update === "function" ? update(baseState, this.props) : update;
    if (next != null) {
      this.__nextState = Object.assign({}, baseState, next);
    }
    if (this.__inst) {
      if (cb) this.__inst.callbacks.push(cb);
      scheduleUpdate(this.__inst);
    }
  }
  forceUpdate(cb) {
    this.__forceUpdate = true;
    if (this.__inst) {
      if (cb) this.__inst.callbacks.push(cb);
      scheduleUpdate(this.__inst);
    }
  }
  render() {
    return null;
  }
}

export class PureComponent extends Component {
  shouldComponentUpdate(nextProps, nextState) {
    return !shallowEqual(this.props, nextProps) || !shallowEqual(this.state, nextState);
  }
}

let contextIdSeq = 0;

export function createContext(defaultValue) {
  const id = "__morning_ctx_" + ++contextIdSeq;
  function Provider(props) {
    return props.children;
  }
  Provider.__morningContextId = id;
  function Consumer(props) {
    const val = useContext(ctx);
    return typeof props.children === "function" ? props.children(val) : null;
  }
  const ctx = {
    __id: id,
    _defaultValue: defaultValue,
    Provider,
    Consumer,
  };
  return ctx;
}

let currentInst = null;
let currentHookIndex = 0;
let pendingEffects = [];
let pendingLayoutEffects = [];
let dirtyRoots = new Set();
let flushScheduled = false;
let idCounter = 0;

const enqueueMicrotask =
  typeof queueMicrotask === "function"
    ? queueMicrotask
    : (fn) => Promise.resolve().then(fn);

function scheduleUpdate(inst) {
  if (!inst || !inst.root || inst.unmounted) return;
  dirtyRoots.add(inst.root);
  if (!flushScheduled) {
    flushScheduled = true;
    enqueueMicrotask(flushRoots);
  }
}

function flushRoots() {
  flushScheduled = false;
  const roots = Array.from(dirtyRoots);
  dirtyRoots.clear();
  for (let i = 0; i < roots.length; i++) {
    const root = roots[i];
    if (!root.unmounted) {
      commitRoot(root, root.vnode);
    }
  }
}

function getHookState() {
  if (!currentInst) {
    throw new Error("Hooks can only be called inside a function component");
  }
  const idx = currentHookIndex++;
  if (idx >= currentInst.hooks.length) {
    currentInst.hooks.push({});
  }
  return currentInst.hooks[idx];
}

function depsChanged(prev, next) {
  if (!prev || !next || prev.length !== next.length) return true;
  for (let i = 0; i < prev.length; i++) {
    if (!Object.is(prev[i], next[i])) return true;
  }
  return false;
}

export function useState(initial) {
  const inst = currentInst;
  const hook = getHookState();
  if (!hook.init) {
    hook.init = true;
    hook.value = typeof initial === "function" ? initial() : initial;
    hook.setter = (action) => {
      const next = typeof action === "function" ? action(hook.value) : action;
      if (!Object.is(next, hook.value)) {
        hook.value = next;
        scheduleUpdate(inst);
      }
    };
  }
  return [hook.value, hook.setter];
}

export function useReducer(reducer, initialArg, initFn) {
  const inst = currentInst;
  const hook = getHookState();
  if (!hook.init) {
    hook.init = true;
    hook.value = initFn ? initFn(initialArg) : initialArg;
    hook.reducer = reducer;
    hook.dispatch = (action) => {
      const next = hook.reducer(hook.value, action);
      if (!Object.is(next, hook.value)) {
        hook.value = next;
        scheduleUpdate(inst);
      }
    };
  } else {
    hook.reducer = reducer;
  }
  return [hook.value, hook.dispatch];
}

export function useRef(initial) {
  const hook = getHookState();
  if (!hook.init) {
    hook.init = true;
    hook.ref = { current: initial };
  }
  return hook.ref;
}

export function useMemo(factory, deps) {
  const hook = getHookState();
  if (!hook.init || depsChanged(hook.deps, deps)) {
    hook.init = true;
    hook.deps = deps;
    hook.value = factory();
  }
  return hook.value;
}

export function useCallback(fn, deps) {
  return useMemo(() => fn, deps);
}

export function useEffect(effect, deps) {
  const hook = getHookState();
  if (!hook.init || !deps || depsChanged(hook.deps, deps)) {
    hook.init = true;
    hook.deps = deps;
    hook.effect = effect;
    pendingEffects.push(hook);
  }
}

export function useLayoutEffect(effect, deps) {
  const hook = getHookState();
  if (!hook.init || !deps || depsChanged(hook.deps, deps)) {
    hook.init = true;
    hook.deps = deps;
    hook.effect = effect;
    pendingLayoutEffects.push(hook);
  }
}

export function useContext(ctx) {
  if (!currentInst) return ctx._defaultValue;
  const map = currentInst.contextMap;
  if (map && Object.prototype.hasOwnProperty.call(map, ctx.__id)) {
    return map[ctx.__id];
  }
  return ctx._defaultValue;
}

export function useId() {
  const hook = getHookState();
  if (!hook.init) {
    hook.init = true;
    hook.value = ":m" + ++idCounter + ":";
  }
  return hook.value;
}

export function useDebugValue() {}

export function startTransition(fn) {
  fn();
}

export function useTransition() {
  return [false, startTransition];
}

export function useErrorBoundary(cb) {
  const [err, setErr] = useState(undefined);
  if (currentInst) {
    currentInst.errorHandler = (e) => {
      if (cb) cb(e);
      setErr(e);
    };
  }
  return [err, () => setErr(undefined)];
}

function applyRef(ref, value) {
  if (!ref) return;
  if (typeof ref === "function") ref(value);
  else if (typeof ref === "object") ref.current = value;
}

function normalizeEventName(prop, tag) {
  let name = prop.slice(2);
  let capture = false;
  if (name.endsWith("Capture")) {
    capture = true;
    name = name.slice(0, -7);
  }
  name = name.toLowerCase();
  if (name === "doubleclick") name = "dblclick";
  if (name === "change" && (tag === "input" || tag === "textarea")) {
    name = "input";
  }
  return { name, capture };
}

function setStyleProp(dom, prevStyle, nextStyle) {
  if (typeof nextStyle === "string") {
    dom.style.cssText = nextStyle;
    return;
  }
  if (typeof prevStyle === "string") {
    dom.style.cssText = "";
  } else if (prevStyle && typeof prevStyle === "object") {
    for (const k in prevStyle) {
      if (!nextStyle || !(k in nextStyle)) {
        if (k.startsWith("--")) dom.style.removeProperty(k);
        else dom.style[k] = "";
      }
    }
  }
  if (nextStyle && typeof nextStyle === "object") {
    for (const k in nextStyle) {
      const v = nextStyle[k];
      if (v == null || v === false) {
        if (k.startsWith("--")) dom.style.removeProperty(k);
        else dom.style[k] = "";
      } else if (k.startsWith("--")) {
        dom.style.setProperty(k, String(v));
      } else if (typeof v === "number" && v !== 0 && !UNITLESS_STYLE.has(k)) {
        dom.style[k] = v + "px";
      } else {
        dom.style[k] = v;
      }
    }
  }
}

const UNITLESS_STYLE = new Set([
  "animationIterationCount", "columnCount", "fillOpacity", "flex", "flexGrow",
  "flexShrink", "fontWeight", "lineHeight", "opacity", "order", "orphans",
  "widows", "zIndex", "zoom",
]);

function setDomProp(dom, key, value, prevValue, isSvg) {
  if (key === "children" || key === "key" || key === "ref") return;
  if (key === "dangerouslySetInnerHTML") {
    const html = value && value.__html != null ? String(value.__html) : "";
    if (dom.innerHTML !== html) dom.innerHTML = html;
    return;
  }
  if (key === "style") {
    setStyleProp(dom, prevValue, value);
    return;
  }
  if (key[0] === "o" && key[1] === "n" && key.length > 2) {
    const tag = dom.localName || "";
    const { name, capture } = normalizeEventName(key, tag);
    const storeKey = name + (capture ? ":c" : "");
    if (!dom.__morningListeners) dom.__morningListeners = {};
    const prevFn = dom.__morningListeners[storeKey];
    if (prevFn) {
      dom.removeEventListener(name, prevFn, capture);
      delete dom.__morningListeners[storeKey];
    }
    if (typeof value === "function") {
      dom.__morningListeners[storeKey] = value;
      dom.addEventListener(name, value, capture);
    }
    return;
  }
  if (key === "className" || key === "class") {
    const str = value == null || value === false ? "" : String(value);
    if (isSvg) dom.setAttribute("class", str);
    else dom.className = str;
    return;
  }
  if (key === "htmlFor") {
    if (value == null || value === false) dom.removeAttribute("for");
    else dom.setAttribute("for", String(value));
    return;
  }
  if (!isSvg && (key === "value" || key === "checked" || key === "selected" || key === "disabled" || key === "indeterminate" || key === "muted")) {
    const next = value == null ? (key === "value" ? "" : false) : value;
    if (dom[key] !== next) dom[key] = next;
    return;
  }
  if (value == null || value === false) {
    dom.removeAttribute(key);
  } else if (value === true) {
    dom.setAttribute(key, "");
  } else {
    dom.setAttribute(key, String(value));
  }
}

function updateDomProps(dom, prevProps, nextProps, isSvg) {
  for (const k in prevProps) {
    if (!(k in nextProps)) {
      setDomProp(dom, k, null, prevProps[k], isSvg);
    }
  }
  for (const k in nextProps) {
    if (prevProps[k] !== nextProps[k] || k === "value" || k === "checked") {
      setDomProp(dom, k, nextProps[k], prevProps[k], isSvg);
    }
  }
}

function collectDomNodes(inst, out) {
  if (!inst) return out;
  if (inst.dom) {
    out.push(inst.dom);
    return out;
  }
  if (inst.children) {
    for (let i = 0; i < inst.children.length; i++) {
      collectDomNodes(inst.children[i], out);
    }
  }
  return out;
}

function firstDomNode(inst) {
  if (!inst) return null;
  if (inst.dom) return inst.dom;
  if (inst.children) {
    for (let i = 0; i < inst.children.length; i++) {
      const n = firstDomNode(inst.children[i]);
      if (n) return n;
    }
  }
  return null;
}

function unmountInstance(inst) {
  if (!inst || inst.unmounted) return;
  inst.unmounted = true;
  if (inst.hooks) {
    for (let i = 0; i < inst.hooks.length; i++) {
      const h = inst.hooks[i];
      if (h && typeof h.cleanup === "function") {
        try { h.cleanup(); } catch {}
        h.cleanup = null;
      }
    }
  }
  if (inst.component && typeof inst.component.componentWillUnmount === "function") {
    try { inst.component.componentWillUnmount(); } catch {}
  }
  if (inst.ref) {
    applyRef(inst.ref, null);
  }
  if (inst.children) {
    for (let i = 0; i < inst.children.length; i++) {
      unmountInstance(inst.children[i]);
    }
  }
  if (inst.dom && inst.dom.parentNode) {
    inst.dom.parentNode.removeChild(inst.dom);
  }
}

function normalizeVNode(v) {
  if (isNilOrBool(v)) return null;
  if (typeof v === "string" || typeof v === "number") {
    return { $$typeof: VNODE_BRAND, type: null, props: { text: String(v) }, key: null, ref: null };
  }
  if (Array.isArray(v)) {
    return { $$typeof: VNODE_BRAND, type: FRAGMENT, props: { children: v }, key: null, ref: null };
  }
  if (isValidElement(v)) return v;
  return { $$typeof: VNODE_BRAND, type: null, props: { text: String(v) }, key: null, ref: null };
}

function reconcile(parentDom, prevInst, rawVNode, nextSibling, root, contextMap, isSvg) {
  const vnode = normalizeVNode(rawVNode);
  if (vnode === null) {
    if (prevInst) unmountInstance(prevInst);
    return null;
  }

  if (vnode.type === null) {
    if (prevInst && prevInst.type === null && prevInst.dom) {
      if (prevInst.dom.nodeValue !== vnode.props.text) {
        prevInst.dom.nodeValue = vnode.props.text;
      }
      prevInst.vnode = vnode;
      return prevInst;
    }
    if (prevInst) unmountInstance(prevInst);
    const textNode = document.createTextNode(vnode.props.text);
    parentDom.insertBefore(textNode, nextSibling);
    return { type: null, key: null, dom: textNode, vnode, root };
  }

  if (vnode.type === FRAGMENT) {
    const inst =
      prevInst && prevInst.type === FRAGMENT
        ? prevInst
        : (prevInst && unmountInstance(prevInst), { type: FRAGMENT, key: vnode.key, children: [], root });
    inst.vnode = vnode;
    inst.children = reconcileChildren(parentDom, inst.children, vnode.props.children, nextSibling, root, contextMap, isSvg);
    return inst;
  }

  if (typeof vnode.type === "string") {
    const tagSvg = isSvg || vnode.type === "svg";
    let inst;
    if (prevInst && prevInst.type === vnode.type && prevInst.dom) {
      inst = prevInst;
      if (inst.ref && inst.ref !== vnode.ref) applyRef(inst.ref, null);
      updateDomProps(inst.dom, inst.props || EMPTY_OBJ, vnode.props || EMPTY_OBJ, tagSvg);
      inst.props = vnode.props || EMPTY_OBJ;
      inst.ref = vnode.ref;
      inst.vnode = vnode;
    } else {
      if (prevInst) unmountInstance(prevInst);
      const dom = tagSvg ? document.createElementNS(SVG_NS, vnode.type) : document.createElement(vnode.type);
      updateDomProps(dom, EMPTY_OBJ, vnode.props || EMPTY_OBJ, tagSvg);
      parentDom.insertBefore(dom, nextSibling);
      inst = {
        type: vnode.type,
        key: vnode.key,
        dom,
        props: vnode.props || EMPTY_OBJ,
        ref: vnode.ref,
        vnode,
        children: [],
        root,
      };
    }
    const childSvg = tagSvg && vnode.type !== "foreignObject";
    if (!vnode.props || !vnode.props.dangerouslySetInnerHTML) {
      inst.children = reconcileChildren(inst.dom, inst.children, vnode.props ? vnode.props.children : null, null, root, contextMap, childSvg);
    }
    if (vnode.ref) applyRef(vnode.ref, inst.dom);
    return inst;
  }

  if (typeof vnode.type === "function") {
    let inst;
    if (prevInst && prevInst.type === vnode.type) {
      inst = prevInst;
    } else {
      if (prevInst) unmountInstance(prevInst);
      inst = {
        type: vnode.type,
        key: vnode.key,
        hooks: [],
        children: [],
        callbacks: [],
        root,
        unmounted: false,
      };
    }
    inst.vnode = vnode;
    let nextContext = contextMap;
    if (vnode.type.__morningContextId) {
      nextContext = Object.assign({}, contextMap);
      nextContext[vnode.type.__morningContextId] = vnode.props.value;
    }
    inst.contextMap = nextContext;

    const props = vnode.type.__morningForwardRef
      ? Object.assign({ __morningRef: vnode.ref }, vnode.props)
      : vnode.props;

    let rendered;
    const isClass = vnode.type.prototype && typeof vnode.type.prototype.render === "function";
    if (isClass) {
      if (!inst.component) {
        inst.component = new vnode.type(props, nextContext);
        inst.component.__inst = inst;
        if (inst.component.__nextState !== undefined) {
          inst.component.state = inst.component.__nextState;
          inst.component.__nextState = undefined;
        }
        inst.component.__forceUpdate = false;
      } else {
        const nextState = inst.component.__nextState !== undefined ? inst.component.__nextState : inst.component.state;
        const force = Boolean(inst.component.__forceUpdate);
        inst.component.__nextState = undefined;
        inst.component.__forceUpdate = false;
        if (!force && typeof inst.component.shouldComponentUpdate === "function" &&
            !inst.component.shouldComponentUpdate(props, nextState)) {
          inst.component.props = props;
          inst.component.state = nextState;
          inst.component.context = nextContext;
          return inst;
        }
        inst.component.props = props;
        inst.component.state = nextState;
        inst.component.context = nextContext;
      }
      rendered = inst.component.render(inst.component.props, inst.component.state);
    } else {
      const prevCur = currentInst;
      const prevIdx = currentHookIndex;
      currentInst = inst;
      currentHookIndex = 0;
      try {
        rendered = vnode.type(props);
      } finally {
        currentInst = prevCur;
        currentHookIndex = prevIdx;
      }
    }
    const prevChild = inst.children && inst.children.length > 0 ? inst.children[0] : null;
    const nextChild = reconcile(parentDom, prevChild, rendered, nextSibling, root, nextContext, isSvg);
    inst.children = nextChild ? [nextChild] : [];
    if (inst.callbacks && inst.callbacks.length > 0) {
      const cbs = inst.callbacks.splice(0);
      for (let i = 0; i < cbs.length; i++) {
        try { cbs[i](); } catch {}
      }
    }
    return inst;
  }

  return null;
}

function reconcileChildren(parentDom, prevChildren, rawChildren, anchor, root, contextMap, isSvg) {
  const nextArr = flattenChildren(rawChildren, []);
  const prevArr = prevChildren || EMPTY_ARR;
  const keyedPrev = new Map();
  const unkeyedPrev = [];
  for (let i = 0; i < prevArr.length; i++) {
    const child = prevArr[i];
    if (!child) continue;
    if (child.key != null) keyedPrev.set(child.key, child);
    else unkeyedPrev.push(child);
  }

  const nextInsts = new Array(nextArr.length);
  const used = new Set();
  let unkeyedCursor = 0;

  for (let i = 0; i < nextArr.length; i++) {
    const raw = nextArr[i];
    const norm = normalizeVNode(raw);
    let match = null;
    if (norm && norm.key != null && keyedPrev.has(norm.key)) {
      match = keyedPrev.get(norm.key);
      keyedPrev.delete(norm.key);
    } else if (norm && norm.key == null && unkeyedCursor < unkeyedPrev.length) {
      match = unkeyedPrev[unkeyedCursor++];
    }
    if (match) used.add(match);
    nextInsts[i] = reconcile(parentDom, match, norm, anchor, root, contextMap, isSvg);
  }

  for (let i = 0; i < prevArr.length; i++) {
    if (prevArr[i] && !used.has(prevArr[i])) {
      unmountInstance(prevArr[i]);
    }
  }

  let cursor = anchor;
  for (let i = nextInsts.length - 1; i >= 0; i--) {
    const nodes = collectDomNodes(nextInsts[i], []);
    for (let j = nodes.length - 1; j >= 0; j--) {
      const node = nodes[j];
      if (node.parentNode !== parentDom || node.nextSibling !== cursor) {
        parentDom.insertBefore(node, cursor);
      }
      cursor = node;
    }
  }

  return nextInsts;
}

function runEffectList(list) {
  for (let i = 0; i < list.length; i++) {
    const hook = list[i];
    if (typeof hook.cleanup === "function") {
      try { hook.cleanup(); } catch {}
      hook.cleanup = null;
    }
    if (typeof hook.effect === "function") {
      const cleanup = hook.effect();
      if (typeof cleanup === "function") hook.cleanup = cleanup;
    }
  }
}

function commitRoot(root, vnode) {
  root.vnode = vnode;
  const prevLayout = pendingLayoutEffects;
  const prevAsync = pendingEffects;
  pendingLayoutEffects = [];
  pendingEffects = [];
  try {
    root.inst = reconcile(root.container, root.inst, vnode, null, root, EMPTY_OBJ, false);
    const layoutToRun = pendingLayoutEffects;
    const asyncToRun = pendingEffects;
    pendingLayoutEffects = prevLayout;
    pendingEffects = prevAsync;
    if (layoutToRun.length > 0) runEffectList(layoutToRun);
    if (asyncToRun.length > 0) {
      enqueueMicrotask(() => runEffectList(asyncToRun));
    }
  } catch (err) {
    pendingLayoutEffects = prevLayout;
    pendingEffects = prevAsync;
    throw err;
  }
}

const containerRoots = new WeakMap();

export function render(vnode, container) {
  if (!container) return;
  let root = containerRoots.get(container);
  if (!root) {
    container.textContent = "";
    root = { container, inst: null, vnode: null, unmounted: false };
    containerRoots.set(container, root);
  }
  commitRoot(root, vnode);
}

export function createRoot(container) {
  let root = containerRoots.get(container);
  if (!root) {
    container.textContent = "";
    root = { container, inst: null, vnode: null, unmounted: false };
    containerRoots.set(container, root);
  }
  return {
    render(vnode) {
      if (root.unmounted) return;
      commitRoot(root, vnode);
    },
    unmount() {
      if (root.unmounted) return;
      root.unmounted = true;
      if (root.inst) {
        unmountInstance(root.inst);
        root.inst = null;
      }
      containerRoots.delete(container);
    },
  };
}

export const hydrateRoot = createRoot;

export default {
  h,
  createElement,
  Fragment,
  Component,
  PureComponent,
  render,
  createRoot,
  hydrateRoot,
  cloneElement,
  createContext,
  createRef,
  forwardRef,
  memo,
  isValidElement,
  toChildArray,
  Children,
  options,
  useState,
  useReducer,
  useEffect,
  useLayoutEffect,
  useRef,
  useMemo,
  useCallback,
  useContext,
  useId,
  useDebugValue,
  useErrorBoundary,
  useTransition,
  startTransition,
};
