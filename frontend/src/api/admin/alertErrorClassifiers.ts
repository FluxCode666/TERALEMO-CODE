import { apiClient } from '../client'

const basePath = '/admin/alert-error-classifiers'

export interface AlertErrorClassifierInput {
  name: string
  description: string
  severity: 'P0' | 'P1' | 'P2'
  is_intercept: boolean
  enabled: boolean
  match_message_pattern: string
  match_err_types: string[]
  match_status_codes: number[]
  match_phases: string[]
}

export interface AlertErrorClassifier extends AlertErrorClassifierInput {
  id: number
  priority: number
  created_at: string
  updated_at: string
}

export interface AlertErrorClassifierTestInput {
  err_type: string
  message: string
  status_code: number
  phase: string
}

export interface AlertErrorClassifierTestResult {
  matched: boolean
  classifier: AlertErrorClassifier | null
  checked: number
}

export async function listClassifiers() {
  const { data } = await apiClient.get<{ classifiers: AlertErrorClassifier[] }>(basePath)
  return data
}

export async function createClassifier(input: AlertErrorClassifierInput) {
  const { data } = await apiClient.post<{ classifier: AlertErrorClassifier }>(basePath, input)
  return data
}

export async function updateClassifier(id: number, input: AlertErrorClassifierInput) {
  const { data } = await apiClient.put<{ classifier: AlertErrorClassifier }>(`${basePath}/${id}`, input)
  return data
}

export async function deleteClassifier(id: number) {
  const { data } = await apiClient.delete<{ success: true }>(`${basePath}/${id}`)
  return data
}

export async function reorderClassifiers(ids: number[]) {
  const { data } = await apiClient.put<{ classifiers: AlertErrorClassifier[] }>(`${basePath}/reorder`, { ids })
  return data
}

export async function testClassifier(input: AlertErrorClassifierTestInput) {
  const { data } = await apiClient.post<AlertErrorClassifierTestResult>(`${basePath}/test`, input)
  return data
}

export const alertErrorClassifiersAPI = {
  listClassifiers,
  createClassifier,
  updateClassifier,
  deleteClassifier,
  reorderClassifiers,
  testClassifier
}

export default alertErrorClassifiersAPI
