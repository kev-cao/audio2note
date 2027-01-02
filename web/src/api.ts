export type State =
  | "queued" | "downloading" | "transcribing" | "awaiting_speakers"
  | "summarizing" | "done" | "failed" | "cancelled";

export interface Recording {
  id: string;
  name: string;
  durationMs: number;
  recordedAt: string;
}

export interface Job {
  id: string;
  /** Goes up with every change; see applyJob. */
  rev: number;
  recordings: Recording[];
  options: JobOptions;
  state: State;
  stages: { name: State; startedAt: string; finishedAt?: string }[];
  hasTranscript: boolean;
  title: string;
  notePath: string;
  vaultName: string;
  error: string;
  /** Recordings that are gone from Plaud for good, though this job remains. */
  audioDeleted?: string[];
  /** Why audio that should have been deleted may still be in Plaud. */
  audioError?: string;
  createdAt: string;
  finishedAt?: string;
}

export interface JobOptions {
  reviewSpeakers: boolean;
  renameInPlaud: boolean;
  deleteAudio: boolean;
  extraPrompt: string;
}

export interface RecordingItem extends Recording {
  untitled: boolean;
  job: Job | null;
}

export interface TrashItem { id: string; name: string; trashedAt: string; recordings: RecordingItem[] }
export interface Status { runner: string; claude: string; vault: string; claudeRejected: boolean; claudeExpiring: boolean; claudeTokenAdded: string }
export interface Speaker { name: string; quotes: string[] }
export interface Segment { speaker: string; text: string; start: number }
export interface Skill { name: string; description: string; enabled: boolean }
export interface Prompt { id: string; name: string; text: string }
export interface Settings {
  defaultTranscriber: string;
  defaultSummarizer: string;
  basePrompt: string;
  obsidianVault: string;
  claudeModel: string;
  deleteAudio: boolean;
  plaudTokenSet: boolean;
  transcribers: string[];
  summarizers: string[];
}
/** The token goes out but never comes back, so it exists only here. */
export type SettingsPatch = Partial<Pick<Settings,
  "defaultTranscriber" | "defaultSummarizer" | "basePrompt" | "obsidianVault" | "claudeModel" | "deleteAudio">> & { plaudToken?: string };

export class ApiError extends Error {
  constructor(readonly code: string, message: string) {
    super(message);
  }
}

let signedOut = () => {};
/** Called whenever the server says the session is over. */
export const onSignedOut = (fn: () => void) => { signedOut = fn; };

async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  let res: Response;
  try {
    res = await fetch(`/api/v1${path}`, {
      method,
      headers: method === "GET" ? undefined : { "Content-Type": "application/json" },
      body: method === "GET" ? undefined : JSON.stringify(body ?? {}),
    });
  } catch {
    throw new ApiError("offline", "Can’t reach the server.");
  }
  const data = await res.json().catch(() => null);
  if (res.ok && data) return data as T;
  // The API always explains itself in JSON. Anything else came from the proxy,
  // which means the API server didn't answer.
  if (data?.error?.code === "signed_out") signedOut();
  if (data?.error) throw new ApiError(data.error.code, data.error.message);
  throw new ApiError("offline", "The server isn’t responding.");
}

const items = <T,>(p: Promise<{ items: T[] }>) => p.then((r) => r.items);

export const api = {
  session: () => call<{ signedIn: boolean }>("GET", "/session"),
  signIn: (password: string) => call<unknown>("POST", "/session", { password }),
  signOut: () => call<unknown>("DELETE", "/session").then(() => signedOut()),
  status: () => call<Status>("GET", "/status"),
  recordings: (cursor: string, q: string) =>
    call<{ items: RecordingItem[]; nextCursor: string; deleteAudio: boolean }>("GET", `/recordings?${new URLSearchParams({ cursor, q })}`),
  /** deleteNoteOf also deletes that job's note, for good. noteKept means that part failed. */
  trashRecordings: (recordingIds: string[], deleteNoteOf?: string) => call<{ noteKept: boolean }>("DELETE", "/recordings", { recordingIds, deleteNoteOf }),
  trash: () => items(call<{ items: TrashItem[] }>("GET", "/trash")),
  restore: (id: string) => call<unknown>("POST", `/trash/${encodeURIComponent(id)}/restore`),
  deleteForever: (id: string) => call<unknown>("DELETE", `/trash/${encodeURIComponent(id)}`),
  start: (recordingIds: string[], options: JobOptions) => call<Job>("POST", "/jobs", { recordingIds, ...options }),
  cancel: (id: string) => call<Job>("POST", `/jobs/${id}/cancel`),
  retry: (id: string, extraPrompt: string) => call<Job>("POST", `/jobs/${id}/retry`, { extraPrompt }),
  deleteAudio: (id: string) => call<Job>("DELETE", `/jobs/${id}/audio`),
  speakers: (id: string) => items(call<{ items: Speaker[] }>("GET", `/jobs/${id}/speakers`)),
  nameSpeakers: (id: string, names: Record<string, string>) => call<Job>("PUT", `/jobs/${id}/speakers`, { names }),
  note: (id: string) => call<{ markdown: string }>("GET", `/jobs/${id}/note`).then((r) => r.markdown),
  transcript: (id: string) => items(call<{ items: Segment[] }>("GET", `/jobs/${id}/transcript`)),
  settings: () => call<Settings>("GET", "/config"),
  saveSettings: (patch: SettingsPatch) => call<Settings>("PATCH", "/config", patch),
  prompts: () => items(call<{ items: Prompt[] }>("GET", "/prompts")),
  savePrompt: ({ id, name, text }: { id?: string; name: string; text: string }) =>
    items(id ? call<{ items: Prompt[] }>("PUT", `/prompts/${id}`, { name, text }) : call<{ items: Prompt[] }>("POST", "/prompts", { name, text })),
  deletePrompt: (id: string) => items(call<{ items: Prompt[] }>("DELETE", `/prompts/${id}`)),
  skills: () => items(call<{ items: Skill[] }>("GET", "/skills")),
  saveSkills: (enabled: string[]) => items(call<{ items: Skill[] }>("PUT", "/skills", { enabled })),
};

/** Streams updates; onOpen also fires after every reconnect. */
export function watch({ onJob, onTrashed, onRestored, onOpen }: {
  onJob: (job: Job) => void; onTrashed: (recordingIds: string[]) => void; onRestored: () => void; onOpen: () => void;
}): () => void {
  const events = new EventSource("/api/v1/events");
  events.addEventListener("job", (e) => onJob(JSON.parse((e as MessageEvent).data)));
  events.addEventListener("trashed", (e) => onTrashed(JSON.parse((e as MessageEvent).data).recordingIds));
  events.addEventListener("restored", onRestored);
  events.addEventListener("open", onOpen);
  return () => events.close();
}
