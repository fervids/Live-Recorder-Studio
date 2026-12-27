// Worker API client. In production set VITE_API_BASE_URL to the Worker URL
// (e.g. https://live-recorder-studio-telemetry.<subdomain>.workers.dev);
// in local dev the Vite proxy forwards /api to Wrangler on :8787.

import type {
  ErrorGroup,
  FeedbackItem,
  FeedItem,
  HealthDiag,
  Insights,
  Installation,
  Overview,
  RangeName,
  RecordingStats,
  ReplyItem,
  SeriesRow,
  VersionRow,
} from "./types";

const BASE = (import.meta.env.VITE_API_BASE_URL as string | undefined)?.replace(/\/$/, "") ?? "";

export class ApiError extends Error {
  status: number;
  constructor(message: string, status: number) {
    super(message);
    this.status = status;
  }
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  let response: Response;
  try {
    response = await fetch(`${BASE}${path}`, {
      credentials: "include",
      headers: { "Content-Type": "application/json", ...(init.headers ?? {}) },
      ...init,
    });
  } catch {
    throw new ApiError("Could not reach the monitoring API. Check the Worker URL and your connection.", 0);
  }
  const data = (await response.json().catch(() => ({}))) as { error?: string };
  if (!response.ok) {
    throw new ApiError(data.error ?? `Request failed (${response.status})`, response.status);
  }
  return data as T;
}

export const api = {
  me: () => request<{ authenticated: boolean }>("/api/admin/me"),
  login: (token: string) =>
    request<{ ok: true }>("/api/admin/login", { method: "POST", body: JSON.stringify({ token }) }),
  logout: () =>
    request<{ ok: true }>("/api/admin/logout", {
      method: "POST",
      headers: { "X-TLR-Admin": "1" },
      body: "{}",
    }),
  overview: () => request<Overview>("/api/admin/overview"),
  versions: () => request<{ versions: VersionRow[]; total_installs: number }>("/api/admin/versions"),
  activity: (range: RangeName) =>
    request<{ range: RangeName; bucket_seconds: number; series: SeriesRow[] }>(
      `/api/admin/activity?range=${range}`,
    ),
  recording: (range: RangeName) =>
    request<{ range: RangeName; stats: RecordingStats }>(`/api/admin/recording?range=${range}`),
  errors: (range: RangeName) =>
    request<{ range: RangeName; groups: ErrorGroup[] }>(`/api/admin/errors?range=${range}`),
  feed: (limit = 30) => request<{ feed: FeedItem[] }>(`/api/admin/feed?limit=${limit}`),
  feedback: (limit = 50) => request<{ feedback: FeedbackItem[] }>(`/api/admin/feedback?limit=${limit}`),
  replyToFeedback: (id: number, message: string) =>
    request<{ ok: true; reply: ReplyItem }>(`/api/admin/feedback/${id}/reply`, {
      method: "POST",
      headers: { "X-TLR-Admin": "1" },
      body: JSON.stringify({ message }),
    }),
  installations: (limit: number, offset: number) =>
    request<{ installations: Installation[]; total: number; limit: number; offset: number }>(
      `/api/admin/installations?limit=${limit}&offset=${offset}`,
    ),
  dedupe: () =>
    request<{ events_removed: number; installs_merged: number }>("/api/admin/dedupe", {
      method: "POST",
      headers: { "X-TLR-Admin": "1" },
      body: "{}",
    }),
  health: () => request<HealthDiag>("/api/admin/health"),
  insights: () => request<Insights>("/api/admin/insights"),
};
