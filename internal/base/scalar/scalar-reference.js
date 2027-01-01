// mount shares the offline docs presentation; callers only supply the container and specification URL.
export function mount(selector, url) {
  return Scalar.createApiReference(selector, {
    url,
    layout: 'modern',
    theme: 'alternate',
    // Use Scalar's native sorter: list, create, get, update, delete, then resource actions.
    operationsSorter: (a, b) => {
      const rank = ({ method, path }) => {
        if (method === 'get') return /\{[^/]+\}$/.test(path) ? 2 : 0
        if (method === 'post') return /\{[^/]+\}\//.test(path) ? 5 : 1
        return { put: 3, patch: 3, delete: 4, head: 6, options: 7 }[method] ?? 8
      }
      return rank(a) - rank(b) || a.path.localeCompare(b.path) || a.method.localeCompare(b.method)
    },
    withDefaultFonts: false,
    customCss: `:root {
      --scalar-font: system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif;
      --scalar-font-code: ui-monospace, "SFMono-Regular", Consolas, "Liberation Mono", monospace;
    }
    /* alternate uses text color for sidebar methods; restore the theme's semantic colors. */
    .t-doc__sidebar {
      --scalar-color-green: inherit;
      --scalar-color-red: inherit;
      --scalar-color-yellow: inherit;
      --scalar-color-blue: inherit;
      --scalar-color-orange: inherit;
      --scalar-color-purple: inherit;
      --scalar-color-query: inherit;
    }
    /* Upstream hides the fourth featured item on narrow screens; keep all four common clients visible. */
    .client-libraries-list .client-libraries-tabs .client-libraries[role="tab"] {
      display: flex;
      gap: 4px;
    }
    .client-libraries-list .client-libraries-tabs .client-libraries-text {
      display: flex;
    }`,
    defaultHttpClient: { targetKey: 'shell', clientKey: 'curl' },
    // The update tool patches the featured list; the more menu retains every client.
    hiddenClients: [],
    hideModels: true,
    persistAuth: false,
    telemetry: false,
    showDeveloperTools: 'never',
    agent: { disabled: true },
    mcp: { disabled: true },
    hideOpenInAiLinks: true,
    hideClientButton: true,
    // Send same-origin calls directly to this service without a third-party request proxy.
    customFetch: (input, init) => fetch(input, { ...init, credentials: 'same-origin' }),
  })
}
