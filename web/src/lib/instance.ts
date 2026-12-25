import { queryOptions } from "@tanstack/react-query";
import { client, unwrap, type Schemas } from "./api";

export const instanceKeys = {
  morning: () => ["morning"] as const,
};

export const morningQuery = queryOptions({ queryKey: instanceKeys.morning(), queryFn: () => unwrap<Schemas["http.MorningResp"]>(client.GET("/api/v1/morning")) });
