import type { Job, Recording, RecordingItem } from "./api";

export const time = (iso: string) =>
  new Date(iso).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });

const midnight = (d: Date) => new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();

export function day(iso: string, now = new Date()): string {
  const d = new Date(iso);
  // Rounded, because a day is 23 or 25 hours long when the clocks change.
  const ago = Math.round((midnight(now) - midnight(d)) / 86_400_000);
  if (ago === 0) return "Today";
  if (ago === 1) return "Yesterday";
  const year = d.getFullYear() === now.getFullYear() ? undefined : "numeric";
  return d.toLocaleDateString(undefined, { weekday: "long", month: "long", day: "numeric", year });
}

export function length(ms: number): string {
  const min = Math.round(ms / 60_000);
  if (min < 1) return "< 1 min";
  if (min < 60) return `${min} min`;
  return `${Math.floor(min / 60)} hr${min % 60 ? ` ${min % 60} min` : ""}`;
}

export function clock(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000));
  const mm = Math.floor(s / 60) % 60;
  const ss = String(s % 60).padStart(2, "0");
  return s >= 3600 ? `${Math.floor(s / 3600)}:${String(mm).padStart(2, "0")}:${ss}` : `${mm}:${ss}`;
}

/** Unnamed recordings go by their note's title once there is one. */
export const recordingTitle = (r: RecordingItem) =>
  r.untitled ? (r.job?.state === "done" && r.job.title) || "Untitled recording" : r.name;

/** Whether a recording's audio was deleted from Plaud, so it can't be transcribed again. */
export const audioDeleted = (job: Job | null | undefined, recordingId: string) => !!job?.audioDeleted?.includes(recordingId);

export const total = (recs: Recording[]) => recs.reduce((sum, r) => sum + r.durationMs, 0);

/** "Today at 2:02 PM, 48 min", with a note when recordings were combined. */
export function when(recs: Recording[]): string {
  const base = `${day(recs[0].recordedAt)} at ${time(recs[0].recordedAt)}, ${length(total(recs))}`;
  return recs.length > 1 ? `${base}, combined from ${recs.length} recordings` : base;
}

export function groupByDay(recs: RecordingItem[]): [string, RecordingItem[]][] {
  const groups: [string, RecordingItem[]][] = [];
  for (const r of recs) {
    const label = day(r.recordedAt);
    if (groups.at(-1)?.[0] === label) groups.at(-1)![1].push(r);
    else groups.push([label, [r]]);
  }
  return groups;
}

/** Applies a job update to the rows it covers, unless they already show a newer
 *  job or a newer revision (a reply can arrive after a later live update). */
export function applyJob(recs: RecordingItem[], job: Job): RecordingItem[] {
  const ids = new Set(job.recordings.map((r) => r.id));
  const newer = (old: Job | null) => !old || (old.id === job.id ? old.rev <= job.rev : old.createdAt <= job.createdAt);
  return recs.map((r) => (ids.has(r.id) && newer(r.job) ? { ...r, job } : r));
}

/** Shows [[wiki links]] as plain text, and drops the properties block Obsidian notes can start with, and a first
 *  heading that only repeats the title already shown above the note. */
export function noteBody(md: string, title: string): string {
  const body = md.replace(/^---\r?\n[\s\S]*?\r?\n---\r?\n/, "").trimStart()
    .replace(/(?<!!)\[\[(?:[^\]|\n]+\|)?([^\]|\n]+)\]\]/g, "$1");
  const first = /^# (.+)(\r?\n|$)/.exec(body);
  return first && first[1].trim() === title.trim() ? body.slice(first[0].length) : body;
}

export const obsidianLink = (job: Job) =>
  `obsidian://open?vault=${encodeURIComponent(job.vaultName)}&file=${encodeURIComponent(job.notePath.replace(/\.md$/, ""))}`;
