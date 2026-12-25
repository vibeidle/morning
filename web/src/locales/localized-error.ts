export class LocalizedError extends Error {
  constructor(
    private readonly describe: () => string,
    readonly code = "localized-error",
    readonly params: Readonly<Record<string, unknown>> = {},
  ) {
    super();
    this.name = "LocalizedError";
  }

  get message() {
    return this.describe();
  }
}
