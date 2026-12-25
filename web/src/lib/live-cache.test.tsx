// @vitest-environment jsdom
import { QueryClient, QueryClientProvider, useInfiniteQuery, useQuery, useQueryClient, type InfiniteData } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import type { PropsWithChildren, ReactElement } from "react";
import { events, useEvents, type CloudEvent } from "./events";
import { patchLive, refreshLive } from "./live-cache";
import { meKey } from "./auth";

/**
 * Server stands in for the API. A read snapshots the stored rows when the request starts, and the
 * test decides when that request returns: an event that lands in between is therefore exactly the
 * race these tests are about, and no assertion depends on timing.
 */
class Server {
  rows: string[] = [];
  /** reads are the requests that have not returned yet, oldest first. */
  reads: Array<{ snapshot: string[]; respond: () => void }> = [];
  /**
   * auto answers a read as soon as it starts. A case turns it on once the timing of the further
   * reads no longer matters, so what it asserts is the content they leave behind.
   */
  auto = false;

  read = () =>
    new Promise<string[]>((resolve) => {
      const snapshot = [...this.rows];
      const read = { snapshot, respond: () => resolve(snapshot) };
      this.reads.push(read);
      if (this.auto) read.respond();
    });

  store(row: string) {
    this.rows.push(row);
  }
}

type Page = { rows: string[] };
type Pages = InfiniteData<Page, undefined>;

/**
 * upsert mirrors the newest message window: a pending message is added to the newest page, and a
 * window that has not loaded yet ignores the patch instead of inventing a page.
 */
function upsert(data: Pages | undefined, row: string): Pages | undefined {
  if (!data?.pages.length) return data;
  const [first, ...rest] = data.pages;
  if (first.rows.includes(row)) return data;
  return { ...data, pages: [{ ...first, rows: [...first.rows, row] }, ...rest] };
}

const listeners = new Set<(event: CloudEvent) => void>();
let reopen: (() => void) | undefined;

beforeEach(() => {
  listeners.clear();
  reopen = undefined;
  vi.spyOn(events, "subscribe").mockImplementation((fn) => {
    listeners.add(fn);
    return () => {
      listeners.delete(fn);
    };
  });
  vi.spyOn(events, "onResync").mockImplementation((fn) => {
    reopen = fn;
    return () => {};
  });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

/** publish is the event source handing a stored row to the subscribers. */
function publish(type: string, id: string) {
  act(() => listeners.forEach((fn) => fn({ id: `${type}-${id}`, source: "/channels/ch_1", type, data: { id } })));
}

/** open is the socket announcing that a gap may have been missed. */
function open() {
  act(() => reopen?.());
}

function Queued({ server }: { server: Server }) {
  const queryClient = useQueryClient();
  const key = ["queue"] as const;
  const query = useQuery({ queryKey: key, queryFn: server.read });
  useEvents(
    (event) => {
      if (event.type === "outbox.drafted") refreshLive(queryClient, { queryKey: key });
    },
    () => refreshLive(queryClient, { queryKey: key, exact: true }),
  );
  return <p>{query.data?.join(",") ?? "(空)"}</p>;
}

function Mounted({ server }: { server: Server }) {
  const queryClient = useQueryClient();
  const key = ["messages", "latest"] as const;
  const query = useInfiniteQuery({
    queryKey: key,
    initialPageParam: undefined as undefined,
    queryFn: async () => ({ rows: await server.read() }),
    getNextPageParam: (last) => (last.rows.length ? { older: true } : undefined),
  });
  useEvents(
    (event) => {
      const id = (event.data as { id: string }).id;
      patchLive<Pages>(queryClient, { queryKey: key }, (data) => upsert(data, id));
    },
    () => refreshLive(queryClient, { queryKey: key, exact: true }),
  );
  const rows = [...new Set(query.data?.pages.flatMap((page) => page.rows) ?? [])].join(",") || "(空)";
  return (
    <>
      <p>{rows}</p>
      {query.hasNextPage && <button onClick={() => void query.fetchNextPage()}>加载更早</button>}
    </>
  );
}

function mount(element: ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(meKey, { kind: "apikey", apiKeyID: "key_admin", admin: true });
  const Wrapper = ({ children }: PropsWithChildren) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  render(<Wrapper>{element}</Wrapper>);
  return client;
}

it("shows messages published during the first read", async () => {
  const server = new Server();
  const client = mount(<Mounted server={server} />);
  try {
    await waitFor(() => expect(server.reads).toHaveLength(1));
    server.store("m2");
    server.store("m3");
    publish("message.created", "m2");
    publish("message.created", "m3");
    await act(async () => server.reads[0].respond());

    await act(async () => server.reads.slice(1).forEach((read) => read.respond()));
    await waitFor(() => expect(screen.getByText("m2,m3")).toBeTruthy());
  } finally {
    client.clear();
  }
});

it("re-reads after the read that closes a socket gap, so a message published during it is not lost", async () => {
  const server = new Server();
  server.store("m1");
  const client = mount(<Mounted server={server} />);
  try {
    await waitFor(() => expect(server.reads).toHaveLength(1));
    await act(async () => server.reads[0].respond());
    await waitFor(() => expect(screen.getByText("m1")).toBeTruthy());

    open();
    await waitFor(() => expect(server.reads).toHaveLength(2));
    server.store("m2");
    publish("message.created", "m2");
    await act(async () => server.reads[1].respond());

    await act(async () => server.reads.slice(2).forEach((read) => read.respond()));
    await waitFor(() => expect(screen.getByText("m1,m2")).toBeTruthy());
  } finally {
    client.clear();
  }
});

it("shows messages published after the initial window settles", async () => {
  const server = new Server();
  server.store("m1");
  const client = mount(<Mounted server={server} />);
  try {
    await waitFor(() => expect(server.reads).toHaveLength(1));
    await act(async () => server.reads[0].respond());
    await waitFor(() => expect(screen.getByText("m1")).toBeTruthy());

    server.store("m2");
    publish("message.created", "m2");
    await waitFor(() => expect(screen.getByText("m1,m2")).toBeTruthy());

    open();
    await waitFor(() => expect(server.reads).toHaveLength(2));
    await act(async () => server.reads[1].respond());

    server.store("m3");
    publish("message.created", "m3");
    await waitFor(() => expect(screen.getByText("m1,m2,m3")).toBeTruthy());
  } finally {
    client.clear();
  }
});

it("re-reads a list that cannot be patched, so a record stored during the first read is not lost", async () => {
  const server = new Server();
  server.store("d1");
  const client = mount(<Queued server={server} />);
  try {
    await waitFor(() => expect(server.reads).toHaveLength(1));
    server.store("d2");
    publish("outbox.drafted", "d2");
    await act(async () => server.reads[0].respond());

    await act(async () => server.reads.slice(1).forEach((read) => read.respond()));
    await waitFor(() => expect(screen.getByText("d1,d2")).toBeTruthy());
  } finally {
    client.clear();
  }
});

/** An in-flight page replaces the whole cache entry, including any patch applied since the read began. */
it("re-reads after a page load that was in flight, so a message published during it is not lost", async () => {
  const server = new Server();
  server.store("m1");
  const client = mount(<Mounted server={server} />);
  try {
    await waitFor(() => expect(server.reads).toHaveLength(1));
    await act(async () => server.reads[0].respond());
    await waitFor(() => expect(screen.getByText("m1")).toBeTruthy());

    fireEvent.click(screen.getByRole("button", { name: "加载更早" }));
    await waitFor(() => expect(server.reads).toHaveLength(2));
    server.store("m2");
    publish("message.created", "m2");
    await act(async () => server.reads[1].respond());

    server.auto = true;
    await act(async () => server.reads.forEach((read) => read.respond()));
    await waitFor(() => expect(screen.getByText("m1,m2")).toBeTruthy());
  } finally {
    client.clear();
  }
});

it("keeps a published message on screen while the read that was in flight returns its older window", async () => {
  const server = new Server();
  server.store("m1");
  const client = mount(<Mounted server={server} />);
  try {
    await waitFor(() => expect(server.reads).toHaveLength(1));
    await act(async () => server.reads[0].respond());
    await waitFor(() => expect(screen.getByText("m1")).toBeTruthy());

    open();
    await waitFor(() => expect(server.reads).toHaveLength(2));
    server.store("m2");
    publish("message.created", "m2");
    await waitFor(() => expect(screen.getByText("m1,m2")).toBeTruthy());

    await act(async () => server.reads[1].respond());
    await waitFor(() => expect(screen.getByText("m1,m2")).toBeTruthy());
  } finally {
    client.clear();
  }
});

it("drops the patches once the follow-up read returns the server's window", async () => {
  const server = new Server();
  server.store("m1");
  const client = mount(<Mounted server={server} />);
  try {
    await waitFor(() => expect(server.reads).toHaveLength(1));
    await act(async () => server.reads[0].respond());
    await waitFor(() => expect(screen.getByText("m1")).toBeTruthy());

    open();
    await waitFor(() => expect(server.reads).toHaveLength(2));
    server.store("m2");
    publish("message.created", "m2");
    await waitFor(() => expect(screen.getByText("m1,m2")).toBeTruthy());

    await act(async () => {
      server.rows = server.rows.filter((row) => row !== "m2");
      server.reads[1].respond();
    });
    await waitFor(() => expect(server.reads).toHaveLength(3));
    await act(async () => server.reads[2].respond());
    await waitFor(() => expect(screen.getByText("m1")).toBeTruthy());
    expect(screen.queryByText("m1,m2")).toBeNull();
  } finally {
    client.clear();
  }
});

it("re-reads again when another event arrives while the follow-up read is in flight", async () => {
  const server = new Server();
  const client = mount(<Mounted server={server} />);
  try {
    await waitFor(() => expect(server.reads).toHaveLength(1));
    server.store("m2");
    publish("message.created", "m2");
    await act(async () => server.reads[0].respond());
    await waitFor(() => expect(server.reads).toHaveLength(2));
    server.store("m3");
    publish("message.created", "m3");
    await act(async () => server.reads[1].respond());

    server.auto = true;
    await act(async () => server.reads.forEach((read) => read.respond()));
    await waitFor(() => expect(screen.getByText("m2,m3")).toBeTruthy());
  } finally {
    client.clear();
  }
});
