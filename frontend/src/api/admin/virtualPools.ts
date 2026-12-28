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