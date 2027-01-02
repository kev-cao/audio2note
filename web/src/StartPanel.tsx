import { useState } from "react";
import { api, type Job, type RecordingItem } from "./api";
import { DeleteButton } from "./DeleteButton";
import { day, length, recordingTitle, time, total, when } from "./format";
import { ExtraInstructions } from "./prompts";

export function StartPanel({ recordings, deleteByDefault, onStarted, onTrashed }: {
  recordings: RecordingItem[]; deleteByDefault: boolean; onStarted: (job: Job) => void; onTrashed: (recordingIds: string[]) => void;
}) {
  const [reviewSpeakers, setReview] = useState(false);
  const [renameInPlaud, setRename] = useState(true);
  const [deleteAudio, setDelete] = useState(deleteByDefault);
  const [extraPrompt, setExtra] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const many = recordings.length > 1;

  const start = async () => {
    setBusy(true);
    setError("");
    try {
      onStarted(await api.start(recordings.map((r) => r.id), { reviewSpeakers, renameInPlaud: renameInPlaud && !deleteAudio, deleteAudio, extraPrompt: extraPrompt.trim() }));
    } catch (e) {
      setError((e as Error).message);
      setBusy(false);
    }
  };

  return (
    <div className="stack">
      <div>
        <h1>{many ? `Combine ${recordings.length} recordings` : recordingTitle(recordings[0])}</h1>
        <p className="muted">{many ? `Joined oldest first into one note, ${length(total(recordings))} in total` : when(recordings)}</p>
      </div>
      {many && (
        <ol className="lines">
          {recordings.map((r, i) => (
            <li key={r.id}>
              <strong>{i + 1}</strong>
              <span className="grow">{r.untitled ? `${day(r.recordedAt)} at ${time(r.recordedAt)}` : r.name}</span>
              <span className="muted">{length(r.durationMs)}</span>
            </li>
          ))}
        </ol>
      )}
      <div>
        <Option label="Name the speakers first" hint="Pauses after transcription so you can label who’s who." checked={reviewSpeakers} onChange={setReview} />
        <Option label="Rename in Plaud" hint="Replaces the default date name with the note’s title." checked={renameInPlaud && !deleteAudio} disabled={deleteAudio} onChange={setRename} />
        <Option label="Delete the audio from Plaud" hint="Deletes it for good as soon as the transcript is saved. It can’t be transcribed again after that." checked={deleteAudio} onChange={setDelete} />
        <div className="ruled"><ExtraInstructions value={extraPrompt} onChange={setExtra} /></div>
      </div>
      {error && <p className="notice bad" role="alert">{error}</p>}
      <div className="actions">
        <button className="primary" onClick={start} disabled={busy}>
          {busy ? "Starting…" : many ? "Combine and summarize" : "Transcribe and summarize"}
        </button>
        <DeleteButton recordings={recordings} onTrashed={onTrashed} />
      </div>
    </div>
  );
}

export function Option({ label, hint, checked, onChange, disabled }: {
  label: string; hint?: string; checked: boolean; onChange: (v: boolean) => void; disabled?: boolean;
}) {
  return (
    <label className="option">
      <input type="checkbox" checked={checked} disabled={disabled} onChange={(e) => onChange(e.target.checked)} />
      <span><strong>{label}</strong>{hint && <span className="muted">{hint}</span>}</span>
    </label>
  );
}
