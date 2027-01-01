const { isAbsolute, relative, resolve } = require("node:path");

const webUiComponents = resolve(__dirname, "../../web/src/components/ui");

const rawPaletteColorPattern =
  /\b(?:bg|text|border|ring|fill|stroke|outline|decoration|divide|from|via|to)-(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose)-\d{2,3}\b/;
const arbitraryColorPattern =
  /\b(?:bg|text|border|ring|fill|stroke|outline|decoration|divide|from|via|to)-\[(?:#[0-9a-fA-F]{3,8}|(?:rgba?|hsla?|oklch)\()/i;
const nowrapTokenPattern = /\bwhitespace-nowrap\b/;
const shareablePathPrefixPattern = /^\/(?:library(?=[/?#]|$)|files\/)/;

const nativeDialogs = new Set(["alert", "confirm", "prompt"]);
const globalOwners = new Set(["window", "globalThis", "self"]);
const classMergeHelpers = new Set(["cn", "clsx", "twMerge"]);

function literalValue(node) {
  if (!node) return undefined;
  if (node.type === "Literal") return node.value;
  if (node.type === "TemplateLiteral" && !node.expressions.length) return node.quasis[0].value.cooked;
}

function memberName(node) {
  if (node?.type === "MemberExpression") return node.computed ? literalValue(node.property) : node.property.name;
}

function propertyKey(node) {
  if (!node) return undefined;
  return !node.computed && node.key.type === "Identifier" ? node.key.name : literalValue(node.key);
}

function findBinding(sourceCode, identifier) {
  if (identifier?.type !== "Identifier") return undefined;
  for (let scope = sourceCode.getScope(identifier); scope; scope = scope.upper) {
    const variable = scope.set.get(identifier.name);
    if (variable && variable.isValueVariable !== false) return variable.defs[0];
  }
}

function isInsideDir(target, dir) {
  const rel = relative(dir, target);
  return rel === "" || (!rel.startsWith("..") && !isAbsolute(rel));
}

function findJSXAttr(opening, name) {
  return opening.attributes.find((attr) => attr.type === "JSXAttribute" && attr.name?.name === name);
}

function staticJSXAttrString(opening, name) {
  const attr = findJSXAttr(opening, name);
  if (!attr?.value) return undefined;
  if (attr.value.type === "Literal" && typeof attr.value.value === "string") return attr.value.value;
  if (attr.value.type === "JSXExpressionContainer") {
    const val = literalValue(attr.value.expression);
    return typeof val === "string" ? val : undefined;
  }
}

function hasAccessibleLabel(opening) {
  for (const name of ["aria-label", "aria-labelledby"]) {
    const attr = findJSXAttr(opening, name);
    if (!attr?.value) continue;
    if (attr.value.type === "Literal") {
      if (typeof attr.value.value === "string" && attr.value.value.trim() !== "") return true;
      continue;
    }
    if (attr.value.type === "JSXExpressionContainer") {
      const expr = attr.value.expression;
      if (expr.type === "JSXEmptyExpression") continue;
      if (expr.type === "Identifier" && expr.name === "undefined") continue;
      if (expr.type === "Literal" && (expr.value === null || expr.value === "")) continue;
      return true;
    }
  }
  return false;
}

function hasTruthyAsChild(opening) {
  const attr = findJSXAttr(opening, "asChild");
  if (!attr) return false;
  if (attr.value === null) return true;
  if (attr.value.type === "JSXExpressionContainer") {
    return literalValue(attr.value.expression) !== false;
  }
  return false;
}

function hasUnconditionalNowrap(node) {
  if (!node) return false;
  if (node.type === "Literal" && typeof node.value === "string") {
    return nowrapTokenPattern.test(node.value);
  }
  if (node.type === "TemplateLiteral") {
    return node.quasis.some((quasi) => nowrapTokenPattern.test(quasi.value.cooked ?? quasi.value.raw));
  }
  if (node.type === "CallExpression" && node.callee.type === "Identifier" && classMergeHelpers.has(node.callee.name)) {
    return node.arguments.some((arg) => hasUnconditionalNowrap(arg));
  }
  return false;
}

const noRawColors = {
  meta: {
    messages: {
      rawColor: "Use semantic design tokens instead of raw palette or literal color utility '{{match}}'.",
    },
  },
  create(context) {
    function checkText(node, text) {
      if (typeof text !== "string" || !text) return;
      const paletteMatch = rawPaletteColorPattern.exec(text);
      if (paletteMatch) {
        context.report({ node, messageId: "rawColor", data: { match: paletteMatch[0] } });
        return;
      }
      const arbitraryMatch = arbitraryColorPattern.exec(text);
      if (arbitraryMatch) {
        context.report({ node, messageId: "rawColor", data: { match: arbitraryMatch[0] } });
      }
    }
    return {
      Literal(node) {
        if (typeof node.value !== "string") return;
        const parentType = node.parent?.type;
        if (
          (parentType === "ImportDeclaration" || parentType === "ExportNamedDeclaration" || parentType === "ExportAllDeclaration") &&
          node.parent.source === node
        ) {
          return;
        }
        checkText(node, node.value);
      },
      TemplateElement(node) {
        checkText(node, node.value.cooked ?? node.value.raw);
      },
    };
  },
};

const noNativeDialogs = {
  meta: {
    messages: {
      dialog: "Do not call native browser dialog '{{name}}'. Use Radix UI Dialog primitives instead.",
    },
  },
  create(context) {
    const sourceCode = context.sourceCode;
    function memberDialog(object, name) {
      if (!nativeDialogs.has(name) || object?.type !== "Identifier") return undefined;
      if (globalOwners.has(object.name) && !findBinding(sourceCode, object)) return name;
    }
    function resolveDialog(node, allowConst) {
      if (!node) return undefined;
      if (node.type === "ChainExpression") return resolveDialog(node.expression, allowConst);
      if (node.type === "MemberExpression") return memberDialog(node.object, memberName(node));
      if (node.type !== "Identifier") return undefined;
      const def = findBinding(sourceCode, node);
      if (!def) return nativeDialogs.has(node.name) ? node.name : undefined;
      if (!allowConst || def.type !== "Variable" || def.parent.kind !== "const") return undefined;
      const { id, init } = def.node;
      if (id.type === "Identifier") return resolveDialog(init, false);
      if (id.type === "ObjectPattern") {
        const prop = id.properties.find((item) => item.type === "Property" && item.value === def.name);
        if (prop) return memberDialog(init, propertyKey(prop));
      }
    }
    return {
      CallExpression(node) {
        const name = resolveDialog(node.callee, true);
        if (name) {
          context.report({ node: node.callee, messageId: "dialog", data: { name } });
        }
      },
    };
  },
};

const noRawH1 = {
  meta: {
    messages: {
      rawH1: "Do not render raw <h1> outside PageHeader, LoginPage, or empty LibraryPage. Use PageHeader for page titles.",
    },
  },
  create(context) {
    return {
      JSXOpeningElement(node) {
        if (node.name.type === "JSXIdentifier" && node.name.name === "h1") {
          context.report({ node, messageId: "rawH1" });
        }
      },
    };
  },
};

const iconButtonAriaLabel = {
  meta: {
    messages: {
      missingLabel: "Icon-only <Button size='{{size}}'> must declare aria-label or aria-labelledby.",
    },
  },
  create(context) {
    const inUiComponents = isInsideDir(resolve(context.filename), webUiComponents);
    return {
      JSXElement(node) {
        const opening = node.openingElement;
        if (opening.name.type !== "JSXIdentifier" || opening.name.name !== "Button") return;
        const size = staticJSXAttrString(opening, "size");
        if (size !== "icon" && size !== "icon-sm") return;
        if (inUiComponents && opening.attributes.some((attr) => attr.type === "JSXSpreadAttribute")) return;
        if (hasAccessibleLabel(opening)) return;
        if (hasTruthyAsChild(opening)) {
          const childHasLabel = node.children.some(
            (child) => child.type === "JSXElement" && hasAccessibleLabel(child.openingElement),
          );
          if (childHasLabel) return;
        }
        context.report({ node: opening, messageId: "missingLabel", data: { size } });
      },
    };
  },
};

const noRoutePathConcat = {
  meta: {
    messages: {
      concat: "Do not concatenate route paths with template literals. Use route patterns with typed params instead.",
    },
  },
  create(context) {
    return {
      JSXOpeningElement(node) {
        if (node.name.type !== "JSXIdentifier" || node.name.name !== "Link") return;
        const toAttr = findJSXAttr(node, "to");
        if (toAttr?.value?.type !== "JSXExpressionContainer") return;
        const expr = toAttr.value.expression;
        if (expr.type === "TemplateLiteral" && expr.expressions.length > 0) {
          context.report({ node: expr, messageId: "concat" });
        }
      },
      CallExpression(node) {
        const callee = node.callee;
        const isNavigate =
          (callee.type === "Identifier" && callee.name === "navigate") ||
          (callee.type === "MemberExpression" && memberName(callee) === "navigate");
        if (!isNavigate) return;
        const firstArg = node.arguments[0];
        if (firstArg?.type !== "ObjectExpression") return;
        for (const prop of firstArg.properties) {
          if (prop.type !== "Property" || propertyKey(prop) !== "to") continue;
          if (prop.value.type === "TemplateLiteral" && prop.value.expressions.length > 0) {
            context.report({ node: prop.value, messageId: "concat" });
          }
        }
      },
    };
  },
};

const tableChromeNowrap = {
  meta: {
    messages: {
      nowrap: "Use <Th> or include whitespace-nowrap on <th> elements.",
    },
  },
  create(context) {
    return {
      JSXOpeningElement(node) {
        if (node.name.type !== "JSXIdentifier" || node.name.name !== "th") return;
        const classAttr = findJSXAttr(node, "className");
        if (!classAttr?.value) {
          context.report({ node, messageId: "nowrap" });
          return;
        }
        const ok =
          classAttr.value.type === "Literal"
            ? hasUnconditionalNowrap(classAttr.value)
            : classAttr.value.type === "JSXExpressionContainer" && hasUnconditionalNowrap(classAttr.value.expression);
        if (!ok) {
          context.report({ node, messageId: "nowrap" });
        }
      },
    };
  },
};

const noFieldIdOverride = {
  meta: {
    messages: {
      override: "Do not override the id generated by <Field>. Forward the render-prop id or rely on {...props}.",
    },
  },
  create(context) {
    const visitorKeys = context.sourceCode.visitorKeys;
    function walk(node, visit) {
      if (!node || typeof node !== "object") return;
      if (visit(node) === false) return;
      const keys = visitorKeys[node.type] ?? [];
      for (const key of keys) {
        const child = node[key];
        if (Array.isArray(child)) {
          for (const item of child) walk(item, visit);
        } else if (child && typeof child.type === "string") {
          walk(child, visit);
        }
      }
    }
    return {
      JSXElement(node) {
        if (node.openingElement.name.type !== "JSXIdentifier" || node.openingElement.name.name !== "Field") return;
        for (const child of node.children) {
          if (child.type !== "JSXExpressionContainer") continue;
          const fn = child.expression;
          if (fn.type !== "ArrowFunctionExpression" && fn.type !== "FunctionExpression") continue;
          const param = fn.params[0];
          if (!param) continue;
          let spreadName;
          let isAllowedId = () => false;
          if (param.type === "Identifier") {
            spreadName = param.name;
            isAllowedId = (expr) =>
              expr.type === "MemberExpression" &&
              !expr.computed &&
              expr.object.type === "Identifier" &&
              expr.object.name === param.name &&
              expr.property.type === "Identifier" &&
              expr.property.name === "id";
          } else if (param.type === "ObjectPattern") {
            const rest = param.properties.find((prop) => prop.type === "RestElement" && prop.argument.type === "Identifier");
            const idProp = param.properties.find((prop) => prop.type === "Property" && propertyKey(prop) === "id" && prop.value.type === "Identifier");
            if (rest) {
              spreadName = rest.argument.name;
              const idLocalName = idProp?.value.name;
              isAllowedId = (expr) => Boolean(idLocalName && expr.type === "Identifier" && expr.name === idLocalName);
            }
          }
          if (!spreadName) continue;
          walk(fn.body, (current) => {
            if (current !== node && current.type === "JSXElement" && current.openingElement.name.type === "JSXIdentifier" && current.openingElement.name.name === "Field") {
              return false;
            }
            if (current.type !== "JSXOpeningElement") return;
            const spreadsProps = current.attributes.some(
              (attr) => attr.type === "JSXSpreadAttribute" && attr.argument.type === "Identifier" && attr.argument.name === spreadName,
            );
            if (!spreadsProps) return;
            const idAttr = findJSXAttr(current, "id");
            if (!idAttr) return;
            if (idAttr.value?.type === "JSXExpressionContainer" && isAllowedId(idAttr.value.expression)) return;
            context.report({ node: idAttr, messageId: "override" });
          });
        }
      },
    };
  },
};

function isEmptyJSXBranch(node) {
  if (!node) return true;
  if (node.type === "Literal") return node.value === null || node.value === false || node.value === "";
  if (node.type === "Identifier" && node.name === "undefined") return true;
  if (node.type === "TemplateLiteral" && !node.expressions.length) {
    return (node.quasis[0].value.cooked ?? node.quasis[0].value.raw) === "";
  }
  if (node.type === "JSXFragment") {
    return node.children.every((child) => child.type === "JSXText" && child.value.trim() === "");
  }
  return false;
}

const noConditionalLiveRegion = {
  meta: {
    messages: {
      conditional: "Do not conditionally mount an aria-live='{{politeness}}' container. Keep the live region mounted and toggle its text content instead.",
    },
  },
  create(context) {
    return {
      JSXElement(node) {
        const politeness = staticJSXAttrString(node.openingElement, "aria-live");
        if (politeness !== "polite" && politeness !== "assertive") return;
        const parent = node.parent;
        const isConditionalAnd = parent?.type === "LogicalExpression" && parent.operator === "&&" && parent.right === node;
        const isConditionalTernary =
          parent?.type === "ConditionalExpression" &&
          ((parent.consequent === node && isEmptyJSXBranch(parent.alternate)) ||
            (parent.alternate === node && isEmptyJSXBranch(parent.consequent)));
        if (isConditionalAnd || isConditionalTernary) {
          context.report({ node: node.openingElement, messageId: "conditional", data: { politeness } });
        }
      },
    };
  },
};

function isLocationOriginExpr(node, sourceCode, allowConst = true) {
  if (!node) return false;
  if (node.type === "ChainExpression") return isLocationOriginExpr(node.expression, sourceCode, allowConst);
  if (node.type === "MemberExpression" && memberName(node) === "origin") {
    const obj = node.object;
    if (obj?.type === "Identifier" && obj.name === "location" && !findBinding(sourceCode, obj)) return true;
    if (
      obj?.type === "MemberExpression" &&
      memberName(obj) === "location" &&
      obj.object?.type === "Identifier" &&
      globalOwners.has(obj.object.name) &&
      !findBinding(sourceCode, obj.object)
    ) {
      return true;
    }
    return false;
  }
  if (!allowConst || node.type !== "Identifier") return false;
  const def = findBinding(sourceCode, node);
  if (def?.type !== "Variable" || def.parent.kind !== "const" || def.node.id.type !== "Identifier") return false;
  return isLocationOriginExpr(def.node.init, sourceCode, false);
}

function leadingStaticString(node) {
  if (!node) return undefined;
  const direct = literalValue(node);
  if (typeof direct === "string") return direct;
  if (node.type === "TemplateLiteral") return node.quasis[0]?.value.cooked ?? node.quasis[0]?.value.raw;
  return undefined;
}

function flattenPlusOperands(node, out = []) {
  if (node?.type === "BinaryExpression" && node.operator === "+") {
    flattenPlusOperands(node.left, out);
    flattenPlusOperands(node.right, out);
  } else if (node) {
    out.push(node);
  }
  return out;
}

const noRawShareOrigin = {
  meta: {
    messages: {
      rawShareOrigin:
        "Do not build shareable /library or /files/ URLs from location.origin (leaks mygo://localhost on desktop). Use shareableLibraryURL(), shareableFileURL(), or shareableHeadingAnchorURL() from @/lib/library.",
    },
  },
  create(context) {
    const sourceCode = context.sourceCode;
    return {
      TemplateLiteral(node) {
        for (let i = 0; i < node.expressions.length; i++) {
          if (!isLocationOriginExpr(node.expressions[i], sourceCode)) continue;
          const nextText = node.quasis[i + 1]?.value.cooked ?? node.quasis[i + 1]?.value.raw ?? "";
          if (shareablePathPrefixPattern.test(nextText)) {
            context.report({ node, messageId: "rawShareOrigin" });
            return;
          }
        }
      },
      BinaryExpression(node) {
        if (node.operator !== "+") return;
        if (node.parent?.type === "BinaryExpression" && node.parent.operator === "+") return;
        const operands = flattenPlusOperands(node);
        for (let i = 0; i < operands.length - 1; i++) {
          if (!isLocationOriginExpr(operands[i], sourceCode)) continue;
          const nextText = leadingStaticString(operands[i + 1]);
          if (typeof nextText === "string" && shareablePathPrefixPattern.test(nextText)) {
            context.report({ node, messageId: "rawShareOrigin" });
            return;
          }
        }
      },
    };
  },
};

module.exports = {
  "no-raw-colors": noRawColors,
  "no-native-dialogs": noNativeDialogs,
  "no-raw-h1": noRawH1,
  "icon-button-aria-label": iconButtonAriaLabel,
  "no-route-path-concat": noRoutePathConcat,
  "table-chrome-nowrap": tableChromeNowrap,
  "no-field-id-override": noFieldIdOverride,
  "no-conditional-live-region": noConditionalLiveRegion,
  "no-raw-share-origin": noRawShareOrigin,
};
