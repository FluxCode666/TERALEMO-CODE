/**
 * Admin virtual pool registrations (Claude phase-1 dynamic config).
 * Whole-list GET/PUT; the backend validates ids/names, rejects duplicates
 * and hot-reloads the reporter runtime on save. Admin-only endpoint.
 */
import { apiClient } from "../client";

export interface VirtualPoolRegistration {
  id: string;
  name: string;
  enabled: boolean;
  base_url?: string;
  /** Input only: a non-empty value replaces the stored token; never returned. */
  write_token?: string;
  /** Read only: where the effective write token comes from; absent when none is set. */
  token_source?: "pool" | "deployment" | "invalid";
}

export interface VirtualPoolCheckResult {
  ok: boolean;
  code: string;
  status_code?: number;
  latency_ms: number;
  expected_pool_id?: string;
  bound_accounts: number;
  available_accounts: number;
  events_total: number;
  last_event_at?: string;
}

export async function getVirtualPools(): Promise<VirtualPoolRegistration[]> {
  const { data } = await apiClient.get<VirtualPoolRegistration[]>(
    "/admin/settings/virtual-pools",
  );
  return data ?? [];
}

export async function saveVirtualPools(
  pools: VirtualPoolRegistration[],
): Promise<VirtualPoolRegistration[]> {
  const { data } = await apiClient.put<VirtualPoolRegistration[]>(
    "/admin/settings/virtual-pools",
    pools,
  );
  return data ?? [];
}
/** Tests the saved registration end to end without recording an event. */
export async function testVirtualPool(
  id: string,
): Promise<VirtualPoolCheckResult> {
  const { data } = await apiClient.post<VirtualPoolCheckResult>(
    `/admin/settings/virtual-pools/${encodeURIComponent(id)}/test`,
  );
  return data;
}
