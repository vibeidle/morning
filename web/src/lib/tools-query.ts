import { queryOptions } from "@tanstack/react-query";
import { client, unwrap, type Page, type Schemas, type Skill, type Tool } from "./api";
import { readAllPages } from "./query";

type Template = Schemas["http.ToolTemplateResp"];
export type ChannelToolSummary = Schemas["http.ChannelToolResp"];

export const toolKeys = {
  all: () => ["tools"] as const,
  list: () => ["tools", "all"] as const,
  templates: () => ["tooltemplates"] as const,
  channelTools: (channelID: string) => ["channel-extension-tools", channelID || "all"] as const,
};

export const skillKeys = {
  all: () => ["skills"] as const,
  list: () => ["skills", "all"] as const,
  pagedList: () => ["skills", "list"] as const,
  detailPrefix: () => ["skill"] as const,
  detail: (skillID: string | undefined) => ["skill", skillID] as const,
};

export function toolsListQuery() {
  return queryOptions({
    queryKey: toolKeys.list(),
    queryFn: () => readAllPages((after) => unwrap<Page<Tool>>(client.GET("/api/v1/tools", { params: { query: { after, limit: 100 } } }))),
  });
}

export function channelExtensionToolsQuery(channelID = "") {
  return queryOptions({
    queryKey: toolKeys.channelTools(channelID),
    queryFn: () =>
      readAllPages((after) =>
        unwrap<Page<ChannelToolSummary>>(
          client.GET("/api/v1/channeltools", {
            params: {
              query: {
                channelID: channelID || undefined,
                excludeStandard: true,
                after,
                limit: 500,
              },
            },
          }),
        ),
      ),
  });
}

export function toolTemplatesQuery() {
  return queryOptions({
    queryKey: toolKeys.templates(),
    queryFn: async () => (await unwrap<{ items: Template[] }>(client.GET("/api/v1/tooltemplates"))).items ?? [],
  });
}

export function skillsListQuery() {
  return queryOptions({
    queryKey: skillKeys.list(),
    queryFn: () => readAllPages((after) => unwrap<Page<Skill>>(client.GET("/api/v1/skills", { params: { query: { after, limit: 500 } } }))),
  });
}
