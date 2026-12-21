import { apiClient } from "@/core/networks/client";

export type HttpToolCompatMode = "off" | "shadow" | "on";
export type HttpToolCompatScope = "selected" | "all";

export interface HttpToolCompatSettings {
  mode: HttpToolCompatMode;
  scope: HttpToolCompatScope;
  api_key_ids: number[];
}

const endpoint = "/admin/settings/http-tool-compat";

export async function getHttpToolCompatSettings(): Promise<HttpToolCompatSettings> {
  const { data } = await apiClient.get<HttpToolCompatSettings>(endpoint);
  return data;
}

export async function updateHttpToolCompatSettings(
  settings: HttpToolCompatSettings,
): Promise<HttpToolCompatSettings> {
  const { data } = await apiClient.put<HttpToolCompatSettings>(
    endpoint,
    settings,
  );
  return data;
}
