// Store the numeric gateway key ID as text to preserve BIGINT precision.
export function applyGeminiProjectOwner(credentials: Record<string, unknown>, id: string): boolean {
  if (!id) {
    delete credentials.gemini_project_owner_key_id
    return true
  }
  if (!/^[1-9][0-9]{0,18}$/.test(id) || (id.length === 19 && id > '9223372036854775807')) {
    return false
  }
  credentials.gemini_project_owner_key_id = id
  return true
}
