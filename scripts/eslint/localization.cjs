const { dirname, resolve } = require("node:path");
const requireWeb = require("node:module").createRequire(resolve(__dirname, "../../web/package.json"));
const { SymbolFlags, TypeFlags } = requireWeb("typescript");
const locales = resolve(__dirname, "../../web/src/locales");

function literal(node) {
  if (node?.type === "Literal") return node.value;
  if (node?.type === "TemplateLiteral" && !node.expressions.length) return node.quasis[0].value.cooked;
}

function key(node) {
  const property = node.property ?? node.key;
  return !node.computed && property.type === "Identifier" ? property.name : literal(property);
}

function binding(source, node) {
  if (node?.type !== "Identifier") return;
  for (let scope = source.getScope(node); scope; scope = scope.upper) {
    const variable = scope.set.get(node.name);
    if (variable && variable.isValueVariable !== false) return variable;
  }
}

function imported(source, node, seen = new Set()) {
  const member = node?.type === "MemberExpression";
  const definition = binding(source, member ? node.object : node)?.defs[0];
  if (!definition || seen.has(definition)) return;
  if (definition.type === "Variable" && definition.parent.kind === "const" && !member) {
    seen.add(definition);
    return imported(source, definition.node.init, seen);
  }
  if (definition.type !== "ImportBinding") return;
  const name = member ? key(node) : definition.node.imported?.name ?? definition.node.imported?.value;
  return { module: definition.parent.source.value, name };
}

function localeImport(context, node) {
  const item = imported(context.sourceCode, node);
  if (!item) return;
  const target = item.module.startsWith("@/") ? resolve(locales, "..", item.module.slice(2))
    : item.module.startsWith(".") ? resolve(dirname(context.filename), item.module) : "";
  if (target.startsWith(`${locales}/`)) return item.name;
}

function typed(context) {
  const services = context.sourceCode.parserServices;
  const checker = services.program?.getTypeChecker();
  return {
    type(node) { return checker?.getTypeAtLocation(services.esTreeNodeToTSNodeMap.get(node)); },
    signature(node) { return checker?.getResolvedSignature(services.esTreeNodeToTSNodeMap.get(node)); },
    declarations(node) {
      let symbol = checker?.getSymbolAtLocation(services.esTreeNodeToTSNodeMap.get(node));
      if (symbol && (symbol.flags & SymbolFlags.Alias)) symbol = checker.getAliasedSymbol(symbol);
      return symbol?.declarations ?? [];
    },
  };
}

const isFunction = node => ["FunctionDeclaration", "FunctionExpression", "ArrowFunctionExpression"].includes(node.type);
const comparisons = new Set(["==", "!=", "===", "!==", "<", "<=", ">", ">="]);

function moduleEvaluation(node) {
  for (let parent = node.parent; parent; parent = parent.parent) {
    if (isFunction(parent) && !(parent.parent.type === "CallExpression" && parent.parent.callee === parent)) return false;
    if (parent.type === "PropertyDefinition" && !parent.static) return false;
  }
  return true;
}

const keepKey = "Keep a key or semantic value and translate at render.";
const noModuleCopy = {
  meta: { messages: { translate: `Do not resolve catalog text at module scope. ${keepKey}` } },
  create(context) {
    return lookups(context, node => {
      if (moduleEvaluation(node)) context.report({ node, messageId: "translate" });
    });
  },
};

function lookups(context, report) {
  const { signature } = typed(context);
  const liveCatalog = node => {
    const name = localeImport(context, node);
    return name && (name === "shared" || name.endsWith("Text"));
  };
  return {
    CallExpression(node) {
      const name = localeImport(context, node.callee);
      if (!name || ["libraryLocale", "getLocale", "localeSnapshot", "useLocale", "useLocaleContext"].includes(name)) return;
      if (name === "formatMessage") {
        const template = node.arguments[0];
        if (template?.type === "MemberExpression" && (liveCatalog(template.object) || /(?:English|Chinese)$/.test(localeImport(context, template.object) ?? ""))) report(node);
      } else if (signature(node)?.getReturnType().flags & TypeFlags.String || /^(?:[pw]t|\w+Text|\w*FieldTerm|fieldTerm)$/.test(name)) {
        report(node);
      }
    },
    MemberExpression(node) {
      if (liveCatalog(node.object)) report(node);
    },
    VariableDeclarator(node) {
      if (node.id.type === "ObjectPattern" && liveCatalog(node.init)) report(node);
    },
    SpreadElement(node) {
      if (liveCatalog(node.argument)) report(node);
    },
  };
}

const cacheSlots = new Set(["queryFn", "mutationFn", "initialData", "placeholderData", "select"]);
const retainedHooks = new Set(["useState", "useReducer", "useRef", "useMemo"]);
const queryHooks = new Set(["useQuery", "useInfiniteQuery", "useSuspenseQuery", "useSuspenseInfiniteQuery", "useMutation", "useQueries", "useSuspenseQueries", "queryOptions", "infiniteQueryOptions"]);

function enclosingFunction(node) {
  for (let parent = node.parent; parent; parent = parent.parent) {
    if (isFunction(parent)) return parent;
  }
}

const noStoredCopy = {
  meta: { messages: { translate: `Do not retain resolved catalog text in state or cached data. ${keepKey}` } },
  create(context) {
    const source = context.sourceCode;
    const { signature } = typed(context);
    function hook(node, module) {
      if (node?.type !== "CallExpression") return;
      const item = imported(source, node.callee);
      if (item?.module === module) return item.name;
    }
    function stateSetter(node) {
      const def = binding(source, node)?.defs[0];
      const pattern = def?.node.id;
      return pattern?.type === "ArrayPattern" && pattern.elements[1] === def.name && hook(def.node.init, "react") === "useState";
    }
    function cacheWrite(node) {
      return node.callee.type === "MemberExpression" && ["setQueryData", "setQueriesData"].includes(key(node.callee));
    }
    function retainedCall(node) {
      if (stateSetter(node.callee) || cacheWrite(node)) return true;
      const name = hook(node, "react");
      return retainedHooks.has(name) && (name !== "useMemo" || !node.arguments[1]?.elements?.some(dep => {
        const init = binding(source, dep)?.defs[0]?.node.init;
        return init?.type === "CallExpression" && ["useLocale", "useLocaleContext", "libraryLocale"].includes(localeImport(context, init.callee));
      }));
    }
    function cacheOption(node) {
      const property = node.parent;
      if (property.type !== "Property" || property.value !== node || !cacheSlots.has(key(property))) return false;
      for (let owner = property.parent; owner && !isFunction(owner); owner = owner.parent) {
        if (queryHooks.has(hook(owner, "@tanstack/react-query"))) return true;
      }
      return false;
    }
    function retainedReturn(fn) {
      const owner = fn.parent;
      if (cacheOption(fn)) return true;
      if (owner.type === "CallExpression" && owner.arguments.includes(fn)) return retainedCall(owner);
      const declaration = fn.type === "FunctionDeclaration" ? fn
        : fn.type === "ArrowFunctionExpression" && owner.type === "VariableDeclarator" && owner.parent.kind === "const" ? owner : undefined;
      if (!declaration) return false;
      return source.getDeclaredVariables(declaration).some(variable => variable.scope.type === "module" &&
        variable.references.some(({ identifier }) => cacheOption(identifier) && ["queryFn", "mutationFn"].includes(key(identifier.parent))));
    }
    function retainedAssignment(target, fn) {
      if (target.type === "MemberExpression" && key(target) === "current" && hook(binding(source, target.object)?.defs[0]?.node.init, "react") === "useRef") return true;
      if (!fn) return false;
      while (target.type === "MemberExpression") target = target.object;
      const variable = binding(source, target);
      return variable?.scope.type === "module" && variable.defs[0]?.type === "Variable";
    }
    function storedLocal(declaration, fn) {
      if (!fn || !["const", "let"].includes(declaration.parent.kind)) return false;
      return source.getDeclaredVariables(declaration).some(variable => variable.references.some(ref =>
        ref.isRead() && enclosingFunction(ref.identifier) === fn && stored(ref.identifier, fn, false)));
    }
    function stored(node, fn, followLocal) {
      if (node.type === "VariableDeclarator") return followLocal && storedLocal(node, fn);
      for (let child = node, parent = node.parent; parent; child = parent, parent = parent.parent) {
        if (cacheOption(child)) return true;
        if (isFunction(parent)) return parent.body === child && retainedReturn(parent);
        switch (parent.type) {
          case "ReturnStatement": return !!fn && retainedReturn(fn);
          case "VariableDeclarator": return parent.init === child && followLocal && storedLocal(parent, fn);
          case "AssignmentExpression":
            if (parent.right !== child) return false;
            if (retainedAssignment(parent.left, fn)) return true;
            break;
          case "CallExpression":
            if (parent.callee !== child && retainedCall(parent)) return true;
            if (signature(parent)?.getReturnType().flags & TypeFlags.VoidLike) return false;
            break;
          case "ConditionalExpression": if (parent.test === child) return false; break;
          case "SequenceExpression": if (parent.expressions.at(-1) !== child) return false; break;
          case "MemberExpression": if (parent.object !== child) return false; break;
          case "BinaryExpression": if (parent.operator !== "+") return false; break;
          case "Property": if (parent.value !== child && !parent.computed) return false; break;
          case "ArrayExpression": case "ObjectExpression": case "SpreadElement":
          case "AwaitExpression": case "ChainExpression": case "LogicalExpression": case "NewExpression":
          case "TemplateLiteral": case "TSAsExpression": case "TSNonNullExpression": case "TSSatisfiesExpression":
          case "TSTypeAssertion": break;
          default: return false;
        }
      }
      return false;
    }
    return lookups(context, node => {
      if (stored(node, enclosingFunction(node), true)) context.report({ node, messageId: "translate" });
    });
  },
};

const stringChecks = new Set(["includes", "startsWith", "endsWith", "match", "matchAll", "search", "indexOf", "lastIndexOf", "localeCompare"]);
const noMessageClassification = {
  meta: { messages: { code: "Do not classify an error by its message. Use a stable code or error type instead." } },
  create(context) {
    const source = context.sourceCode;
    const { type, declarations } = typed(context);
    function errorLike(object) {
      const value = type(object);
      const variants = value?.isUnion() ? value.types : [value];
      const name = object.type === "Identifier" ? object.name : object.type === "MemberExpression" ? key(object) : "";
      const definition = binding(source, object)?.defs[0];
      return definition?.type === "CatchClause" || variants.some(variant => variant?.getProperty("message") &&
        (variant.getProperty("code") || variant.getProperty("stack") || /Error$/.test(variant.symbol?.name ?? ""))) ||
        /^(?:error|err|problem|reason|failure|exception)$/i.test(name ?? "");
    }
    function decision(node, seen = new Set()) {
      if (seen.has(node)) return false;
      seen.add(node);
      const parent = node.parent;
      switch (parent.type) {
        case "IfStatement": case "ConditionalExpression": case "WhileStatement": case "DoWhileStatement": case "ForStatement": return parent.test === node;
        case "SwitchStatement": return parent.discriminant === node;
        case "BinaryExpression": return comparisons.has(parent.operator) || decision(parent, seen);
        case "UnaryExpression": return parent.operator === "!" || decision(parent, seen);
        case "LogicalExpression": case "ChainExpression": case "TSAsExpression": case "TSNonNullExpression": case "TemplateLiteral": return decision(parent, seen);
        case "MemberExpression": {
          if (parent.object !== node) return false;
          const call = parent.parent;
          if (call.type === "CallExpression" && call.callee === parent) return stringChecks.has(key(parent)) || decision(call, seen);
          return decision(parent, seen);
        }
        case "CallExpression": {
          const callee = parent.callee;
          return callee.type === "MemberExpression" && ["test", "exec"].includes(key(callee)) &&
            (type(callee.object)?.symbol?.name === "RegExp" || !!callee.object.regex);
        }
        case "VariableDeclarator": return parent.id.type === "Identifier" && classifiedBinding(parent.id, seen);
        default: return false;
      }
    }
    function classifiedBinding(identifier, seen) {
      return binding(source, identifier)?.references.some(ref => ref.isRead() && decision(ref.identifier, seen));
    }
    function report(node) { context.report({ node, messageId: "code" }); }
    return {
      MemberExpression(node) {
        if (key(node) === "message" && errorLike(node.object) && decision(node)) report(node);
      },
      "VariableDeclarator[id.type='ObjectPattern']"(node) {
        if (!node.init || !errorLike(node.init)) return;
        for (const property of node.id.properties) {
          if (property.type === "Property" && key(property) === "message" && property.value.type === "Identifier" && classifiedBinding(property.value)) report(property);
        }
      },
      CallExpression(node) {
        const decl = declarations(node.callee).find(item => item.name?.text === "errorMessage" && /\/web\/src\/lib\/api\.ts$/.test(item.getSourceFile().fileName));
        if (decl && decision(node)) report(node);
      },
    };
  },
};

module.exports = {
  "no-module-catalog-copy": noModuleCopy,
  "no-stored-catalog-copy": noStoredCopy,
  "no-error-message-classification": noMessageClassification,
};
