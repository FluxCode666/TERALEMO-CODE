/**
 * Claude phase-1 virtual pool binding stored in accounts.extra.virtual_pool_id.
 * Empty string means unbound (reporter opt-out); the key is removed entirely
 * so backend default policies never re-enable reporting by accident.
 */
export const VIRTUAL_POOL_EXTRA_KEY = "virtual_pool_id";

export function readVirtualPoolBinding(extra: unknown): string {
  const value = (extra as Record<string, unknown> | undefined)?.[
    VIRTUAL_POOL_EXTRA_KEY
  ];
  return typeof value === "string" ? value : "";
}

export function applyVirtualPoolBinding(
  extra: Record<string, unknown> | undefined,
  poolId: string,
): Record<string, unknown> {
  const next: Record<string, unknown> = { ...(extra || {}) };
  const trimmed = poolId.trim();
  if (trimmed) {
    next[VIRTUAL_POOL_EXTRA_KEY] = trimmed;
  } else {
    delete next[VIRTUAL_POOL_EXTRA_KEY];
  }
  return next;
}