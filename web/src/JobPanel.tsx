import { useEffect, useState, type ReactNode } from "react";
import Markdown from "react-markdown";
import remarkGfm from "remark-gfm";
import { api, type Job, type Segment, type Speaker, type State } from "./api";
import { DeleteAudioButton, DeleteButton } from "./DeleteButton";
import { audioDeleted, clock, noteBody, obsidianLink, when } from "./format";
import { Icon } from "./Icon";
import { ExtraInstructions } from "./prompts";

interface Props { job: Job; onJob: (job: Job) => void }
interface FinishedProps extends Props { onTrashed: (recordingIds: string[]) => void }

/** Runs an action that answers with the updated job, tracking busy and error. */
function useAction(onJob: (job: Job) => void) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const run = async (action: () => Promise<Job>) => {
    setBusy(true);
    setError("");
    try {
      onJob(await action());
    } catch (e) {
      setError((e as Error).message);
    }
    setBusy(false);
  };
  return { busy, run, notice: error && <p className="notice bad" role="alert">{error}</p> };
}

function useLoad<T>(load: () => Promise<T>, key: string) {
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    let live = true;
    setData(null);
    setError("");
    load().then((d) => live && setData(d), (e) => live && setError(e.message));
    return () => { live = false; };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- key says when to reload
  }, [key]);
  return { data, error };
}

export function JobPanel({ job, onJob, onTrashed }: FinishedProps) {
  switch (job.state) {
    case "done": return <Done job={job} onJob={onJob} onTrashed={onTrashed} />;
    case "failed": case "cancelled": return <Stopped job={job} onJob={onJob} onTrashed={onTrashed} />;
    case "awaiting_speakers": return <Speakers job={job} onJob={onJob} />;
    default: return <Progress job={job} onJob={onJob} />;
  }
}

function Heading({ title, children }: { title: string; children: ReactNode }) {
  return <div><h1>{title}</h1><p className="muted">{children}</p></div>;
}

/** Says what became of the audio, when there is something to say. */
function AudioNote({ job }: { job: Job }) {
  if (job.audioError) return <p className="notice bad" role="status">{job.audioError}{job.hasTranscript && " You can still delete it with “Delete audio”."}</p>;
  const gone = job.recordings.filter((r) => audioDeleted(job, r.id)).length;
  if (!gone) return null;
  return (
    <p className="audio-note muted">
      <Icon name="noAudio" />
      {gone < job.recordings.length ? `The audio of ${gone} of these ${job.recordings.length} recordings was deleted from Plaud.` : "The audio was deleted from Plaud."}
      {!job.hasTranscript && " It can’t be transcribed again."}
    </p>
  );
}

const steps: [State, string][] = [
  ["downloading", "Download from Plaud"],
  ["transcribing", "Transcribe with MacWhisper"],
  ["summarizing", "Summarize with Claude and save to Obsidian"],
];
const headings: Partial<Record<State, string>> = {
  queued: "Waiting to start", downloading: "Downloading", transcribing: "Transcribing", summarizing: "Summarizing",
};

function Progress({ job, onJob }: Props) {
  const { busy, run, notice } = useAction(onJob);
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, []);
  return (
    <div className="stack">
      <Heading title={headings[job.state] ?? ""}>{when(job.recordings)}</Heading>
      <ol className="lines steps">
        {steps.map(([name, label]) => {
          const stage = job.stages.findLast((s) => s.name === name);
          // On a retry the earlier steps are skipped because the transcript is saved.
          const skipped = !stage && job.hasTranscript && name !== "summarizing";
          const running = stage && !stage.finishedAt;
          return (
            <li key={name} className={running ? "now" : stage || skipped ? "" : "muted"} aria-current={running ? "step" : undefined}>
              <Icon name={running ? "clock" : stage || skipped ? "check" : "ring"} size={22} />
              <span className="grow">{label}</span>
              {stage && <span>{clock((stage.finishedAt ? Date.parse(stage.finishedAt) : now) - Date.parse(stage.startedAt))}</span>}
              {skipped && <span>Already done</span>}
            </li>
          );
        })}
      </ol>
      <p className="muted">
        {job.state === "queued" ? "This starts as soon as the server is free. You can close this page." : "You can close this page. The server keeps working, and the note will be here when it’s done."}
      </p>
      {notice}
      <div className="actions"><button onClick={() => run(() => api.cancel(job.id))} disabled={busy}>Cancel</button></div>
    </div>
  );
}

function Speakers({ job, onJob }: Props) {
  const { busy, run, notice } = useAction(onJob);
  const { data, error } = useLoad(() => api.speakers(job.id), job.id);
  const [names, setNames] = useState<Record<string, string>>({});
  return (
    <form className="stack" onSubmit={(e) => { e.preventDefault(); void run(() => api.nameSpeakers(job.id, names)); }}>
      <Heading title="Who’s speaking?">{when(job.recordings)}. Names you add here appear in the note.</Heading>
      {error && <p className="notice bad" role="alert">{error}</p>}
      {data?.length === 1 && <p>MacWhisper heard only one voice in this recording.</p>}
      <div className="speakers">
        {data?.map((s, i) => (
          <SpeakerRow key={s.name} id={`speaker-${i}`} speaker={s} value={names[s.name] ?? ""} onChange={(v) => setNames((n) => ({ ...n, [s.name]: v }))} />
        ))}
      </div>
      {notice}
      <div className="actions">
        <button className="primary" type="submit" disabled={busy || !data}>{data?.length === 1 ? "Save name and summarize" : "Save names and summarize"}</button>
        <button type="button" onClick={() => run(() => api.nameSpeakers(job.id, {}))} disabled={busy}>Skip naming</button>
        <button type="button" onClick={() => run(() => api.cancel(job.id))} disabled={busy}>Cancel</button>
      </div>
    </form>
  );
}

function SpeakerRow({ id, speaker, value, onChange }: { id: string; speaker: Speaker; value: string; onChange: (v: string) => void }) {
  const [all, setAll] = useState(false);
  // Longer lines say more about who is talking than "yes" and "thanks".
  const quotes = all ? speaker.quotes : [...new Set(speaker.quotes)].toSorted((a, b) => b.length - a.length).slice(0, 2);
  return (
    <div className="speaker">
      <div className="field"><label htmlFor={id}>{speaker.name}</label><input id={id} type="text" placeholder="Name" autoComplete="off" value={value} onChange={(e) => onChange(e.target.value)} /></div>
      <div className="quotes muted">
        {quotes.map((q, i) => <p key={i}>“{q.trim()}”</p>)}
        {(all || speaker.quotes.length > quotes.length) && (
          <button type="button" className="link" onClick={() => setAll(!all)}>{all ? "Show fewer" : `Show all ${speaker.quotes.length} quotes`}</button>
        )}
      </div>
    </div>
  );
}

function Stopped({ job, onJob, onTrashed }: FinishedProps) {
  const { busy, run, notice } = useAction(onJob);
  const [reading, setReading] = useState(false);
  const [extra, setExtra] = useState(job.options.extraPrompt);
  const failed = job.state === "failed";
  const noAudio = !job.hasTranscript && job.recordings.some((r) => audioDeleted(job, r.id));
  return (
    <div className="stack">
      <Heading title={!failed ? "Cancelled" : job.hasTranscript ? "The summary failed" : "The transcription failed"}>{when(job.recordings)}</Heading>
      <AudioNote job={job} />
      {job.hasTranscript && <p>The transcript is saved, so trying again goes straight to the summary.</p>}
      {failed && <div className="error-box"><h2>What went wrong</h2><code>{job.error}</code></div>}
      {!noAudio && <ExtraInstructions value={extra} onChange={setExtra} />}
      {notice}
      <div className="actions">
        <button className="primary" onClick={() => run(() => api.retry(job.id, extra.trim()))} disabled={busy || noAudio}>
          {!failed ? "Start again" : job.hasTranscript ? "Try the summary again" : "Try again"}
        </button>
        {job.hasTranscript && <button onClick={() => setReading(!reading)}>{reading ? "Hide transcript" : "Read transcript"}</button>}
        <DeleteAudioButton job={job} onJob={onJob} />
        <DeleteButton recordings={job.recordings} job={job} onTrashed={onTrashed} />
      </div>
      {reading && <Transcript id={job.id} />}
    </div>
  );
}

function Done({ job, onJob, onTrashed }: FinishedProps) {
  const { busy, run, notice } = useAction(onJob);
  const [tab, setTab] = useState<"note" | "transcript">("note");
  const [again, setAgain] = useState(false);
  const [extra, setExtra] = useState(job.options.extraPrompt);
  return (
    <div className="stack">
      <Heading title={job.title || "Your note"}>{when(job.recordings)}. Saved to your vault.</Heading>
      <AudioNote job={job} />
      <div className="actions">
        <a className="button primary" href={obsidianLink(job)}>Open in Obsidian</a>
        <button aria-expanded={again} onClick={() => setAgain(!again)}>Summarize again</button>
        <DeleteAudioButton job={job} onJob={onJob} />
        <DeleteButton recordings={job.recordings} job={job} onTrashed={onTrashed} />
      </div>
      {again && (
        <form className="panel" onSubmit={(e) => { e.preventDefault(); void run(() => api.retry(job.id, extra.trim())); }}>
          <ExtraInstructions value={extra} onChange={setExtra} />
          <p className="muted">Uses the saved transcript. This note stays in your vault unless Claude saves over it.</p>
          {notice}
          <div className="actions">
            <button className="primary" disabled={busy}>Summarize</button>
            <button type="button" onClick={() => setAgain(false)}>Cancel</button>
          </div>
        </form>
      )}
      <div className="tabs">
        <button aria-pressed={tab === "note"} onClick={() => setTab("note")}>Note</button>
        <button aria-pressed={tab === "transcript"} onClick={() => setTab("transcript")}>Transcript</button>
      </div>
      {tab === "note" ? <Note job={job} /> : <Transcript id={job.id} />}
    </div>
  );
}

function Note({ job }: { job: Job }) {
  const { data, error } = useLoad(() => api.note(job.id), `${job.id}:${job.finishedAt}`);
  if (error) return <p className="notice bad" role="alert">{error}</p>;
  if (data === null) return <p className="muted">Loading note…</p>;
  return <article className="note"><Markdown remarkPlugins={[remarkGfm]}>{noteBody(data, job.title)}</Markdown></article>;
}

function Transcript({ id }: { id: string }) {
  const { data, error } = useLoad(() => api.transcript(id), id);
  if (error) return <p className="notice bad" role="alert">{error}</p>;
  if (!data) return <p className="muted">Loading transcript…</p>;
  if (!data.length) return <p className="muted">No speech was found in this recording.</p>;
  // Join consecutive lines from the same speaker into one turn.
  const turns: Segment[] = [];
  for (const s of data) {
    const last = turns.at(-1);
    if (last && s.speaker && last.speaker === s.speaker) last.text += ` ${s.text.trim()}`;
    else turns.push({ ...s, text: s.text.trim() });
  }
  return (
    <div className="transcript">
      {turns.map((t, i) => (
        <div key={i}><span className="muted">{clock(t.start)}</span><p>{t.speaker && <strong>{t.speaker}: </strong>}{t.text}</p></div>
      ))}
    </div>
  );
}
