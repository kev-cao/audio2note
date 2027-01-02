import { useState } from "react";
import { api, type Job, type Recording } from "./api";
import { ConfirmDialog } from "./ConfirmDialog";
import { audioDeleted } from "./format";
import { Option } from "./StartPanel";

/** Deletes a job's audio from Plaud for good, keeping its transcript and note. Shows nothing once it's gone. */
export function DeleteAudioButton({ job, onJob }: { job: Job; onJob: (job: Job) => void }) {
  const [open, setOpen] = useState(false);
  const left = job.recordings.filter((r) => !audioDeleted(job, r.id)).length;
  if (!job.hasTranscript || !left) return null;
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>Delete audio</button>
      {open && (
        <ConfirmDialog title="Delete the audio from Plaud?" action="Delete audio" onConfirm={async () => { onJob(await api.deleteAudio(job.id)); setOpen(false); }} onClose={() => setOpen(false)}>
          <p>{left > 1 ? `These ${left} recordings are` : "The recording is"} deleted from Plaud for good, without stopping in the trash. This can’t be undone, and the audio can’t be transcribed again.</p>
          <p>The transcript and note stay here{job.options.reviewSpeakers ? ", with the speaker names you gave" : ""}.</p>
        </ConfirmDialog>
      )}
    </>
  );
}

/** Moves recordings to the trash, along with the note a finished job made from them if asked. */
export function DeleteButton({ recordings, job, onTrashed }: { recordings: Recording[]; job?: Job; onTrashed: (ids: string[]) => void }) {
  const [open, setOpen] = useState(false);
  const [withNote, setWithNote] = useState(false);
  const many = recordings.length > 1;
  const gone = recordings.filter((r) => audioDeleted(job, r.id)).length;
  const forGood = gone === recordings.length;
  const trash = async () => {
    const ids = recordings.map((r) => r.id);
    const { noteKept } = await api.trashRecordings(ids, withNote ? job?.id : undefined);
    onTrashed(ids);
    // The dialog is gone by now, along with the recording.
    if (noteKept) alert("The recording was deleted, but its note couldn’t be. You can delete it in Obsidian.");
  };
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>Delete</button>
      {open && (
        <ConfirmDialog title={many ? `Delete these ${recordings.length} recordings?` : "Delete this recording?"} action={forGood ? "Delete for good" : "Move to trash"} onConfirm={trash} onClose={() => setOpen(false)}>
          {forGood
            ? <p>The audio is already deleted from Plaud, so this erases the transcript and history here. It can’t be undone.</p>
            : <p>{many ? "They move" : "It moves"} to the trash here and in Plaud. You can restore {many ? "them" : "it"} from there{gone > 0 && ", except for audio that’s already deleted"}.</p>}
          {job?.state === "done" && (
            <Option label="Delete the note too" hint={`Deletes it from your vault for good.${forGood ? "" : " Restoring the recording won’t bring it back."}`} checked={withNote} onChange={setWithNote} />
          )}
        </ConfirmDialog>
      )}
    </>
  );
}
